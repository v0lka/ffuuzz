import AppKit
import CryptoKit
import Darwin
import WebKit

final class DesktopHost: NSObject, NSApplicationDelegate, NSWindowDelegate {
    private var mainWindow: NSWindow!
    private var surface: WebSurface?
    private var auxiliary: [WebSurface] = []
    private var process: Process?
    private var input: FileHandle?
    private var log: FileHandle?
    private let readerQueue = DispatchQueue(label: "app.ffuuzz.desktop.protocol")
    private var protocolBytes = Data()
    private var protocolFailed = false
    private var lastError: String?
    private var stoppedOK: Bool?
    private var exitStatus: Int32?
    private var stdoutClosed = false
    private var pendingReady: BackendEvent?
    private var visibleReviews: [WebSurface] = []
    private var quitPending = false
    private var shutdownSent = false
    private var shutdownSlow = false
    private var forceDialogOpen = false
    private var forcedExit = false
    private var terminateApproved = false
    private var activityID: String?
    private var activityTimeout: DispatchWorkItem?
    private var startupTimeout: DispatchWorkItem?
    private var shutdownTimeout: DispatchWorkItem?
    private var preferenceTimer: Timer?
    private var defaults = UserDefaults.standard
    private var profile: URL!
    private var contents: URL!
    private(set) var websiteDataStore: WKWebsiteDataStore!
    private let panel = NSView()
    private let titleLabel = NSTextField(labelWithString: "Preparing FFUUZZ")
    private let detailLabel = NSTextField(wrappingLabelWithString: "Preparing your local storage…")
    private let spinner = NSProgressIndicator()
    private let retryButton = NSButton(title: "Try Again", target: nil, action: nil)
    private let closeButton = NSButton(title: "Quit FFUUZZ", target: nil, action: nil)
    var isStopping: Bool { quitPending || shutdownSent }
    private var canRetry: Bool {
        canRetryDesktopBackend(quitPending: quitPending, hasProcess: process != nil,
                               exitStatus: exitStatus, stdoutClosed: stdoutClosed, errorCode: lastError)
    }
    var savedTheme: String {
        get { defaults.string(forKey: "theme") == "light" ? "light" : "dark" }
        set { if newValue == "light" || newValue == "dark" { defaults.set(newValue, forKey: "theme") } }
    }

    func applicationDidFinishLaunching(_ notification: Foundation.Notification) {
        NSApp.setActivationPolicy(.regular)
        installMenu()
        makeWindow()
        do {
            contents = Bundle.main.bundleURL.appendingPathComponent("Contents", isDirectory: true)
            guard Bundle.main.bundleURL.pathExtension == "app" else { throw HostError.invalidBundle }
            let selected = try profileArgument()
            profile = selected.url
            let existing = existingInstance()
            switch desktopLaunchDecision(explicitProfile: selected.explicit, hasExistingInstance: existing != nil) {
            case .reopen:
                existing?.activate(options: [.activateAllWindows])
                terminateApproved = true
                NSApp.terminate(nil)
                return
            case .refuseExplicitProfile:
                // A rejected launch must not remain as another reopen target or offer a backend retry.
                lastError = "APPLICATION_ALREADY_RUNNING"
                // Best effort: failure to change UI policy still refuses and terminates this launch.
                _ = NSApp.setActivationPolicy(.accessory)
                let alert = NSAlert()
                alert.messageText = "FFUUZZ is already open"
                alert.informativeText = desktopErrorMessage(lastError)
                alert.addButton(withTitle: "Quit This Launch")
                alert.runModal()
                terminateApproved = true
                NSApp.terminate(nil)
                return
            case .launch:
                let profileDigest = SHA256.hash(data: Data(profile.path.utf8))
                let digest = profileDigest.map { String(format: "%02x", $0) }.joined()
                defaults = UserDefaults(suiteName: "app.ffuuzz.desktop.profile.\(digest)") ?? .standard
                let profileUUID = Array(profileDigest.prefix(16)).withUnsafeBufferPointer { NSUUID(uuidBytes: $0.baseAddress!).uuidString }
                websiteDataStore = WKWebsiteDataStore(forIdentifier: UUID(uuidString: profileUUID)!)
                launchBackend()
            }
        } catch { showFailure("BUNDLE_INVALID") }
        mainWindow.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        preferenceTimer = Timer.scheduledTimer(withTimeInterval: 1, repeats: true) { [weak self] _ in
            guard let self, !self.isStopping else { return }
            if let active = self.auxiliary.first(where: { $0.window?.isKeyWindow == true }) { active.rememberTheme() }
            else if self.mainWindow.isKeyWindow { self.surface?.rememberTheme() }
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        mainWindow.makeKeyAndOrderFront(nil)
        return false
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if terminateApproved { return .terminateNow }
        if quitPending {
            if shutdownSlow { DispatchQueue.main.async { [weak self] in self?.offerForcedExit() } }
            return .terminateLater
        }
        quitPending = true
        visibleReviews = auxiliary.filter { $0.window?.isVisible == true }
        surface?.rememberTheme()
        auxiliary.first(where: { $0.window?.isKeyWindow == true })?.rememberTheme()
        if process == nil {
            terminateApproved = true
            return .terminateNow
        }
        if process?.isRunning != true {
            DispatchQueue.main.async { [weak self] in self?.completeExitIfReady() }
            return .terminateLater
        }
        if shutdownSlow {
            DispatchQueue.main.async { [weak self] in self?.offerForcedExit() }
            return .terminateLater
        }
        showPanel(title: "Checking active work", detail: "Checking whether FFUUZZ is still working…", busy: true)
        let id = UUID().uuidString
        activityID = id
        if !send(type: "activity", id: id) {
            DispatchQueue.main.async { [weak self] in self?.askToStop(unknown: true) }
            return .terminateLater
        }
        let timeout = DispatchWorkItem { [weak self] in self?.askToStop(unknown: true) }
        activityTimeout = timeout
        DispatchQueue.main.asyncAfter(deadline: .now() + 5, execute: timeout)
        return .terminateLater
    }

    func applicationWillTerminate(_ notification: Foundation.Notification) {
        preferenceTimer?.invalidate()
        activityTimeout?.cancel()
        startupTimeout?.cancel()
        shutdownTimeout?.cancel()
        // EOF requests cleanup if the host disappears unexpectedly.
        try? input?.close()
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool { requestExit(); return false }
    @objc func requestExit() {
        if shutdownSlow && process?.isRunning == true { offerForcedExit(); return }
        NSApp.terminate(nil)
    }

    private func profileArgument() throws -> (url: URL, explicit: Bool) {
        let args = Array(CommandLine.arguments.dropFirst())
        if args.isEmpty {
            return (FileManager.default.homeDirectoryForCurrentUser
                .appendingPathComponent("Library/Application Support/FFUUZZ/profiles/default", isDirectory: true), false)
        }
        guard args.count == 2, args[0] == "--profile-dir", args[1].hasPrefix("/"), !args[1].contains("\0") else {
            throw HostError.invalidProfile
        }
        return (URL(fileURLWithPath: args[1], isDirectory: true).standardizedFileURL, true)
    }

    private func existingInstance() -> NSRunningApplication? {
        guard let identifier = Bundle.main.bundleIdentifier else { return nil }
        let own = Bundle.main.bundleURL.resolvingSymlinksInPath()
        return NSRunningApplication.runningApplications(withBundleIdentifier: identifier).first(where: {
            $0.processIdentifier != ProcessInfo.processInfo.processIdentifier && $0.activationPolicy == .regular
                && $0.bundleURL?.resolvingSymlinksInPath() == own
        })
    }

    private func makeWindow() {
        mainWindow = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1280, height: 850),
                              styleMask: [.titled, .closable, .miniaturizable, .resizable], backing: .buffered, defer: false)
        mainWindow.title = "FFUUZZ"
        mainWindow.minSize = NSSize(width: 820, height: 600)
        mainWindow.isReleasedWhenClosed = false
        mainWindow.delegate = self
        mainWindow.center()
        titleLabel.font = .systemFont(ofSize: 23, weight: .semibold)
        detailLabel.font = .systemFont(ofSize: 14)
        detailLabel.textColor = .secondaryLabelColor
        detailLabel.preferredMaxLayoutWidth = 460
        spinner.style = .spinning
        spinner.controlSize = .regular
        retryButton.target = self
        retryButton.action = #selector(retry)
        closeButton.target = self
        closeButton.action = #selector(requestExit)
        let buttons = NSStackView(views: [retryButton, closeButton])
        buttons.spacing = 12
        let stack = NSStackView(views: [spinner, titleLabel, detailLabel, buttons])
        stack.orientation = .vertical
        stack.alignment = .centerX
        stack.spacing = 18
        stack.translatesAutoresizingMaskIntoConstraints = false
        panel.addSubview(stack)
        NSLayoutConstraint.activate([
            stack.centerXAnchor.constraint(equalTo: panel.centerXAnchor),
            stack.centerYAnchor.constraint(equalTo: panel.centerYAnchor),
            stack.widthAnchor.constraint(lessThanOrEqualToConstant: 480),
            stack.leadingAnchor.constraint(greaterThanOrEqualTo: panel.leadingAnchor, constant: 32),
            stack.trailingAnchor.constraint(lessThanOrEqualTo: panel.trailingAnchor, constant: -32),
        ])
        mainWindow.contentView = panel
    }

    private func installMenu() {
        let menu = NSMenu()
        let app = NSMenuItem()
        let appMenu = NSMenu()
        appMenu.addItem(withTitle: "About FFUUZZ", action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: "")
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "Hide FFUUZZ", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "Quit FFUUZZ", action: #selector(requestExit), keyEquivalent: "q").target = self
        app.submenu = appMenu
        menu.addItem(app)
        let edit = NSMenuItem()
        let editMenu = NSMenu(title: "Edit")
        for (title, action, key) in [("Undo", Selector(("undo:")), "z"), ("Cut", #selector(NSText.cut(_:)), "x"),
                                    ("Copy", #selector(NSText.copy(_:)), "c"), ("Paste", #selector(NSText.paste(_:)), "v"),
                                    ("Select All", #selector(NSText.selectAll(_:)), "a")] {
            editMenu.addItem(withTitle: title, action: action, keyEquivalent: key)
        }
        edit.submenu = editMenu
        menu.addItem(edit)
        let window = NSMenuItem()
        let windowMenu = NSMenu(title: "Window")
        windowMenu.addItem(withTitle: "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        windowMenu.addItem(withTitle: "Minimize", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        window.submenu = windowMenu
        menu.addItem(window)
        NSApp.windowsMenu = windowMenu
        NSApp.mainMenu = menu
    }

    private func showPanel(title: String, detail: String, busy: Bool, retry: Bool = false) {
        titleLabel.stringValue = title
        detailLabel.stringValue = detail
        spinner.isHidden = !busy
        if busy { spinner.startAnimation(nil) } else { spinner.stopAnimation(nil) }
        retryButton.isHidden = !retry
        closeButton.isHidden = busy && isStopping
        mainWindow.contentView = panel
        for review in auxiliary { review.window?.orderOut(nil) }
    }

    private func showFailure(_ code: String) {
        lastError = code
        startupTimeout?.cancel()
        showPanel(title: "FFUUZZ could not continue", detail: desktopErrorMessage(code), busy: false,
                  retry: canRetry && contents != nil && profile != nil)
    }

    private func prepareLog() throws -> FileHandle {
        let manager = FileManager.default
        guard profile.path == profile.resolvingSymlinksInPath().path else { throw HostError.invalidProfile }
        try manager.createDirectory(at: profile, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        var state = stat()
        guard lstat(profile.path, &state) == 0, state.st_uid == getuid(),
              state.st_mode & S_IFMT == S_IFDIR, state.st_mode & 0o077 == 0 else { throw HostError.invalidProfile }
        let path = profile.appendingPathComponent("desktop.log").path
        let descriptor = Darwin.open(path, O_WRONLY | O_CREAT | O_APPEND | O_NOFOLLOW | O_CLOEXEC, 0o600)
        guard descriptor >= 0 else { throw HostError.invalidProfile }
        guard fstat(descriptor, &state) == 0, state.st_uid == getuid(), state.st_mode & S_IFMT == S_IFREG,
              state.st_mode & 0o077 == 0, state.st_nlink == 1 else { Darwin.close(descriptor); throw HostError.invalidProfile }
        if state.st_size > 8 * 1024 * 1024 { _ = ftruncate(descriptor, 0) }
        return FileHandle(fileDescriptor: descriptor, closeOnDealloc: true)
    }

    @objc private func retry() {
        guard canRetry, contents != nil, profile != nil else { return }
        launchBackend()
    }

    private func launchBackend() {
        surface?.cancelDownloads()
        surface = nil
        for review in auxiliary { review.cancelDownloads(); review.window?.orderOut(nil) }
        auxiliary.removeAll()
        lastError = nil
        stoppedOK = nil
        exitStatus = nil
        stdoutClosed = false
        pendingReady = nil
        protocolBytes.removeAll()
        protocolFailed = false
        shutdownSent = false
        shutdownSlow = false
        forcedExit = false
        showPanel(title: "Preparing FFUUZZ", detail: "Preparing your local storage…", busy: true)
        let child = Process()
        let incoming = Pipe(), outgoing = Pipe()
        do {
            log = try prepareLog()
            let executable = contents.appendingPathComponent("MacOS/ffuuzz-core")
            guard FileManager.default.isExecutableFile(atPath: executable.path) else { throw HostError.invalidBundle }
            child.executableURL = executable
            child.arguments = ["desktop", "-bundle-dir", contents.path, "-profile-dir", profile.path]
            child.currentDirectoryURL = profile
            let inherited = ProcessInfo.processInfo.environment
            child.environment = inherited.filter { ["HOME", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE", "USER", "LOGNAME"].contains($0.key) }
            child.standardInput = incoming
            child.standardOutput = outgoing
            child.standardError = log
            input = incoming.fileHandleForWriting
            process = child
            child.terminationHandler = { [weak self, weak child] _ in
                guard let child else { return }
                DispatchQueue.main.async { self?.backendExited(child.terminationStatus) }
            }
            try child.run()
            // Parent keeps only its own pipe ends.
            try? incoming.fileHandleForReading.close()
            try? outgoing.fileHandleForWriting.close()
            let handle = outgoing.fileHandleForReading
            readerQueue.async { [weak self] in
                do {
                    while true {
                        let bytes = try readDesktopChunk(handle)
                        if bytes.isEmpty { break }
                        self?.consume(bytes)
                    }
                } catch { self?.failProtocol() }
                if self?.protocolBytes.isEmpty == false { self?.failProtocol() }
                try? handle.close()
                DispatchQueue.main.async {
                    self?.stdoutClosed = true
                    self?.completeExitIfReady()
                }
            }
            let timeout = DispatchWorkItem { [weak self] in
                guard let self, self.surface == nil, self.process?.isRunning == true else { return }
                self.showFailure("STARTUP_FAILED")
                self.beginShutdown()
            }
            startupTimeout = timeout
            DispatchQueue.main.asyncAfter(deadline: .now() + 240, execute: timeout)
        } catch {
            try? outgoing.fileHandleForReading.close()
            try? input?.close()
            input = nil
            process = nil
            showFailure((error as? HostError) == .invalidProfile ? "PROFILE_UNSAFE" : "BUNDLE_INVALID")
        }
    }

    private func consume(_ bytes: Data) {
        guard !protocolFailed else { return }
        if bytes.isEmpty { return }
        protocolBytes.append(bytes)
        while let newline = protocolBytes.firstIndex(of: 10) {
            let line = protocolBytes[..<newline]
            guard line.count <= 16 * 1024, let event = try? JSONDecoder().decode(BackendEvent.self, from: line), event.schema == 1 else {
                failProtocol(); return
            }
            protocolBytes.removeSubrange(...newline)
            DispatchQueue.main.async { [weak self] in self?.receive(event) }
        }
        if protocolBytes.count > 16 * 1024 { failProtocol() }
    }

    private func failProtocol() {
        protocolFailed = true
        protocolBytes.removeAll()
        DispatchQueue.main.async { [weak self] in
            self?.showFailure("PROTOCOL_INVALID")
            self?.beginShutdown()
        }
    }

    private func receive(_ event: BackendEvent) {
        switch event.type {
        case "stage":
            guard !quitPending, lastError == nil else { return }
            if event.stage == "database" { showPanel(title: "Preparing FFUUZZ", detail: "Starting your local database…", busy: true) }
            else if event.stage == "application" { showPanel(title: "Preparing FFUUZZ", detail: "Opening your workspace…", busy: true) }
            else if event.stage == "stopping" { showPanel(title: "Finishing FFUUZZ", detail: "Stopping work and closing local storage…", busy: true) }
        case "ready":
            if quitPending && !shutdownSent { pendingReady = event; return }
            guard surface == nil, lastError == nil, !isStopping, event.managed_database == true,
                  let raw = event.url, let origin = DesktopOrigin(raw), let token = event.token, validDesktopToken(token) else {
                if !isStopping { showFailure("PROTOCOL_INVALID"); beginShutdown() }; return
            }
            startupTimeout?.cancel()
            let page = WebSurface(host: self, origin: origin, token: token, auxiliary: false)
            surface = page
            page.window = mainWindow
            mainWindow.contentView = page.webView
            page.webView.load(URLRequest(url: origin.url))
        case "activity":
            guard quitPending, !shutdownSent, let id = event.id, id == activityID else { return }
            activityTimeout?.cancel()
            activityID = nil
            let downloading = surface?.hasDownloads == true || auxiliary.contains { $0.hasDownloads }
            if event.known == true && event.active == false && !downloading { beginShutdown() }
            else { askToStop(unknown: event.known != true || event.active == nil) }
        case "stopped":
            guard let ok = event.ok else { showFailure("PROTOCOL_INVALID"); return }
            stoppedOK = ok
            lastError = desktopStopError(primary: lastError, ok: ok)
            completeExitIfReady()
        case "error":
            showFailure(event.code ?? "STARTUP_FAILED")
        default:
            showFailure("PROTOCOL_INVALID")
            beginShutdown()
        }
    }

    @discardableResult private func send(type: String, id: String = UUID().uuidString) -> Bool {
        guard let input, process?.isRunning == true,
              var data = try? JSONSerialization.data(withJSONObject: ["schema": 1, "type": type, "id": id]) else { return false }
        data.append(10)
        do { try input.write(contentsOf: data); return true } catch { return false }
    }

    private func askToStop(unknown: Bool) {
        guard quitPending, !shutdownSent, process?.isRunning == true else { completeExitIfReady(); return }
        activityTimeout?.cancel()
        activityID = nil
        let alert = NSAlert()
        alert.messageText = unknown ? "Stop work and quit FFUUZZ?" : "FFUUZZ is still working"
        alert.informativeText = unknown
            ? "FFUUZZ could not confirm whether work is active. Quitting will request a safe stop of all work and the local database."
            : "Quitting will stop active work and file downloads, then close the local database. Saved results remain available; interrupted work will not resume automatically."
        alert.addButton(withTitle: "Stay in FFUUZZ")
        alert.addButton(withTitle: "Stop Work and Quit")
        if alert.runModal() == .alertSecondButtonReturn { beginShutdown() }
        else {
            quitPending = false
            NSApp.reply(toApplicationShouldTerminate: false)
            if let pendingReady { self.pendingReady = nil; receive(pendingReady) }
            else if let surface, lastError == nil { mainWindow.contentView = surface.webView }
            else if let lastError { showFailure(lastError) }
            else { showPanel(title: "Preparing FFUUZZ", detail: "Preparing your workspace…", busy: true) }
            mainWindow.makeKeyAndOrderFront(nil)
            for review in visibleReviews { review.window?.orderFront(nil) }
            visibleReviews.removeAll()
        }
    }

    private func beginShutdown() {
        guard !shutdownSent else { return }
        shutdownSent = true
        activityTimeout?.cancel()
        startupTimeout?.cancel()
        for window in [mainWindow] + auxiliary.compactMap({ $0.window }) {
            if let sheet = window?.attachedSheet { window?.endSheet(sheet, returnCode: .cancel); sheet.orderOut(nil) }
        }
        surface?.cancelDownloads()
        for review in auxiliary { review.cancelDownloads() }
        showPanel(title: "Finishing FFUUZZ", detail: "Stopping work and closing local storage…", busy: true)
        if !send(type: "shutdown") { try? input?.close(); input = nil }
        let timeout = DispatchWorkItem { [weak self] in
            guard let self, self.process?.isRunning == true else { return }
            self.shutdownSlow = true
            self.showPanel(title: "FFUUZZ is still finishing", detail: "A clean shutdown has not been confirmed. Please wait; the application has not forced the database to stop.", busy: true)
            self.closeButton.isHidden = false
            self.offerForcedExit()
        }
        shutdownTimeout = timeout
        DispatchQueue.main.asyncAfter(deadline: .now() + 45, execute: timeout)
        completeExitIfReady()
    }

    private func backendExited(_ status: Int32) {
        exitStatus = status
        startupTimeout?.cancel()
        shutdownTimeout?.cancel()
        try? input?.close()
        input = nil
        completeExitIfReady()
    }

    private func completeExitIfReady() {
        guard !terminateApproved else { return }
        guard let exitStatus, stdoutClosed else { return }
        if forcedExit {
            terminateApproved = true
            if quitPending { NSApp.reply(toApplicationShouldTerminate: true) }
            else { NSApp.terminate(nil) }
            return
        }
        if quitPending && stoppedOK == true && exitStatus == 0 {
            terminateApproved = true
            NSApp.reply(toApplicationShouldTerminate: true)
            return
        }
        let code = lastError ?? "BACKEND_EXITED"
        let requestedExit = quitPending
        if requestedExit {
            quitPending = false
            NSApp.reply(toApplicationShouldTerminate: false)
        }
        showFailure(code)
        if requestedExit {
            let alert = NSAlert()
            alert.messageText = "FFUUZZ stopped with a problem"
            alert.informativeText = "A clean shutdown could not be confirmed. Recent changes may need recovery next time you open FFUUZZ."
            alert.addButton(withTitle: "Close Application")
            alert.addButton(withTitle: "Keep Error Open")
            if alert.runModal() == .alertFirstButtonReturn { terminateApproved = true; NSApp.terminate(nil) }
        }
    }

    private func offerForcedExit() {
        guard shutdownSlow, !forceDialogOpen, !forcedExit, let child = process, child.isRunning else { return }
        forceDialogOpen = true
        defer { forceDialogOpen = false }
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = "FFUUZZ has not finished stopping"
        alert.informativeText = "Continue waiting for a clean shutdown, or force quit the application. Force quitting may leave recent changes incomplete and the local database running; the next launch must verify and recover it."
        alert.addButton(withTitle: "Continue Waiting")
        alert.addButton(withTitle: "Force Quit")
        guard alert.runModal() == .alertSecondButtonReturn else { return }
        guard child === process, child.isRunning, child.processIdentifier > 0,
              child.executableURL == contents.appendingPathComponent("MacOS/ffuuzz-core") else {
            completeExitIfReady(); return
        }
        // Only the retained backend child is signalled, never a PostgreSQL PID.
        forcedExit = true
        lastError = "SHUTDOWN_FAILED"
        showPanel(title: "Force quitting FFUUZZ", detail: "A clean shutdown was not confirmed. Recovery may be needed next time you open the application.", busy: true)
        if Darwin.kill(child.processIdentifier, SIGKILL) != 0 && child.isRunning {
            forcedExit = false
            showPanel(title: "FFUUZZ could not force quit", detail: "The background component is still running. Continue waiting or use macOS Force Quit. A clean shutdown has not been confirmed.", busy: false)
        }
    }

    func createAuxiliary(origin: DesktopOrigin, token: String, configuration: WKWebViewConfiguration) -> WebSurface? {
        guard !isStopping, auxiliary.count < 8 else { return nil }
        let review = WebSurface(host: self, origin: origin, token: token, auxiliary: true, configuration: configuration)
        auxiliary.append(review)
        review.openAuxiliary()
        return review
    }

    func removeAuxiliary(_ surface: WebSurface) { auxiliary.removeAll { $0 === surface } }

    func webFailure(_ failed: WebSurface) {
        guard !isStopping, process?.isRunning == true else { return }
        let alert = NSAlert()
        alert.messageText = "This view was interrupted"
        alert.informativeText = "Work may still be running. Reopening this view only reloads saved status; it does not repeat a check."
        alert.addButton(withTitle: "Reopen View")
        alert.addButton(withTitle: "Quit FFUUZZ")
        if alert.runModal() == .alertFirstButtonReturn { failed.webView.load(URLRequest(url: failed.origin.url)) }
        else { requestExit() }
    }
}

private enum HostError: Error { case invalidBundle, invalidProfile }

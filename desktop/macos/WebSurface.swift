import AppKit
import WebKit

final class SavedDownload {
    let download: WKDownload
    var directory: URL?
    var stagedFile: URL?
    var destination: URL?
    var replaceExisting = false

    init(_ download: WKDownload) { self.download = download }
    func clean() {
        if let directory { try? FileManager.default.removeItem(at: directory) }
    }
}

final class WebSurface: NSObject, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate, NSWindowDelegate {
    weak var host: DesktopHost?
    let origin: DesktopOrigin
    let token: String
    let webView: WKWebView
    var window: NSWindow?
    let auxiliary: Bool
    private var downloads: [ObjectIdentifier: SavedDownload] = [:]
    var hasDownloads: Bool { !downloads.isEmpty }

    init(host: DesktopHost, origin: DesktopOrigin, token: String, auxiliary: Bool,
         configuration supplied: WKWebViewConfiguration? = nil) {
        self.host = host
        self.origin = origin
        self.token = token
        self.auxiliary = auxiliary
        let configuration = supplied ?? WKWebViewConfiguration()
        if supplied == nil {
            configuration.websiteDataStore = host.websiteDataStore
        }
        configuration.preferences.javaScriptCanOpenWindowsAutomatically = false
        configuration.userContentController = WKUserContentController()
        do {
            let data: [String: Any] = ["token": token, "origin": origin.string, "managedDatabase": true]
            let json = String(data: try! JSONSerialization.data(withJSONObject: data), encoding: .utf8)!
            let theme = host.savedTheme == "light" ? "light" : "dark"
            let script = """
            (() => {
              if (window !== window.top || location.origin !== \(quotedJS(origin.string))) return;
              window.__FFUUZZ_DESKTOP__ = \(json);
              try { localStorage.setItem('ffuuzz-theme', '\(theme)'); } catch (_) {}
            })();
            """
            configuration.userContentController.addUserScript(WKUserScript(source: script, injectionTime: .atDocumentStart, forMainFrameOnly: true))
        }
        webView = WKWebView(frame: .zero, configuration: configuration)
        super.init()
        webView.navigationDelegate = self
        webView.uiDelegate = self
        webView.allowsBackForwardNavigationGestures = true
        webView.isInspectable = false
    }

    func openAuxiliary() {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1100, height: 760),
                              styleMask: [.titled, .closable, .miniaturizable, .resizable], backing: .buffered, defer: false)
        window.title = "FFUUZZ · Review"
        window.minSize = NSSize(width: 760, height: 500)
        window.isReleasedWhenClosed = false
        window.delegate = self
        window.contentView = webView
        window.center()
        self.window = window
        window.makeKeyAndOrderFront(nil)
    }

    func rememberTheme() {
        guard origin.page(webView.url), let host else { return }
        webView.evaluateJavaScript("document.documentElement.getAttribute('data-theme')") { [weak host] value, _ in
            if let value = value as? String, value == "light" || value == "dark" { host?.savedTheme = value }
        }
    }

    func cancelDownloads() {
        let active = Array(downloads.values)
        downloads.removeAll()
        for item in active { item.download.cancel { _ in item.clean() } }
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        guard auxiliary else { host?.requestExit(); return false }
        if !downloads.isEmpty {
            let alert = NSAlert()
            alert.messageText = "Cancel downloads and close this review?"
            alert.addButton(withTitle: "Keep Open")
            alert.addButton(withTitle: "Cancel Downloads and Close")
            if alert.runModal() != .alertSecondButtonReturn { return false }
        }
        rememberTheme()
        cancelDownloads()
        return true
    }

    func windowWillClose(_ notification: Foundation.Notification) { host?.removeAuxiliary(self) }

    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        guard host?.isStopping != true else { decisionHandler(.cancel); return }
        let url = navigationAction.request.url
        if navigationAction.shouldPerformDownload {
            let allowed = origin.page(navigationAction.sourceFrame.request.url)
                && (origin.contains(url) || origin.blob(url))
            decisionHandler(allowed ? .download : .cancel)
            return
        }
        decisionHandler(origin.page(url) ? .allow : .cancel)
    }

    func webView(_ webView: WKWebView, decidePolicyFor navigationResponse: WKNavigationResponse,
                 decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
        if origin.blob(navigationResponse.response.url) { decisionHandler(.download); return }
        guard origin.page(navigationResponse.response.url) else { decisionHandler(.cancel); return }
        decisionHandler(navigationResponse.canShowMIMEType ? .allow : .cancel)
    }

    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration,
                 for navigationAction: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        guard let host, !host.isStopping, navigationAction.sourceFrame.isMainFrame, origin.page(navigationAction.sourceFrame.request.url),
              origin.page(navigationAction.request.url), navigationAction.targetFrame == nil else { return nil }
        return host.createAuxiliary(origin: origin, token: token, configuration: configuration)?.webView
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        if (error as NSError).code != NSURLErrorCancelled { host?.webFailure(self) }
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) { host?.webFailure(self) }

    func webView(_ webView: WKWebView, didReceive challenge: URLAuthenticationChallenge,
                 completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        completionHandler(.cancelAuthenticationChallenge, nil)
    }

    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping ([URL]?) -> Void) {
        guard frame.isMainFrame, origin.page(frame.request.url), host?.isStopping != true,
              let window = webView.window else { completionHandler(nil); return }
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.beginSheetModal(for: window) { result in completionHandler(result == .OK ? panel.urls : nil) }
    }

    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping () -> Void) {
        guard origin.page(frame.request.url), host?.isStopping != true else { completionHandler(); return }
        let alert = NSAlert()
        alert.messageText = "FFUUZZ"
        alert.informativeText = String(message.prefix(4096))
        alert.runModal()
        completionHandler()
    }

    func webView(_ webView: WKWebView, runJavaScriptConfirmPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping (Bool) -> Void) {
        guard origin.page(frame.request.url), host?.isStopping != true else { completionHandler(false); return }
        let alert = NSAlert()
        alert.messageText = "FFUUZZ"
        alert.informativeText = String(message.prefix(4096))
        alert.addButton(withTitle: "Cancel")
        alert.addButton(withTitle: "Continue")
        completionHandler(alert.runModal() == .alertSecondButtonReturn)
    }

    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) {
        downloads[ObjectIdentifier(download)] = SavedDownload(download)
        download.delegate = self
    }

    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) {
        downloads[ObjectIdentifier(download)] = SavedDownload(download)
        download.delegate = self
    }

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse, suggestedFilename: String,
                  completionHandler: @escaping (URL?) -> Void) {
        guard let item = downloads[ObjectIdentifier(download)], let window = webView.window,
              host?.isStopping != true else { completionHandler(nil); return }
        let panel = NSSavePanel()
        panel.nameFieldStringValue = safeDownloadFilename(suggestedFilename)
        panel.canCreateDirectories = true
        panel.beginSheetModal(for: window) { result in
            guard result == .OK, let destination = panel.url, self.host?.isStopping != true else {
                completionHandler(nil); return
            }
            do {
                let manager = FileManager.default
                let directory = destination.deletingLastPathComponent().appendingPathComponent(".ffuuzz-download-\(UUID().uuidString)", isDirectory: true)
                try manager.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
                item.directory = directory
                item.destination = destination
                item.replaceExisting = manager.fileExists(atPath: destination.path)
                let staged = directory.appendingPathComponent("download")
                item.stagedFile = staged
                completionHandler(staged)
            } catch { completionHandler(nil); self.downloadError() }
        }
    }

    func downloadDidFinish(_ download: WKDownload) {
        guard let item = downloads.removeValue(forKey: ObjectIdentifier(download)) else { return }
        defer { item.clean() }
        guard let staged = item.stagedFile, let destination = item.destination else { downloadError(); return }
        do {
            if item.replaceExisting {
                _ = try FileManager.default.replaceItemAt(destination, withItemAt: staged)
            } else {
                try FileManager.default.moveItem(at: staged, to: destination)
            }
        } catch { downloadError() }
    }

    func download(_ download: WKDownload, didFailWithError error: Error, resumeData: Data?) {
        downloads.removeValue(forKey: ObjectIdentifier(download))?.clean()
        if (error as NSError).code != NSURLErrorCancelled { downloadError() }
    }

    func download(_ download: WKDownload, willPerformHTTPRedirection response: HTTPURLResponse,
                  newRequest request: URLRequest, decisionHandler: @escaping (WKDownload.RedirectPolicy) -> Void) {
        decisionHandler(origin.contains(request.url) ? .allow : .cancel)
    }

    private func downloadError() {
        guard host?.isStopping != true else { return }
        let alert = NSAlert()
        alert.messageText = "The file could not be saved"
        alert.informativeText = "Check the destination and available space, then export again."
        alert.runModal()
    }
}

func quotedJS(_ string: String) -> String {
    let data = try! JSONSerialization.data(withJSONObject: [string])
    let array = String(data: data, encoding: .utf8)!
    return String(array.dropFirst().dropLast())
}

func safeDownloadFilename(_ name: String) -> String {
    let clean = name.unicodeScalars.map { CharacterSet.alphanumerics.contains($0) || "._-".unicodeScalars.contains($0) ? String($0) : "_" }.joined()
    return clean.isEmpty || clean == "." || clean == ".." ? "ffuuzz-export" : String(clean.prefix(180))
}

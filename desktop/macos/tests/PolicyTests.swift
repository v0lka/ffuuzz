import Foundation

@main
struct PolicyTests {
    static func main() throws {
        try checkLivePipeRead()
        checkProfileLaunchPolicy()
        checkFinishedAttemptPolicy()
        let origin = DesktopOrigin("http://127.0.0.1:48123/ui/")!
        for value in ["https://127.0.0.1:48123/ui/", "http://localhost:48123/ui/", "http://127.0.0.1/ui/",
                      "http://user@127.0.0.1:48123/ui/", "http://127.0.0.1:48123/ui/?token=secret",
                      "http://127.0.0.1:48123/ui/#secret", "http://127.0.0.1:48123/api/v1/"] {
            precondition(DesktopOrigin(value) == nil, value)
        }
        precondition(origin.page(URL(string: "http://127.0.0.1:48123/ui/campaigns/one?tab=results#review")))
        for value in ["file:///private/tmp/index.html", "javascript:alert(1)", "https://example.test/",
                      "http://127.0.0.1:48124/ui/", "http://127.0.0.1:48123/api/v1/config",
                      "http://127.0.0.1.example.test:48123/ui/", "http://user@127.0.0.1:48123/ui/"] {
            precondition(!origin.page(URL(string: value)), value)
        }
        precondition(origin.blob(URL(string: "blob:http://127.0.0.1:48123/example")))
        precondition(!origin.blob(URL(string: "blob:http://127.0.0.1:481230/example")))
        precondition(!origin.blob(URL(string: "blob:https://example.test/example")))
        precondition(validDesktopToken(String(repeating: "a", count: 32)))
        precondition(!validDesktopToken(String(repeating: "a", count: 32) + "\n"))
        precondition(!validDesktopToken("short"))
        let stopped = try JSONDecoder().decode(BackendEvent.self, from: Data("{\"schema\":1,\"type\":\"stopped\",\"ok\":true}".utf8))
        precondition(stopped.schema == 1 && stopped.ok == true)
        precondition((try? JSONDecoder().decode(BackendEvent.self, from: Data("{\"schema\":true,\"type\":\"ready\"}".utf8))) == nil)
        print("Desktop launch, origin and protocol policy checks passed")
    }

    static func checkProfileLaunchPolicy() {
        let cases: [(explicit: Bool, existing: Bool, expected: DesktopLaunchDecision)] = [
            (false, false, .launch),
            (true, false, .launch),
            // A normal reopen returns to the current host, including an explicitly selected profile.
            (false, true, .reopen),
            // The host cannot know whether another host uses the same requested profile.
            (true, true, .refuseExplicitProfile),
        ]
        for test in cases {
            let actual = desktopLaunchDecision(explicitProfile: test.explicit, hasExistingInstance: test.existing)
            if actual != test.expected {
                FileHandle.standardError.write(Data("Launch policy failed: explicit=\(test.explicit) existing=\(test.existing), expected \(test.expected), got \(actual)\n".utf8))
                exit(1)
            }
        }
        // A host-level refusal must not become a backend retry, including calls outside the button.
        for hasProcess in [false, true] {
            if canRetryDesktopBackend(quitPending: false, hasProcess: hasProcess,
                                      exitStatus: 1, stdoutClosed: true, errorCode: "APPLICATION_ALREADY_RUNNING") {
                FileHandle.standardError.write(Data("A refused explicit profile can bypass launch policy through Retry\n".utf8))
                exit(1)
            }
        }
        precondition(canRetryDesktopBackend(quitPending: false, hasProcess: false, exitStatus: nil,
                                            stdoutClosed: false, errorCode: "PROFILE_IN_USE"))
        precondition(desktopErrorMessage("APPLICATION_ALREADY_RUNNING").contains("selected profile"))
    }

    // Error-driven cleanup may finish without a user Quit; both exit and EOF are required.
    static func checkFinishedAttemptPolicy() {
        precondition(!canRetryDesktopBackend(quitPending: false, hasProcess: true, exitStatus: nil, stdoutClosed: false))
        precondition(!canRetryDesktopBackend(quitPending: false, hasProcess: true, exitStatus: 0, stdoutClosed: false))
        precondition(!canRetryDesktopBackend(quitPending: false, hasProcess: true, exitStatus: nil, stdoutClosed: true))
        precondition(canRetryDesktopBackend(quitPending: false, hasProcess: true, exitStatus: 0, stdoutClosed: true))
        precondition(canRetryDesktopBackend(quitPending: false, hasProcess: true, exitStatus: 1, stdoutClosed: true))
        precondition(!canRetryDesktopBackend(quitPending: true, hasProcess: true, exitStatus: 0, stdoutClosed: true))
        precondition(canRetryDesktopBackend(quitPending: false, hasProcess: false, exitStatus: nil, stdoutClosed: false))
        for primary in ["PROFILE_IN_USE", "RUNTIME_INTEGRITY", "STARTUP_FAILED", "PROTOCOL_INVALID"] {
            precondition(desktopStopError(primary: primary, ok: false) == primary)
            precondition(desktopStopError(primary: primary, ok: true) == primary)
        }
        precondition(desktopStopError(primary: nil, ok: false) == "SHUTDOWN_FAILED")
        precondition(desktopStopError(primary: nil, ok: true) == nil)
    }

    // Short events must arrive while the backend keeps its output pipe open.
    static func checkLivePipeRead() throws {
        let pipe = Pipe()
        let event = Data("{\"schema\":1,\"type\":\"stage\",\"stage\":\"database\"}\n".utf8)
        try pipe.fileHandleForWriting.write(contentsOf: event)
        let received = DispatchSemaphore(value: 0)
        DispatchQueue.global().async {
            if let chunk = try? readDesktopChunk(pipe.fileHandleForReading), chunk == event {
                received.signal()
            }
        }
        let timely = received.wait(timeout: .now() + 2) == .success
        try pipe.fileHandleForWriting.close()
        guard timely else { throw NSError(domain: "DesktopPolicyTests", code: 1,
            userInfo: [NSLocalizedDescriptionKey: "A short backend event was buffered until pipe closure"]) }
        let end = try readDesktopChunk(pipe.fileHandleForReading)
        precondition(end.isEmpty)
        try pipe.fileHandleForReading.close()
    }
}

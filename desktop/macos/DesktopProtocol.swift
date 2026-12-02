import Foundation
import Darwin

// Read available pipe bytes without waiting for a full Foundation read buffer.
func readDesktopChunk(_ handle: FileHandle) throws -> Data {
    var bytes = [UInt8](repeating: 0, count: 4096)
    while true {
        let count = Darwin.read(handle.fileDescriptor, &bytes, bytes.count)
        if count >= 0 { return Data(bytes.prefix(count)) }
        if errno == EINTR { continue }
        throw NSError(domain: NSPOSIXErrorDomain, code: Int(errno))
    }
}

enum DesktopLaunchDecision: Equatable {
    case launch, reopen, refuseExplicitProfile
}

func desktopLaunchDecision(explicitProfile: Bool, hasExistingInstance: Bool) -> DesktopLaunchDecision {
    guard hasExistingInstance else { return .launch }
    return explicitProfile ? .refuseExplicitProfile : .reopen
}

// Retry belongs to a finished backend attempt, never an in-progress application exit.
func canRetryDesktopBackend(quitPending: Bool, hasProcess: Bool, exitStatus: Int32?, stdoutClosed: Bool,
                            errorCode: String? = nil) -> Bool {
    !quitPending && errorCode != "APPLICATION_ALREADY_RUNNING"
        && (!hasProcess || exitStatus != nil && stdoutClosed)
}

// Keep the first diagnostic when the backend also reports unsuccessful completion.
func desktopStopError(primary: String?, ok: Bool) -> String? {
    primary ?? (ok ? nil : "SHUTDOWN_FAILED")
}

struct BackendEvent: Decodable {
    let schema: Int
    let type: String
    let stage: String?
    let url: String?
    let token: String?
    let managed_database: Bool?
    let id: String?
    let known: Bool?
    let active: Bool?
    let ok: Bool?
    let code: String?
}

struct DesktopOrigin: Equatable {
    let url: URL
    let port: Int
    var string: String { "http://127.0.0.1:\(port)" }

    init?(_ raw: String) {
        guard let parts = URLComponents(string: raw), parts.scheme == "http",
              parts.host == "127.0.0.1", let port = parts.port, (1...65535).contains(port),
              parts.user == nil, parts.password == nil, parts.query == nil, parts.fragment == nil,
              parts.path == "/ui/", let url = parts.url else { return nil }
        self.url = url
        self.port = port
    }

    func contains(_ url: URL?) -> Bool {
        guard let url, let parts = URLComponents(url: url, resolvingAgainstBaseURL: false) else { return false }
        return parts.scheme == "http" && parts.host == "127.0.0.1" && parts.port == port
            && parts.user == nil && parts.password == nil
    }

    func page(_ url: URL?) -> Bool {
        guard contains(url), let url else { return false }
        return url.path == "/ui" || url.path.hasPrefix("/ui/")
    }

    func blob(_ url: URL?) -> Bool {
        guard let url, url.scheme == "blob" else { return false }
        return url.absoluteString.hasPrefix("blob:\(string)/")
    }
}

func validDesktopToken(_ token: String) -> Bool {
    let bytes = token.utf8
    return (32...512).contains(bytes.count) && bytes.allSatisfy {
        (65...90).contains($0) || (97...122).contains($0) || (48...57).contains($0) || $0 == 45 || $0 == 95
    }
}

func desktopErrorMessage(_ code: String?) -> String {
    switch code {
    case "APPLICATION_ALREADY_RUNNING": return "Close the running FFUUZZ application, then launch again with the selected profile. This launch has not opened that profile."
    case "PROFILE_IN_USE": return "This profile is already open in another FFUUZZ process. Close that process, then try again."
    case "PROFILE_NOT_PRIVATE", "PROFILE_UNSAFE", "PROFILE_INVALID", "INVALID_DESKTOP_PROFILE": return "FFUUZZ cannot use this data folder safely. Its files must be private to your account."
    case "RUNTIME_INVALID", "RUNTIME_MISSING", "RUNTIME_INTEGRITY", "BUNDLE_INVALID": return "The bundled database could not be verified. Reinstall a complete FFUUZZ application. Your saved data has not been reset."
    case "VERSION_MISMATCH", "DATABASE_VERSION_MISMATCH", "MAJOR_UPGRADE_REQUIRED": return "This saved database needs a compatible FFUUZZ version or a separate migration. It has not been replaced."
    case "DISK_FULL", "INSUFFICIENT_SPACE": return "There is not enough free disk space. Free some space, then try again."
    case "DATABASE_START_FAILED", "DATABASE_UNAVAILABLE": return "The local database could not start. FFUUZZ has not reset your saved data."
    case "APPLICATION_START_FAILED", "STARTUP_FAILED", "DESKTOP_STARTUP_FAILED", "DESKTOP_NOT_READY": return "FFUUZZ could not finish starting. Your existing data has not been reset."
    case "INVALID_DESKTOP_SETTINGS": return "Some saved settings cannot be used by the desktop application. Review your application profile settings, then try again."
    case "DESKTOP_UNSUPPORTED": return "This FFUUZZ application requires macOS 14 or later on Apple Silicon."
    case "DESKTOP_LISTENER_FAILED": return "FFUUZZ could not open its private local connection. Close any conflicting application and try again."
    case "DESKTOP_TOKEN_FAILED": return "FFUUZZ could not prepare a secure local connection. Try opening the application again."
    case "SHUTDOWN_FAILED": return "FFUUZZ could not confirm a clean shutdown. Recent changes may need recovery on the next launch."
    case "PROTOCOL_INVALID", "INVALID_HOST_COMMAND": return "The application and its background component could not communicate safely."
    case "BACKEND_EXITED": return "The background component stopped unexpectedly. Recent changes may need recovery on the next launch."
    default: return "FFUUZZ encountered a problem. Your saved data has not been reset."
    }
}

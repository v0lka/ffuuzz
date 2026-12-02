import AppKit
import WebKit

// An isolated HTTP fixture verifies WebKit behavior without a user database.
final class WKLoopbackProbe: NSObject, NSApplicationDelegate, WKNavigationDelegate, WKDownloadDelegate {
    private var webView: WKWebView!
    private var window: NSWindow!
    private var origin: DesktopOrigin!
    private var destination: URL!
    private var authorized = false
    private var observation: NSKeyValueObservation?
    private var retainedDownload: WKDownload?

    func applicationDidFinishLaunching(_ notification: Foundation.Notification) {
        guard CommandLine.arguments.count == 3, let origin = DesktopOrigin(CommandLine.arguments[1]) else {
            finish("Invalid probe arguments", code: 1)
        }
        self.origin = origin
        destination = URL(fileURLWithPath: CommandLine.arguments[2])
        let configuration = WKWebViewConfiguration()
        configuration.websiteDataStore = .nonPersistent()
        let script = "if (location.origin === \(quotedJS(origin.string))) window.__FFUUZZ_DESKTOP__ = {token: 'native-probe-token'};"
        configuration.userContentController.addUserScript(WKUserScript(source: script, injectionTime: .atDocumentStart, forMainFrameOnly: true))
        webView = WKWebView(frame: NSRect(x: 0, y: 0, width: 800, height: 600), configuration: configuration)
        webView.navigationDelegate = self
        window = NSWindow(contentRect: webView.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.contentView = webView
        observation = webView.observe(\.title, options: [.new]) { [weak self] view, _ in
            if view.title == "AUTH_OK" { self?.authorized = true }
            if view.title == "AUTH_FAILED" { self?.finish("Native bootstrap or authenticated local fetch failed", code: 1) }
        }
        webView.load(URLRequest(url: origin.url))
        DispatchQueue.main.asyncAfter(deadline: .now() + 20) { self.finish("WebKit probe timed out", code: 1) }
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        if action.shouldPerformDownload {
            guard origin.page(action.sourceFrame.request.url), origin.blob(action.request.url) else {
                finish("Blob download had an unexpected origin", code: 1)
            }
            decisionHandler(.download)
        } else { decisionHandler(origin.page(action.request.url) ? .allow : .cancel) }
    }

    func webView(_ webView: WKWebView, decidePolicyFor response: WKNavigationResponse,
                 decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
        if origin.blob(response.response.url) { decisionHandler(.download) }
        else { decisionHandler(origin.page(response.response.url) ? .allow : .cancel) }
    }

    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) {
        retainedDownload = download
        download.delegate = self
    }

    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) {
        retainedDownload = download
        download.delegate = self
    }

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse, suggestedFilename: String,
                  completionHandler: @escaping (URL?) -> Void) { completionHandler(destination) }

    func downloadDidFinish(_ download: WKDownload) {
        guard authorized, (try? String(contentsOf: destination, encoding: .utf8)) == "ffuuzz-native-blob" else {
            finish("Blob contents or authenticated state did not match", code: 1)
        }
        finish("WK loopback + CSP + documentStart credential + native blob download passed", code: 0)
    }

    func download(_ download: WKDownload, didFailWithError error: Error, resumeData: Data?) {
        finish("Native blob download failed", code: 1)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        if (error as NSError).code != NSURLErrorCancelled { finish("Local WebKit navigation failed: \((error as NSError).code)", code: 1) }
    }

    private func finish(_ message: String, code: Int32) -> Never {
        print(message)
        fflush(stdout)
        Darwin.exit(code)
    }
}

@main
struct WKProbeMain {
    static func main() {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        let probe = WKLoopbackProbe()
        app.delegate = probe
        app.run()
    }
}

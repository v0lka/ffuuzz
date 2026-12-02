import AppKit

let app = NSApplication.shared
let host = DesktopHost()
app.delegate = host
app.run()

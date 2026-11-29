import AppKit
import Foundation

// A browser-based app still needs a visible error when its background service
// cannot start. Successful launches show no Dock icon or terminal window.
let application = NSApplication.shared
application.setActivationPolicy(.accessory)
let process = Process()
process.executableURL = Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS/openplayx-connector")
process.arguments = ["desktop"] + Array(CommandLine.arguments.dropFirst())
let output = Pipe()
process.standardOutput = output
process.standardError = output
var failure: String?
do {
    try process.run()
    let data = output.fileHandleForReading.readDataToEndOfFile()
    process.waitUntilExit()
    if process.terminationStatus != 0 {
        failure = String(data: data, encoding: .utf8) ?? "Connector could not start."
    }
} catch {
    failure = error.localizedDescription
}
if let failure = failure {
    let alert = NSAlert()
    alert.messageText = "OpenPlayX Connector"
    alert.informativeText = failure.trimmingCharacters(in: .whitespacesAndNewlines)
    alert.alertStyle = .warning
    alert.addButton(withTitle: "OK")
    application.activate(ignoringOtherApps: true)
    alert.runModal()
    exit(1)
}

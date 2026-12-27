import AppKit

/// Runs the dashcam inside the app bundle in a new terminal window.
enum Terminal {
    /// Opens a script that runs dashcam with arguments on the store in dataDir, with sudo when this
    /// user may not read the store. Opening a file needs no Automation permission.
    static func dashcam(_ arguments: [String], dataDir: String) throws {
        let dashcam = Bundle.main.bundleURL.appending(path: "Contents/Helpers/dashcam").path
        let command = ([dashcam] + arguments + ["--data-dir", dataDir]).map(quoted).joined(separator: " ")
        let script = """
            #!/bin/sh
            rm -f -- "$0"
            if [ -r \(quoted(dataDir)) ]; then
              exec \(command)
            fi
            echo "Only root can read the store, so sudo asks for your password."
            exec sudo \(command)

            """
        let file = FileManager.default.temporaryDirectory.appending(path: "dashcam-\(UUID().uuidString).command")
        guard FileManager.default.createFile(atPath: file.path, contents: Data(script.utf8), attributes: [.posixPermissions: 0o700]) else {
            throw AskError.failed("the script for Terminal could not be written")
        }
        NSWorkspace.shared.open(file)
    }

    private static func quoted(_ text: String) -> String {
        "'" + text.replacing("'", with: "'\\''") + "'"
    }
}

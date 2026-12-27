import AppKit
import ServiceManagement

/// The menu bar item. It asks dashcamd for its status every 5 s and shows it; every decision about
/// a pause is dashcamd's.
@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSMenuDelegate {
    private enum Key {
        /// Where the control socket is, for a dashcamd run with another --socket.
        static let socket = "socket"
        static let cursorRow = "cursorRow"
        static let cursorTime = "cursorTime"
        static let loginItemSet = "loginItemSet"
    }

    private let defaults = UserDefaults.standard
    private let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
    private let menu = NSMenu()
    private lazy var dashcamd = Dashcamd(socket: defaults.string(forKey: Key.socket) ?? "/var/run/dashcamd.sock")

    private var latest: Result<Status, AskError> = .failure(.notRunning)
    private var asking = false
    private var menuIsOpen = false
    /// The alerts the badge showed when the menu was opened.
    private var alertsAtOpen = 0

    func applicationDidFinishLaunching(_: Notification) {
        menu.delegate = self
        menu.autoenablesItems = false
        item.menu = menu
        item.button?.imagePosition = .imageLeading
        showIcon()
        startAtLoginOnFirstLaunch()
        let timer = Timer(timeInterval: 5, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated { self?.poll() }
        }
        // In the common modes, so it also fires while the menu is open.
        RunLoop.main.add(timer, forMode: .common)
        poll()
    }

    // MARK: Status

    private func poll() {
        guard !asking else { return }
        asking = true
        let after = seen
        Task {
            let reply = await dashcamd.ask(Request(op: "status", after: after))
            asking = false
            // The menu was opened meanwhile, so this reply counts alerts the user has seen.
            guard after == seen else { return poll() }
            show(reply.flatMap(Self.status))
        }
    }

    /// The status in reply, with what dashcamd could not read of the store as a notice.
    private static func status(in reply: Reply) -> Result<Status, AskError> {
        guard var status = reply.status else { return .failure(.failed(reply.error ?? "dashcamd gave no status")) }
        if let error = reply.error { status.notices = (status.notices ?? []) + [error] }
        return .success(status)
    }

    private func show(_ result: Result<Status, AskError>) {
        let changed = latest.outline != result.outline
        latest = result
        showIcon()
        guard menuIsOpen else { return }
        // A rebuild drops the highlight under the pointer, so an open menu is rebuilt only for a change.
        if changed {
            build()
        } else {
            menu.items.first?.title = Self.cut(result.line)
        }
    }

    private func showIcon() {
        let alerts = latest.status?.alerts ?? 0
        item.button?.image = StatusIcon.image(latest.state)
        item.button?.title = alerts > 0 ? String(alerts) : ""
    }

    /// How far the store was written when the menu was last opened. It is kept, so the badge still
    /// counts from there after the app restarts.
    private var seen: Cursor? {
        get {
            defaults.string(forKey: Key.cursorTime).map { Cursor(row: Int64(defaults.integer(forKey: Key.cursorRow)), time: $0) }
        }
        set {
            defaults.set(newValue?.row, forKey: Key.cursorRow)
            defaults.set(newValue?.time, forKey: Key.cursorTime)
        }
    }

    // MARK: Menu

    func menuNeedsUpdate(_: NSMenu) {
        alertsAtOpen = latest.status?.alerts ?? 0
        build()
    }

    func menuWillOpen(_: NSMenu) {
        menuIsOpen = true
        if case .success(var status) = latest, let cursor = status.cursor {
            seen = cursor
            status.alerts = 0
            latest = .success(status)
            showIcon()
        }
        poll()
    }

    func menuDidClose(_: NSMenu) {
        menuIsOpen = false
    }

    private func build() {
        menu.removeAllItems()
        note(latest.line)
        let status = latest.status
        if alertsAtOpen > 0 {
            note(alertsAtOpen == 1 ? "1 new HIGH or CRITICAL event" : "\(alertsAtOpen) new HIGH or CRITICAL events")
        }
        for notice in status?.notices ?? [] { note(notice) }
        if let status {
            menu.addItem(.separator())
            addPauseItems(paused: status.state == .paused)
            addSessions(status.sessions)
        }
        menu.addItem(.separator())
        add("Run Health Check") { [weak self] in self?.runHealthCheck() }
        add("Open Log Folder", enabled: status != nil) { [weak self] in self?.openLogFolder() }
        menu.addItem(.separator())
        let login = add("Start at Login") { [weak self] in self?.toggleLoginItem() }
        login.state = SMAppService.mainApp.status == .enabled ? .on : .off
        // Quitting hides the icon only: dashcamd keeps recording.
        add("Quit Dashcam Menu") { NSApplication.shared.terminate(nil) }
    }

    private func addPauseItems(paused: Bool) {
        if paused {
            add("Resume Recording…") { [weak self] in self?.request(Request(op: "resume")) }
            return
        }
        for (title, seconds) in [("Pause for 15 Minutes…", 15 * 60), ("Pause for 1 Hour…", 60 * 60), ("Pause Until I Resume…", 0)] {
            add(title) { [weak self] in self?.request(Request(op: "pause", forSeconds: seconds)) }
        }
    }

    private func addSessions(_ sessions: [Session]) {
        guard !sessions.isEmpty else { return }
        menu.addItem(.separator())
        menu.addItem(.sectionHeader(title: "Recent Sessions"))
        for session in sessions {
            add(session.line) { [weak self] in self?.dashcam(["query", "--session", session.id]) }
        }
    }

    @discardableResult
    private func add(_ title: String, enabled: Bool = true, _ action: @escaping @MainActor () -> Void) -> NSMenuItem {
        let item = ActionItem(title, action)
        item.isEnabled = enabled
        menu.addItem(item)
        return item
    }

    /// Adds a line of text that cannot be chosen, with all of it in its tooltip.
    private func note(_ text: String) {
        let item = NSMenuItem(title: Self.cut(text), action: nil, keyEquivalent: "")
        item.toolTip = text
        item.isEnabled = false
        menu.addItem(item)
    }

    /// text cut to the width of a menu.
    private static func cut(_ text: String) -> String {
        text.count > 90 ? text.prefix(89) + "…" : text
    }

    // MARK: Actions

    private func request(_ request: Request) {
        Task {
            guard let answer = await dashcamd.askWithApproval(request) else { return }
            switch answer {
            case .failure(let error): complain(error.message)
            case .success(let reply): if let error = reply.error { complain(error) }
            }
            poll()
        }
    }

    private func dashcam(_ arguments: [String]) {
        guard let dataDir = latest.status?.dataDir else { return }
        do {
            try Terminal.dashcam(arguments, dataDir: dataDir)
        } catch {
            complain((error as? AskError)?.message ?? error.localizedDescription)
        }
    }

    /// Runs dashcam doctor, also when dashcamd does not answer: that is when it helps most. dashcam
    /// then looks in its default folder.
    private func runHealthCheck() {
        do {
            try Terminal.dashcam(["doctor", "--socket", dashcamd.socket], dataDir: latest.status?.dataDir)
        } catch {
            complain((error as? AskError)?.message ?? error.localizedDescription)
        }
    }

    /// Opens the store in Finder, or shows where it is when this user may not read it.
    private func openLogFolder() {
        guard let dataDir = latest.status?.dataDir else { return }
        let folder = URL(filePath: dataDir, directoryHint: .isDirectory)
        if FileManager.default.isReadableFile(atPath: dataDir) {
            NSWorkspace.shared.open(folder)
        } else {
            NSWorkspace.shared.activateFileViewerSelecting([folder])
        }
    }

    private func startAtLoginOnFirstLaunch() {
        guard !defaults.bool(forKey: Key.loginItemSet) else { return }
        defaults.set(true, forKey: Key.loginItemSet)
        try? SMAppService.mainApp.register()
    }

    private func toggleLoginItem() {
        let service = SMAppService.mainApp
        do {
            if service.status == .enabled { try service.unregister() } else { try service.register() }
        } catch {
            complain("Start at Login could not be changed: " + error.localizedDescription)
        }
        if service.status == .requiresApproval { SMAppService.openSystemSettingsLoginItems() }
    }

    private func complain(_ message: String) {
        let alert = NSAlert()
        alert.messageText = "Dashcam"
        alert.informativeText = message
        NSApplication.shared.activate()
        alert.runModal()
    }
}

/// A menu item that runs a closure.
private final class ActionItem: NSMenuItem {
    private let run: @MainActor () -> Void

    init(_ title: String, _ run: @escaping @MainActor () -> Void) {
        self.run = run
        super.init(title: title, action: #selector(choose), keyEquivalent: "")
        target = self
    }

    @available(*, unavailable)
    required init(coder _: NSCoder) { fatalError("not used") }

    @MainActor @objc private func choose() { run() }
}

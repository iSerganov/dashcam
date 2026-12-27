import Foundation

extension RecordingState {
    var title: String {
        switch self {
        case .recording: "Recording"
        case .paused: "Paused"
        case .degraded: "Degraded"
        case .stopped: "Not running"
        }
    }
}

extension Result where Success == Status, Failure == AskError {
    var status: Status? { try? get() }

    /// The icon's state. Only a missing or refusing socket means dashcamd is not running.
    var state: RecordingState {
        switch self {
        case .success(let status): status.state
        case .failure(.notRunning): .stopped
        case .failure(.failed): .degraded
        }
    }

    /// The menu's first line, such as "Recording · 3 agent sessions today · last event 2 sec. ago".
    var line: String {
        switch self {
        case .success(let status): status.line
        case .failure(.notRunning): AskError.notRunning.message
        case .failure(let error): "Degraded: " + error.message
        }
    }

    /// What the menu shows but for its first line, whose times change with every reply.
    var outline: Outline {
        Outline(state: state, paused: status?.paused, sessions: status?.sessions, notices: status?.notices)
    }
}

struct Outline: Equatable {
    var state: RecordingState
    var paused: Pause?
    var sessions: [Session]?
    var notices: [String]?
}

extension Status {
    fileprivate var line: String {
        var parts = [paused?.line ?? state.title + (reason.map { ": " + $0 } ?? "")]
        parts.append(sessionsToday == 1 ? "1 agent session today" : "\(sessionsToday) agent sessions today")
        if let lastEvent {
            parts.append("last event " + lastEvent.formatted(.relative(presentation: .numeric, unitsStyle: .abbreviated)))
        }
        return parts.joined(separator: " · ")
    }
}

extension Pause {
    /// Who paused and until when, such as "Paused by dev from the app until 14:17".
    fileprivate var line: String {
        let user = getpwuid(uid).map { String(cString: $0.pointee.pw_name) } ?? "user \(uid)"
        let from = by == "app" ? "the app" : "the command line"
        return "Paused by \(user) from \(from) " + (until.map { "until " + $0.shortTime } ?? "until resumed")
    }
}

extension Session {
    /// Such as "claude-code · payments-api · 14:02 · CRITICAL".
    var line: String {
        let folder = workspace.map { URL(filePath: $0).lastPathComponent }
        return [agent, folder, started.shortTime, worst].compactMap(\.self).joined(separator: " · ")
    }
}

extension Date {
    /// The time of day, with the date before it on any day but today.
    fileprivate var shortTime: String {
        let time = Date.FormatStyle.dateTime.hour().minute()
        return formatted(Calendar.current.isDateInToday(self) ? time : time.month(.abbreviated).day())
    }
}

import Foundation

/// What dashcamd answers on its control socket, as internal/control/server.go writes it.
struct Reply: Decodable, Sendable {
    var error: String?
    var status: Status?
}

struct Status: Decodable, Sendable {
    var state: RecordingState
    var reason: String?
    var paused: Pause?
    var dataDir: String
    var sessionsToday: Int
    var lastEvent: Date?
    var alerts: Int
    var cursor: Cursor?
    var sessions: [Session]
    var notices: [String]?
}

enum RecordingState: String, Decodable, Sendable {
    case recording, paused, degraded, stopped
}

struct Pause: Decodable, Equatable, Sendable {
    var by: String
    var uid: UInt32
    var since: Date
    var until: Date?
}

struct Session: Decodable, Equatable, Sendable {
    var id: String
    var agent: String
    var workspace: String?
    var started: Date
    var worst: String
}

/// Marks how far the store was written. The time stays text, so it goes back to dashcamd with the
/// nanoseconds that Date would round off.
struct Cursor: Codable, Equatable, Sendable {
    var row: Int64
    var time: String
}

struct Request: Encodable, Sendable {
    var op: String
    var after: Cursor?
    var forSeconds: Int?
    var authorization: Data?
}

enum AskError: Error {
    case notRunning
    case failed(String)

    var message: String {
        switch self {
        case .notRunning: "dashcamd is not running"
        case .failed(let what): what
        }
    }
}

/// Sends requests to dashcamd's control socket, one connection each.
struct Dashcamd: Sendable {
    var socket: String

    func ask(_ request: Request) async -> Result<Reply, AskError> {
        await offMain { exchange(request) }
    }

    /// Asks macOS for the user's approval, with its own dialog, and sends request with it. Returns
    /// nil when the user cancels.
    func askWithApproval(_ request: Request) async -> Result<Reply, AskError>? {
        await offMain {
            withApproval { approval in
                var approved = request
                approved.authorization = approval
                return exchange(approved)
            }
        }
    }

    private func exchange(_ request: Request) -> Result<Reply, AskError> {
        do {
            let encoder = JSONEncoder()
            encoder.keyEncodingStrategy = .convertToSnakeCase
            let answer = try send(encoder.encode(request))
            return .success(try Self.decoder().decode(Reply.self, from: answer))
        } catch let error as AskError {
            return .failure(error)
        } catch {
            return .failure(.failed("dashcamd's reply could not be read"))
        }
    }

    /// Writes request and reads until dashcamd closes the connection. A busy dashcamd replies without
    /// reading the request, so the reply is read even when the write fails.
    private func send(_ request: Data) throws -> Data {
        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw AskError.failed(Self.problem(errno)) }
        defer { close(fd) }
        var on: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
        var limit = timeval(tv_sec: 3, tv_usec: 0)
        for option in [SO_RCVTIMEO, SO_SNDTIMEO] {
            setsockopt(fd, SOL_SOCKET, option, &limit, socklen_t(MemoryLayout<timeval>.size))
        }
        try connect(fd)
        _ = request.withUnsafeBytes { write(fd, $0.baseAddress, $0.count) }

        var reply = Data()
        var chunk = [UInt8](repeating: 0, count: 16 << 10)
        while true {
            let n = read(fd, &chunk, chunk.count)
            if n == 0 { return reply }
            guard n > 0 else { throw AskError.failed("dashcamd does not answer") }
            reply.append(contentsOf: chunk[..<n])
        }
    }

    private func connect(_ fd: Int32) throws {
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        guard socket.utf8.count < MemoryLayout.size(ofValue: address.sun_path) else {
            throw AskError.failed("the socket's path is too long")
        }
        withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: socket.utf8) }
        let connected = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard connected == 0 else {
            throw [ENOENT, ECONNREFUSED].contains(errno) ? AskError.notRunning : .failed(Self.problem(errno))
        }
    }

    private static func problem(_ code: Int32) -> String {
        code == EACCES ? "only an administrator can reach dashcamd" : "dashcamd cannot be reached: " + String(cString: strerror(code))
    }

    private static func decoder() -> JSONDecoder {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .custom { decoder in
            // Go writes up to nine digits of a second, which the ISO 8601 parser does not take.
            let text = try decoder.singleValueContainer().decode(String.self).replacing(/\.\d+/, with: "")
            return try Date(text, strategy: .iso8601)
        }
        return decoder
    }
}

/// Runs work that blocks, such as a socket read or macOS's dialog, on a background thread.
private func offMain<T: Sendable>(_ work: @escaping @Sendable () -> T) async -> T {
    await withCheckedContinuation { continuation in
        DispatchQueue.global(qos: .userInitiated).async { continuation.resume(returning: work()) }
    }
}

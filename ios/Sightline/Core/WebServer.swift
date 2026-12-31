import CryptoKit
import Foundation

/// What the web server shows and controls. Called on its threads.
protocol WebSite: AnyObject {
    var name: String { get }
    var version: String { get }
    /// A file of the web page, or nil.
    func page(_ name: String) -> Data?
    /// Runs a command; returns nil, or a plain-language error.
    func command(_ cmd: JSON) -> String?
    /// Recordings and photos on this phone.
    func files() -> [URL]
    /// Why browsers cannot connect, or nil.
    func onTrouble(_ why: String?)
}

/// Standalone mode: the hub's web page and the part of its API that makes sense
/// on a phone (see server/internal/web), so a browser needs no hub. As on the
/// hub, watching is open to the network and changing anything needs the PIN.
final class WebServer {
    private static let cookie = "sightline_session"
    private static let maxConnections = 40
    private static let maxViewers = 8
    private static let cameraID = "phone"
    private static let types = ["html": "text/html; charset=utf-8", "css": "text/css; charset=utf-8", "js": "text/javascript; charset=utf-8"]

    private let port: Int
    private let client: CameraClient
    private weak var site: WebSite?
    private let pin: PinLock
    /// Whether to answer a connection that came in on this address of the phone.
    private let allowed: (String) -> Bool
    private let lock = NSLock()
    private var open: [ObjectIdentifier: Socket] = [:]
    private var viewers = 0
    private var stopped = false
    private var _boundPort = 0

    init(port: Int, pin: String, secret: Data, client: CameraClient, site: WebSite,
         allowed: @escaping (String) -> Bool = { $0 == "127.0.0.1" || localAddresses().contains($0) }) {
        self.port = port
        self.pin = PinLock(pin: pin, secret: secret)
        self.client = client
        self.site = site
        self.allowed = allowed
    }

    /// For tests, which ask for port 0.
    var boundPort: Int { lock.withLock { _boundPort } }
    private var isStopped: Bool { lock.withLock { stopped } }

    func start() {
        startThread("web-accept") { [self] in
            while !isStopped {
                do {
                    let l = try Listener(port: port, everywhere: true)
                    lock.withLock { _boundPort = l.port }
                    site?.onTrouble(nil)
                    while !isStopped { if let s = try l.accept(0.5, timeout: 10) { admit(s) } }
                } catch {
                    if isStopped { return }
                    site?.onTrouble("Browsers cannot connect: \(error.localizedDescription)")
                    sleep(3)
                }
            }
        }
    }

    func stop() {
        let all = lock.withLock { () -> [Socket] in stopped = true; return Array(open.values) }
        all.forEach { $0.close() }
    }

    private func admit(_ s: Socket) {
        let ok = s.localAddress.map(allowed) == true && lock.withLock { () -> Bool in
            if stopped || open.count >= Self.maxConnections { return false }
            open[ObjectIdentifier(s)] = s
            return true
        }
        if !ok { return s.close() }
        startThread("web") { [self] in
            serve(s)
            s.close()
            _ = lock.withLock { open.removeValue(forKey: ObjectIdentifier(s)) }
        }
    }

    // MARK: HTTP: one request per connection

    /// Reads ahead, so single bytes are cheap.
    private final class Input {
        private let socket: Socket
        private var buffer = Data()
        init(_ s: Socket) { socket = s }

        func read(_ n: Int) throws -> Data {
            while buffer.count < n {
                let more = try socket.readSome(16 << 10)
                if more.isEmpty { throw LinkError("closed") }
                buffer.append(more)
            }
            defer { buffer = Data(buffer.dropFirst(n)) }
            return Data(buffer.prefix(n))
        }

        func line() throws -> String {
            var from = buffer.startIndex
            while true {
                if let end = buffer[from...].firstIndex(of: 10) {
                    if end >= 8 << 10 { throw Failure(431, "request too large") }
                    let l = String(decoding: buffer[..<end], as: UTF8.self)
                    buffer = Data(buffer[(end + 1)...])
                    return l.hasSuffix("\r") ? String(l.dropLast()) : l
                }
                if buffer.count >= 8 << 10 { throw Failure(431, "request too large") }
                from = buffer.endIndex
                let more = try socket.readSome(16 << 10)
                if more.isEmpty { throw LinkError("closed") }
                buffer.append(more)
            }
        }
    }

    private struct Request {
        let method, path, query: String
        let headers: [String: String]
        let body: Data
        let from: String
        func json() throws -> JSON {
            if body.isEmpty { return [:] }
            do { return try JSON(body) } catch { throw Failure(400, "The app did not understand that") }
        }
    }

    private struct Failure: Error {
        let code: Int, message: String
        init(_ c: Int, _ m: String) { code = c; message = m }
    }

    private func serve(_ s: Socket) {
        do {
            let input = Input(s)
            guard let r = try read(input, s) else { return }
            if r.path.hasPrefix("/ws/stream/") { try watch(r, s, input) } else { try answer(r, s) }
        } catch let f as Failure {
            try? json(s, f.code, ["error": f.message])
        } catch {} // the browser went away
    }

    private func read(_ input: Input, _ s: Socket) throws -> Request? {
        let first = try input.line().split(separator: " ")
        if first.count != 3 { return nil }
        var headers: [String: String] = [:]
        while true {
            let h = try input.line()
            if h.isEmpty { break }
            if headers.count >= 100 { throw Failure(431, "request too large") }
            let p = h.split(separator: ":", maxSplits: 1).map { $0.trimmingCharacters(in: .whitespaces) }
            if p.count == 2 { headers[p[0].lowercased()] = p[1] }
        }
        guard let size = Int(headers["content-length"] ?? "0") else { throw Failure(400, "bad request") }
        if !(0...64 << 10).contains(size) { throw Failure(413, "request too large") }
        let body = try input.read(size)
        let target = first[1].split(separator: "?", maxSplits: 1, omittingEmptySubsequences: false)
        guard let path = String(target[0]).removingPercentEncoding else { throw Failure(400, "bad request") }
        return Request(method: String(first[0]), path: path, query: target.count > 1 ? String(target[1]) : "", headers: headers, body: body, from: s.peerAddress ?? "")
    }

    private func authed(_ r: Request) -> Bool {
        let c = (r.headers["cookie"] ?? "").split(separator: ";").map { $0.trimmingCharacters(in: .whitespaces) }.first { $0.hasPrefix(Self.cookie + "=") }
        return pin.valid(String((c ?? "").dropFirst(Self.cookie.count + 1)))
    }

    private func needPin(_ r: Request) throws { if !authed(r) { throw Failure(401, "enter the PIN to change settings") } }

    private func answer(_ r: Request, _ s: Socket) throws {
        guard let site else { throw Failure(503, "The app is closing") }
        let ok: JSON = ["ok": true]
        func tail(_ prefix: String) -> String? { r.path.hasPrefix(prefix) ? String(r.path.dropFirst(prefix.count)) : nil }
        switch r.method + " " + r.path {
        case "GET /api/info":
            return try json(s, 200, ["name": site.name, "version": site.version, "authed": authed(r), "pin_required": true, "rtsp_port": 0, "standalone": true] as JSON)
        case "GET /api/cameras": return try json(s, 200, [camera()])
        case "POST /api/login":
            if let (code, why) = pin.check(r.from, try r.json().text("pin")) { throw Failure(code, why) }
            return try json(s, 200, ok, ["Set-Cookie: \(Self.cookie)=\(pin.issue()); Path=/; Max-Age=\(PinLock.days * 86400); HttpOnly; SameSite=Strict"])
        case "POST /api/logout": return try json(s, 200, ok, ["Set-Cookie: \(Self.cookie)=; Path=/; Max-Age=0"])
        case "GET /api/pairings": try needPin(r); return try json(s, 200, [JSON]())
        case "GET /api/recordings":
            let dates = ISO8601DateFormatter()
            return try json(s, 200, site.files().map { f -> JSON in
                let v = try? f.resourceValues(forKeys: [.fileSizeKey, .contentModificationDateKey])
                return ["camera": site.name, "name": f.lastPathComponent, "path": f.lastPathComponent, "kind": Self.isPhoto(f) ? "snapshot" : "recording",
                        "source": "phone", "size": v?.fileSize ?? 0, "time": dates.string(from: v?.contentModificationDate ?? Date())]
            })
        default: break
        }
        if r.method == "POST", let rest = tail("/api/cameras/") {
            try needPin(r)
            let p = rest.split(separator: "/").map(String.init)
            if p.count != 2 || !Self.known(p[0]) { throw Failure(404, "no such camera") }
            if let why = site.command(try command(p[1], r)) { throw Failure(502, why) }
            return try json(s, 200, ok)
        }
        if r.method == "DELETE", let name = tail("/api/recordings/") {
            try needPin(r)
            do { try FileManager.default.removeItem(at: file(name)) } catch { throw Failure(404, "no such file") }
            return try json(s, 200, ok)
        }
        guard r.method == "GET" else { throw Failure(404, "not found") }
        if let name = tail("/files/") { return try send(r, file(name), s) }
        let name = r.path == "/" || r.path.hasPrefix("/view/") ? "index.html" : String(r.path.dropFirst())
        guard !name.contains("/"), let type = Self.types[(name as NSString).pathExtension], let data = site.page(name) else { throw Failure(404, "not found") }
        try head(s, 200, type, data.count, ["Cache-Control: no-cache"], data)
    }

    private static func known(_ id: String) -> Bool { id == cameraID || id == "default" }
    private static func isPhoto(_ f: URL) -> Bool { f.pathExtension == "jpg" }

    /// Only names from the list are ever opened, so a path cannot lead elsewhere.
    private func file(_ name: String) throws -> URL {
        guard let f = site?.files().first(where: { $0.lastPathComponent == name }) else { throw Failure(404, "no such file") }
        return f
    }

    private func command(_ what: String, _ r: Request) throws -> JSON {
        let body = try r.json()
        switch what {
        case "control": return body
        case "snapshot": return ["cmd": "snapshot"]
        case "record":
            if body.text("where") != "phone" { throw Failure(409, "There is no homelab here. Record on the phone instead") }
            return body.text("action") == "start" ? ["cmd": "record_start", "quality": body["quality"] as? String ?? "high"] : ["cmd": "record_stop"]
        default: throw Failure(404, "not found")
        }
    }

    private func camera() -> JSON {
        let d = client.described()
        return ["id": Self.cameraID, "name": site?.name ?? "", "platform": "ios", "online": true, "path": "wifi", "caps": d.caps?["caps"] ?? NSNull(),
                "state": d.state?["state"] ?? NSNull(), "viewers": lock.withLock { viewers }, "controllable": true]
    }

    private func send(_ r: Request, _ f: URL, _ s: Socket) throws {
        guard let h = try? FileHandle(forReadingFrom: f), let size = try? Int(h.seekToEnd()) else { throw Failure(404, "no such file") }
        let asked = r.headers["range"]
        guard let part = Self.range(asked, size) else { throw Failure(416, "no such part") }
        var extra = ["Accept-Ranges: bytes"]
        if asked != nil { extra.append("Content-Range: bytes \(part.lowerBound)-\(part.upperBound - 1)/\(size)") }
        if r.query.split(separator: "&").contains("download=1") { extra.append("Content-Disposition: attachment; filename=\"\(f.lastPathComponent)\"") }
        try head(s, asked == nil ? 200 : 206, Self.isPhoto(f) ? "image/jpeg" : "video/mp4", part.count, extra)
        try h.seek(toOffset: UInt64(part.lowerBound))
        var left = part.count
        while left > 0 {
            try autoreleasepool {
                guard let d = try h.read(upToCount: min(left, 64 << 10)), !d.isEmpty else { throw LinkError("the file got shorter") }
                try s.write(d)
                left -= d.count
            }
        }
    }

    /// The bytes a Range header asks for, everything without one, nil if impossible.
    static func range(_ header: String?, _ size: Int) -> Range<Int>? {
        guard let header else { return 0..<size }
        let p = header.dropFirst(6).split(separator: "-", omittingEmptySubsequences: false)
        func number(_ s: Substring) -> Int?? { s.isEmpty ? .some(nil) : s.count <= 18 && s.allSatisfy { ("0"..."9").contains($0) } ? Int(s).map { .some($0) } : nil }
        guard header.hasPrefix("bytes="), p.count == 2, let a = number(p[0]), let b = number(p[1]) else { return nil }
        let from: Int, to: Int
        if let a { from = a; to = min(b ?? size - 1, size - 1) } else if let b { from = max(size - b, 0); to = size - 1 } else { return nil }
        return from <= to ? from..<to + 1 : nil
    }

    private func json(_ s: Socket, _ code: Int, _ body: Any, _ extra: [String] = []) throws {
        let b = try JSONSerialization.data(withJSONObject: body)
        try head(s, code, "application/json", b.count, extra, b)
    }

    private func head(_ s: Socket, _ code: Int, _ type: String, _ size: Int, _ extra: [String] = [], _ body: Data = Data()) throws {
        let lines = ["HTTP/1.1 \(code) \(code < 400 ? "OK" : "Error")", "Content-Type: \(type)", "Content-Length: \(size)", "Connection: close",
                     "X-Content-Type-Options: nosniff", "Referrer-Policy: no-referrer"] + extra
        try s.write(Data((lines.joined(separator: "\r\n") + "\r\n\r\n").utf8), body)
    }

    // MARK: the live stream, same messages as the hub

    private func watch(_ r: Request, _ s: Socket, _ input: Input) throws {
        guard let key = r.headers["sec-websocket-key"], r.headers["upgrade"]?.lowercased() == "websocket" else { throw Failure(400, "websocket expected") }
        // Other web sites must not be able to look through a visitor's browser.
        if let o = r.headers["origin"]?.lowercased(), o.components(separatedBy: "://").last != r.headers["host"]?.lowercased() {
            throw Failure(403, "not allowed from another web site")
        }
        if !Self.known(String(r.path.dropFirst("/ws/stream/".count))) { throw Failure(404, "no such camera") }
        let room = lock.withLock { () -> Bool in viewers += 1; return viewers <= Self.maxViewers }
        defer { lock.withLock { viewers -= 1 } }
        if !room { throw Failure(503, "too many people are watching") }
        let accept = Data(Insecure.SHA1.hash(data: Data((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").utf8))).base64EncodedString()
        try s.write(Data("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: \(accept)\r\n\r\n".utf8))
        let ws = Ws(s)
        startThread("web-read") { try? ws.readUntilClosed(input); s.close() }
        try stream(ws, s)
    }

    private func stream(_ ws: Ws, _ s: Socket) throws {
        let viewer = CameraClient.Viewer(client)
        try ws.text(["type": "camera", "camera": camera()])
        var video: MediaUnit?, audio: MediaUnit?
        var ready = false, sound = false
        var frames = 0, bytes = 0, since = now()
        while !isStopped {
            let t = now()
            if t - since >= 2 {
                try ws.text(["type": "stats", "fps": Int((Double(frames) / (t - since)).rounded()), "kbps": Int(Double(bytes) * 8 / 1000 / (t - since)),
                             "online": true, "path": "wifi", "viewers": lock.withLock { viewers }])
                try ws.write(9)
                (frames, bytes, since) = (0, 0, t)
            }
            switch viewer.next(0.5) {
            case nil: continue
            case .event(let e): try ws.text(e)
            case .media(let u) where u.kind == Wire.config:
                if u.track == Wire.video { video = u; ready = false } else {
                    if audio?.data != u.data { ready = false }
                    audio = u
                }
            case .media(let u):
                if !ready {
                    guard u.track == Wire.video, u.key, let video else { continue }
                    let start = try start(video, audio)
                    sound = start["audio"] != nil
                    try ws.text(start)
                    ready = true
                }
                if u.track == Wire.audio && !sound { continue }
                var h = Data([UInt8(u.track), u.key ? 1 : 0])
                h.append(big: u.pts)
                // Every keyframe carries its parameter sets, as WebCodecs wants.
                if u.track == Wire.video && u.key, let video { h.append(video.data) }
                try ws.write(2, h, u.data)
                if u.track == Wire.video { frames += 1 }
                bytes += u.data.count
            }
        }
    }

    private func start(_ video: MediaUnit, _ audio: MediaUnit?) throws -> JSON {
        let v = video.streams?["video"] as? JSON ?? [:]
        let track = Mp4.Track(codec: v.text("codec"), config: video.data, width: v.int("width"), height: v.int("height"))
        var out: JSON = ["type": "init", "video": ["codec": try Mp4.codecString(track), "width": track.width, "height": track.height, "fps": v.int("fps"),
                                                    "mp4": try Mp4.header([track]).base64EncodedString()] as JSON]
        if let audio, let a = audio.streams?["audio"] as? JSON {
            let sound = Mp4.Track(codec: "aac", config: audio.data, sampleRate: a.int("sample_rate"), channels: a.int("channels"))
            out["audio"] = ["codec": try Mp4.codecString(sound), "sample_rate": sound.sampleRate, "channels": sound.channels,
                            "config": audio.data.base64EncodedString(), "mp4": try Mp4.header([sound]).base64EncodedString()] as JSON
        }
        return out
    }

    /// The server's half of RFC 6455.
    private final class Ws {
        private let socket: Socket
        private let lock = NSLock()
        init(_ s: Socket) { socket = s }

        func text(_ j: JSON) throws { try write(1, j.data) }

        func write(_ op: UInt8, _ parts: Data...) throws {
            let n = parts.reduce(0) { $0 + $1.count }
            var h = Data([0x80 | op])
            if n < 126 { h.append(UInt8(n)) } else if n < 1 << 16 { h.append(126); h.append(big: UInt16(n)) } else { h.append(127); h.append(big: UInt64(n)) }
            if let first = parts.first { h.append(first) }
            try lock.withLock { try socket.write(h, parts.count > 1 ? parts[1] : Data()) }
        }

        func readUntilClosed(_ input: Input) throws {
            while true {
                let h = try input.read(2)
                var n = Int(h[1] & 0x7f)
                if n == 127 { throw LinkError("too large") }
                if n == 126 { n = Int(try input.read(2).big(0, as: UInt16.self)) }
                let mask = h[1] & 0x80 != 0 ? try input.read(4) : Data(count: 4)
                let data = Data(try input.read(n).enumerated().map { $1 ^ mask[$0 % 4] })
                switch h[0] & 0xf {
                case 8: return try write(8, data)
                case 9: try write(10, data)
                default: break
                }
            }
        }
    }
}

/// Checks the PIN, slows down guessing, and remembers browsers with a signed cookie. Same rules as the hub.
final class PinLock {
    static let days = 30
    private let pin: String
    private let secret: SymmetricKey
    private let time: () -> Double
    private let lock = NSLock()
    private var wrong: [String: [Double]] = [:]

    init(pin: String, secret: Data, time: @escaping () -> Double = { Date().timeIntervalSince1970 }) {
        self.pin = pin
        self.secret = SymmetricKey(data: secret)
        self.time = time
    }

    /// Nil when right, otherwise the HTTP status and the reason.
    func check(_ from: String, _ given: String) -> (Int, String)? {
        lock.withLock {
            let recent = (wrong[from] ?? []).filter { time() - $0 < 5 * 60 }
            if recent.count >= 5 { return (429, "too many wrong PINs; wait a few minutes") }
            if Self.same(given, pin) { wrong[from] = nil; return nil }
            if wrong.count > 1000 { wrong = [:] }
            wrong[from] = recent + [time()]
            return (401, "wrong PIN")
        }
    }

    func issue() -> String { sign(Int(time()) + Self.days * 86400) }

    func valid(_ cookie: String) -> Bool {
        guard let until = Int(cookie.prefix { $0 != "." }) else { return false }
        return Int(time()) <= until && Self.same(cookie, sign(until))
    }

    private func sign(_ until: Int) -> String {
        "\(until)." + HMAC<SHA256>.authenticationCode(for: Data("v1|\(until)|\(pin)".utf8), using: secret).map { String(format: "%02x", $0) }.joined()
    }

    /// Takes the same time wherever the difference is.
    private static func same(_ a: String, _ b: String) -> Bool {
        SHA256.hash(data: Data(a.utf8)) == SHA256.hash(data: Data(b.utf8)) // digests compare in constant time
    }
}

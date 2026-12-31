import Foundation

/// What the person sees about one way of reaching the hub.
enum PathState { case off, searching, standby, active, needsPin, otherHub }

/// A finished file to copy to the hub.
struct Outgoing: Equatable {
    let name, kind: String
    let size: Int
    let sha256: String
    let url: URL
}

struct HubInfo {
    let id, name, cameraID: String
}

/// Called on network threads, sometimes with the client's lock held: do not wait for other threads.
protocol CameraClientDelegate: AnyObject {
    /// Runs a hub command and returns nil, or a plain-language error. May take its time.
    func onControl(_ cmd: JSON) -> String?
    func onPath(_ route: Route, _ state: PathState, _ detail: String)
    /// `token` is set when this hub has just paired us.
    func onHub(_ hub: HubInfo, over route: Route, token: String?)
    /// The hub needs a keyframe that is not in the buffer.
    func onNeedKeyframe()
    /// A file has reached the hub, or could not be sent (`error`).
    func onFile(_ file: Outgoing, error: String?)
}

/// The camera side of the protocol; port of server/internal/camclient and of
/// the Android app's CameraClient. It stays connected over every route at once.
/// The hub picks the primary path; that path's sender thread reads straight
/// from the resume buffer, so publishing never waits for the network and there
/// is no second queue.
final class CameraClient {
    struct Identity {
        let deviceID, name, platform, appVersion: String
    }

    /// One way to reach the hub, reconnected forever.
    private final class Way {
        let route: Route
        /// Opens a connection; nil while there is nowhere to connect to.
        var open: (() throws -> Socket)?
        var address = ""
        var token: String?
        var pin: String?
        var changes = 0
        var path: Path?
        var last: (PathState, String)?
        init(_ r: Route) { route = r }
    }

    private final class Path {
        let way: Way
        let socket: Socket
        var outbox: [Message] = []
        var closed = false
        /// The hub's last word on this path, and the resume_from that came with it.
        var primary = false
        var resume = 0
        /// Next media to send, or nil to work out where to start.
        var next: Int?
        var upload: Upload?
        init(_ w: Way, _ s: Socket) { way = w; socket = s }
    }

    private final class Upload {
        let file: Outgoing
        var handle: FileHandle?
        var id = 0
        var tries = 0
        /// Next byte to send; nil until the hub has accepted the offer.
        var offset: Int?
        var doneSent = false
        init(_ f: Outgoing) { file = f }
        var hasChunk: Bool { offset.map { $0 < file.size } ?? false }
        var isSent: Bool { offset == file.size && !doneSent }
    }

    private struct Refused: Error { let reason: String }

    private static let needsPin = "pairing required"
    private static let otherHub = "connected to another hub"
    private static let retry = 0.5
    private static let pingEvery = 0.5
    private static let chunk = 64 << 10

    private let identity: Identity
    private weak var delegate: CameraClientDelegate?
    private let lock = Monitor()
    private let commands = DispatchQueue(label: "commands") // one after the other, in order
    private var buffer: ResumeBuffer
    private var configs: [MediaUnit?] = [nil, nil]
    private let session = UUID().uuidString
    private let ways = Route.allCases.map(Way.init)
    private var uploads: [Upload] = []
    private var seq = 0
    private var fileID = 0
    private var active: Path?
    private var hubID: String?
    private var caps: JSON?
    private var state: JSON?
    private var stateChanges = 0
    private var stopped = false

    init(_ identity: Identity, delegate: CameraClientDelegate, bufferBytes: Int = 8 << 20) {
        self.identity = identity
        self.delegate = delegate
        buffer = ResumeBuffer(limit: bufferBytes)
    }

    func start() {
        for w in ways { startThread("path-\(w.route)") { self.keepConnected(w) } }
    }

    /// Says goodbye and stops for good.
    func stop() {
        lock.locked {
            stopped = true
            for p in ways.compactMap(\.path) {
                p.outbox = [Message(Wire.bye, ["reason": "camera stopped"])]
                p.closed = true
            }
            lock.wakeAll()
        }
    }

    /// Where to find the hub over Wi-Fi. A new token alone does not drop a working path.
    func setAddress(_ host: String, _ port: Int, token: String?) {
        lock.locked {
            let w = way(.wifi)
            let address = "\(host):\(port)"
            let moved = w.address != address
            if !moved && w.token == token { return }
            w.token = token
            if !moved && w.path != nil { return }
            change(w) {
                w.address = address
                w.open = { try Socket.dial(host, port) }
            }
        }
    }

    /// Takes connections from the cable from `open`, which may block until there is one.
    func setCable(token: String?, open: @escaping () throws -> Socket) {
        lock.locked { let w = way(.usb); change(w) { w.token = token; w.open = open } }
    }

    func setPin(_ pin: String) { lock.locked { let w = way(.wifi); change(w) { w.pin = pin } } }

    private func way(_ r: Route) -> Way { ways.first { $0.route == r }! }

    private func change(_ w: Way, _ edit: () -> Void) {
        edit()
        w.changes += 1
        if let p = w.path { close(p) }
        lock.wakeAll()
    }

    // MARK: what the camera produces

    func publishConfig(_ track: Int, _ data: Data, streams: JSON) {
        publish(track, Wire.config, false, 0, data, streams.merging(["type": "streams"]) { $1 })
    }

    func publishFrame(_ track: Int, key: Bool, pts: Int64, _ data: Data) { publish(track, Wire.frame, key, pts, data, nil) }

    private func publish(_ track: Int, _ kind: Int, _ key: Bool, _ pts: Int64, _ data: Data, _ streams: JSON?) {
        let fits = lock.locked { () -> Bool in
            let u = MediaUnit(track: track, kind: kind, key: key, seq: seq, pts: pts, data: data, streams: streams)
            seq += 1
            if kind == Wire.config { configs[track] = u }
            defer { lock.wakeAll() }
            return buffer.add(u)
        }
        if !fits { delegate?.onNeedKeyframe() }
    }

    func setCaps(_ json: JSON) { lock.locked { caps = ["type": "caps", "caps": json]; tellAll(caps!) } }

    func setState(_ json: JSON) { lock.locked { state = ["type": "state", "state": json]; stateChanges += 1; tellAll(state!) } }

    private func tellAll(_ event: JSON) {
        for p in ways.compactMap(\.path) { p.outbox.append(Message(Wire.event, event)) }
        lock.wakeAll()
    }

    /// Copies a finished file to the hub, after everything queued before it.
    func sendFile(_ file: Outgoing) { lock.locked { uploads.append(Upload(file)); lock.wakeAll() } }

    // MARK: standalone mode

    /// The latest caps and state events.
    func described() -> (caps: JSON?, state: JSON?) { lock.locked { (caps, state) } }

    enum Seen { case event(JSON), media(MediaUnit) }

    /// Reads the stream for one browser straight from the resume buffer, so a slow one costs no memory.
    final class Viewer {
        private static let behind = 160 // frames of video and sound, about two seconds
        private let client: CameraClient
        private var first: [MediaUnit] = []
        private var next = -1
        private var events: Int

        init(_ c: CameraClient) { client = c; events = c.lock.locked { c.stateChanges } }

        /// The next event or media, or nil if there is none for `seconds`.
        func next(_ seconds: Double) -> Seen? {
            let end = now() + seconds
            return client.lock.locked {
                while true {
                    if let s = take() { return s }
                    if now() >= end || client.stopped { return nil }
                    client.lock.wait(until: end)
                }
            }
        }

        private func take() -> Seen? {
            let c = client
            // What the phone can do does not change while the app runs.
            if events != c.stateChanges, let s = c.state { events = c.stateChanges; return .event(s) }
            if !first.isEmpty { return .media(first.removeFirst()) }
            guard let key = c.buffer.newestKey else { return nil }
            if next < c.buffer.first || c.buffer.end - next > Self.behind && key > next {
                // New, or too slow for this stream: go on from the newest picture.
                guard let v = c.configs[Wire.video], v.seq < key else { return nil }
                first = c.configs.compactMap { $0 }.filter { $0.seq < key }.sorted { $0.seq < $1.seq }
                next = key
                return .media(first.removeFirst())
            }
            guard let u = c.buffer[next] else { return nil }
            next += 1
            return .media(u)
        }
    }

    // MARK: connections

    private func report(_ w: Way, _ state: PathState, _ detail: String = "") {
        if let l = w.last, l == (state, detail) { return }
        w.last = (state, detail)
        delegate?.onPath(w.route, state, detail)
    }

    private func keepConnected(_ w: Way) {
        while true {
            var seen = 0
            let open: (() throws -> Socket)? = lock.locked {
                while w.open == nil && !stopped {
                    report(w, .off)
                    lock.wait()
                }
                if w.route == .usb && w.last == nil { report(w, .searching) }
                seen = w.changes
                return stopped ? nil : w.open
            }
            guard let open else { return }
            var refused: String?
            do {
                let s = try open()
                defer { s.close() }
                try connect(w, s)
            } catch let e as Refused {
                refused = e.reason
            } catch {}
            let done: Bool = lock.locked {
                if stopped { return true }
                if let r = refused, r.hasPrefix(Self.needsPin) {
                    // Retrying cannot help until the person does something.
                    w.token = nil
                    w.pin = nil
                    report(w, .needsPin, r.dropFirst(Self.needsPin.count).trimmingCharacters(in: CharacterSet(charactersIn: ": ")))
                    while w.changes == seen && !stopped { lock.wait() }
                } else {
                    report(w, refused == Self.otherHub ? .otherHub : .searching, refused ?? "")
                    let end = now() + Self.retry
                    while w.changes == seen && !stopped && now() < end { lock.wait(until: end) }
                }
                return stopped
            }
            if done { return }
        }
    }

    private func connect(_ w: Way, _ s: Socket) throws {
        let p = Path(w, s)
        var hello: JSON = [
            "proto": 1, "device_id": identity.deviceID, "name": identity.name, "platform": identity.platform,
            "app_version": identity.appVersion, "session": session, "path": w.route.rawValue, "path_id": UUID().uuidString,
        ]
        lock.locked {
            hello["last_seq"] = seq
            if let t = w.token { hello["token"] = t } else if let pin = w.pin { hello["pin"] = pin }
        }
        try send(p, Message(Wire.hello, hello))
        let reply = try s.readMessage()
        let json = try JSON(reply.payload)
        if reply.type == Wire.bye { throw Refused(reason: json.text("reason")) }
        if reply.type != Wire.welcome { throw LinkError("expected WELCOME") }

        let token = json.text("token").isEmpty ? nil : json.text("token")
        let hub = HubInfo(id: json.text("hub_id"), name: json.text("hub"), cameraID: json.text("camera_id"))
        try join(p, hub.id)
        defer {
            lock.locked {
                close(p)
                w.path = nil
                release(p)
                if ways.allSatisfy({ $0.path == nil }) { hubID = nil }
            }
        }
        delegate?.onHub(hub, over: w.route, token: token)
        lock.locked {
            if let token { w.token = token }
            w.pin = nil
            for e in [caps, state] { if let e { p.outbox.append(Message(Wire.event, e)) } }
            report(w, .standby)
            if json.text("role") == "primary" { promote(p, json.int("resume_from")) }
        }
        startThread("send-\(w.route)") { self.sendAll(p) }
        while true { try receive(p, s.readMessage()) }
    }

    /// One hub at a time: the better path wins if two routes lead to different hubs.
    private func join(_ p: Path, _ hub: String) throws {
        try lock.locked {
            if let h = hubID, h != hub {
                let others = ways.compactMap(\.path)
                if others.contains(where: { $0.way.route == .usb || p.way.route == .wifi }) { throw Refused(reason: Self.otherHub) }
                for o in others { o.primary = false; close(o) }
            }
            hubID = hub
            p.way.path = p
        }
    }

    private func close(_ p: Path) {
        lock.locked { p.closed = true; lock.wakeAll() }
        p.socket.close()
    }

    private func receive(_ p: Path, _ m: Message) throws {
        switch m.type {
        case Wire.ping: lock.locked { p.outbox.append(Message(Wire.pong, m.payload)); lock.wakeAll() }
        case Wire.pong: break
        case Wire.control: try control(p, JSON(m.payload))
        case Wire.fileAccept: try accepted(p, JSON(m.payload))
        case Wire.fileAck: try acknowledged(p, JSON(m.payload))
        case Wire.bye:
            let reason = try JSON(m.payload).text("reason")
            if reason.hasPrefix(Self.needsPin) { throw Refused(reason: reason) }
            throw LinkError(reason)
        default: throw LinkError("unexpected message \(m.type)")
        }
    }

    private func control(_ p: Path, _ cmd: JSON) {
        if cmd.text("cmd") == "set_role" {
            lock.locked { if cmd.text("role") == "primary" { promote(p, cmd.int("resume_from")) } else { release(p) } }
            return
        }
        // Not on this thread: a slow command (a photo) must not make the path look dead.
        commands.async {
            let error = self.delegate?.onControl(cmd)
            var reply: JSON = ["type": "reply", "id": cmd.int("id"), "ok": error == nil]
            if let error { reply["error"] = error }
            self.lock.locked { p.outbox.append(Message(Wire.event, reply)); self.lock.wakeAll() }
        }
    }

    // MARK: roles (called with the lock held)

    private func promote(_ p: Path, _ resume: Int) {
        if let a = active, a !== p { report(a.way, .standby) }
        p.primary = true
        p.resume = resume
        p.next = nil
        p.upload = nil
        active = p
        report(p.way, .active)
        lock.wakeAll()
    }

    /// Stops using `p`. Paths are read independently, so "Wi-Fi is primary" can
    /// arrive after the hub already chose USB. The hub will not promote USB
    /// again, so go back to it here; the hub drops duplicate frames.
    private func release(_ p: Path) {
        p.primary = false
        if active !== p { return }
        active = nil
        if !p.closed { report(p.way, .standby) }
        if let q = ways.compactMap(\.path).first(where: { $0.primary && !$0.closed }) { promote(q, q.resume) }
    }

    // MARK: sending: one thread per path

    private enum Work { case message(Message), media(MediaUnit), chunk(Upload), finished, nothing }

    private func sendAll(_ p: Path) {
        var nextPing = now()
        defer { close(p) }
        do {
            while true {
                let work: Work = lock.locked {
                    if !p.outbox.isEmpty { return .message(p.outbox.removeFirst()) }
                    if p.closed { return .finished }
                    let t = now()
                    if t >= nextPing {
                        nextPing = t + Self.pingEvery
                        var b = Data(count: 8)
                        b.append(big: UInt64(t * 1e6))
                        return .message(Message(Wire.ping, b))
                    }
                    if active === p {
                        if let u = nextMedia(p) { return .media(u) }
                        if !p.outbox.isEmpty { return .message(p.outbox.removeFirst()) }
                        if let m = nextFileMessage(p) { return .message(m) }
                        if let u = p.upload, u.hasChunk { return .chunk(u) }
                    }
                    lock.wait(until: nextPing)
                    return .nothing
                }
                switch work {
                case .message(let m): try send(p, m)
                case .media(let u): try p.socket.write(Wire.start(u), u.data)
                case .chunk(let u): try sendChunk(p, u)
                case .finished: return
                case .nothing: break
                }
            }
        } catch {} // the reader notices the closed socket and reconnects
    }

    private func send(_ p: Path, _ m: Message) throws { try p.socket.write(Wire.start(m.type, m.payload.count), m.payload) }

    private func nextMedia(_ p: Path) -> MediaUnit? {
        if buffer.isEmpty { return nil }
        guard let next = p.next, next >= buffer.first else {
            let wanted = p.next ?? p.resume
            // 0 means the hub has nothing yet: start with the newest picture.
            let held = wanted != 0 && wanted >= buffer.first && wanted <= buffer.end
            guard let start = held ? wanted : buffer.newestKey else { return nil }
            if wanted != 0 && start != wanted { p.outbox.append(Message(Wire.event, ["type": "discontinuity"])) }
            let known = configs.compactMap { $0 }.filter { $0.seq < start }.sorted { $0.seq < $1.seq }
            if let s = known.last?.streams { p.outbox.append(Message(Wire.event, s)) }
            p.outbox += known.map(media)
            p.next = start
            return nil // the outbox goes first
        }
        guard let u = buffer[next] else { return nil }
        p.next = next + 1
        if u.kind == Wire.config { // rare: goes through the outbox so its description comes first
            p.outbox += [Message(Wire.event, u.streams!), media(u)]
            return nil
        }
        return u
    }

    private func media(_ u: MediaUnit) -> Message { Message(Wire.media, Wire.start(u).dropFirst(Wire.header) + u.data) }

    // MARK: files: sent on the primary path whenever no media is waiting

    private func nextFileMessage(_ p: Path) -> Message? {
        guard let up = p.upload else {
            guard let f = uploads.first else { return nil }
            fileID += 1
            f.id = fileID
            f.offset = nil
            f.doneSent = false
            p.upload = f
            return Message(Wire.fileOffer, ["file_id": f.id, "name": f.file.name, "kind": f.file.kind, "size": f.file.size, "sha256": f.file.sha256])
        }
        if !up.isSent { return nil }
        up.doneSent = true
        return Message(Wire.fileDone, ["file_id": up.id])
    }

    private func sendChunk(_ p: Path, _ up: Upload) throws {
        guard let at = up.offset else { return }
        let data: Data
        do {
            if up.handle == nil { up.handle = try FileHandle(forReadingFrom: up.file.url) }
            try up.handle!.seek(toOffset: UInt64(at))
            data = try up.handle!.read(upToCount: min(Self.chunk, up.file.size - at)) ?? Data()
            if data.isEmpty { throw LinkError("the file got shorter") }
        } catch {
            finish(p, up, "cannot read \(up.file.name): \(error.localizedDescription)")
            return
        }
        var h = Wire.start(Wire.fileChunk, Wire.chunkHeader + data.count)
        h.append(big: UInt32(up.id))
        h.append(big: UInt64(at))
        try p.socket.write(h, data)
        lock.locked { if p.upload === up { up.offset = at + data.count } }
    }

    private func current(_ p: Path, _ m: JSON) -> Upload? { lock.locked { p.upload?.id == m.int("file_id") ? p.upload : nil } }

    private func accepted(_ p: Path, _ m: JSON) {
        guard let up = current(p, m) else { return }
        if m.flag("skip") { return finish(p, up, nil) }
        lock.locked { up.offset = min(max(m.int("offset"), 0), up.file.size); lock.wakeAll() }
    }

    private func acknowledged(_ p: Path, _ m: JSON) {
        guard let up = current(p, m) else { return }
        if m.flag("ok") { return finish(p, up, nil) }
        up.tries += 1
        if up.tries >= 3 { return finish(p, up, m.text("error")) }
        lock.locked { p.upload = nil; lock.wakeAll() } // offer it again
    }

    private func finish(_ p: Path, _ up: Upload, _ error: String?) {
        lock.locked {
            if p.upload === up { p.upload = nil }
            uploads.removeAll { $0 === up }
            lock.wakeAll()
        }
        delegate?.onFile(up.file, error: error)
    }
}

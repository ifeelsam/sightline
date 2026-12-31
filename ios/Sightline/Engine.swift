import AVFoundation
import CoreMotion
import UIKit

/// Ties the camera, the encoders and the hub connection together. Lives while
/// the app is on screen: iOS takes the camera away from apps that are not.
/// Capture is only touched on `queue`; settings are checked on the caller's
/// thread so the hub gets an answer straight away.
final class Engine: ObservableObject, CameraClientDelegate, WebSite {
    struct Path: Equatable { var state: PathState; var detail: String }

    // For the screen. Main thread only.
    @Published private(set) var paths: [Route: Path] = [:]
    @Published private(set) var found: [String: SavedHub] = [:]
    @Published private(set) var hubName: String?
    @Published private(set) var chosen: SavedHub?
    /// Why there is no picture right now, or nil.
    @Published private(set) var problem: String?
    @Published private(set) var settings: StreamSettings
    @Published private(set) var recordingSince: Date?
    @Published private(set) var held = 0
    @Published private(set) var uploads = 0

    @Published private var web: WebServer?
    /// Why browsers cannot connect in standalone mode, or nil.
    @Published private var webTrouble: String?

    /// Gets every picture, on the capture queue. Nil while nobody looks.
    var preview: ((CVPixelBuffer) -> Void)? {
        get { previewLock.withLock { _preview } }
        set { previewLock.withLock { _preview = newValue } }
    }
    private let previewLock = NSLock()
    private var _preview: ((CVPixelBuffer) -> Void)?

    let caps: Caps
    let store = Store()
    private let queue = DispatchQueue(label: "engine", qos: .userInteractive)
    private let settingsLock = NSLock()
    /// The settings as last asked for; `settings` follows on the main thread.
    private var current: StreamSettings
    private var client: CameraClient!
    private var outbox: Outbox!
    private var cable: Listener?
    private let cableLock = NSLock()
    private var discovery: Discovery?
    private let motion = CMMotionManager()
    private var observers: [NSObjectProtocol] = []

    // On `queue`.
    private var source: PictureSource?
    private var video: VideoEncoder?
    private var audio: AudioEncoder?
    private var recorder: Recorder? { didSet { audioRecorder.withLock { $0 = recorder } } }
    private let audioRecorder = Locked<Recorder?>(nil)
    private var since: Date?
    private var uploadRecording = false
    /// Set while recording in a bigger size than the stream.
    private var recordSize: String?
    private var applied: StreamSettings
    private var opened = ""
    private var angle = 0
    private var hot = false
    private var battery = (level: 0, charging: false)
    private var stopped = false
    private let videoInfo = Locked<JSON?>(nil)

    /// Nil when this phone has no camera the app can use.
    init?() {
        #if targetEnvironment(simulator)
        caps = TestPicture.caps
        #else
        caps = Camera.caps()
        #endif
        if caps.cameras.isEmpty { return nil }
        current = StreamSettings.restore(store.settings, caps)
        settings = current
        applied = current
        chosen = store.testHub ?? store.hub
        angle = store.testHeld
        held = angle
        client = CameraClient(.init(deviceID: store.deviceID, name: store.name, platform: "ios", appVersion: version), delegate: self)
        outbox = Outbox(store, client) { [weak self] in self?.queue.async { self?.sendState() } }
    }

    func start() {
        UIDevice.current.isBatteryMonitoringEnabled = true
        readPower()
        client.setCaps(caps.json)
        client.start()
        client.setCable(token: chosen.flatMap { store.token($0.id) }, open: hubOnCable)
        if let chosen { useWifi(chosen) }
        if store.testHub == nil { discovery = Discovery { [weak self] in self?.foundHub($0) } }
        outbox.start()
        setStandalone(store.standalone)
        for n in [UIDevice.batteryLevelDidChangeNotification, UIDevice.batteryStateDidChangeNotification, ProcessInfo.thermalStateDidChangeNotification] {
            observers.append(NotificationCenter.default.addObserver(forName: n, object: nil, queue: .main) { [weak self] _ in self?.readPower() })
        }
        // The accelerometer also works while the screen's rotation is locked.
        let q = OperationQueue()
        q.underlyingQueue = queue
        motion.accelerometerUpdateInterval = 0.2
        motion.startAccelerometerUpdates(to: q) { [weak self] d, _ in
            guard let self, let a = d?.acceleration, a.x * a.x + a.y * a.y > 0.2 else { return } // lying flat: keep the last one
            self.turnTo(Geometry.snap((Int(atan2(a.x, -a.y) * 180 / .pi) + 360) % 360, self.angle))
        }
        queue.async { [self] in
            startSource()
            startAudio()
            sendState()
        }
    }

    /// Stops for good; `done` runs once a recording is safely finished.
    func stop(_ done: @escaping () -> Void) {
        discovery?.stop()
        web?.stop()
        motion.stopAccelerometerUpdates()
        observers.forEach(NotificationCenter.default.removeObserver)
        cableLock.withLock { cable = nil }
        queue.async { [self] in
            stopped = true
            endRecording(then: done)
            source?.stop()
            source = nil
            video?.finish()
            video = nil
            audio?.stop()
            client.stop()
        }
    }

    private func onMain(_ f: @escaping () -> Void) { DispatchQueue.main.async(execute: f) }

    // MARK: standalone mode

    /// Turns the phone's own web page on or off. Main thread.
    func setStandalone(_ on: Bool) {
        store.standalone = on
        if on == (web != nil) { return }
        web?.stop()
        web = on ? WebServer(port: store.webPort, pin: store.webPin, secret: store.webSecret, client: client, site: self) : nil
        web?.start()
        webTrouble = nil
    }

    /// What to tell people in standalone mode, or nil when it is off.
    var webNote: String? {
        if web == nil { return nil }
        if let webTrouble { return webTrouble }
        let at = localAddresses()
        if at.isEmpty { return "Connect to Wi-Fi, or turn on the hotspot, to watch in a browser" }
        return "Watch at " + at.map { "http://\($0):\(store.webPort)" }.joined(separator: " or ") + "\nPIN for the controls: \(store.webPin)"
    }

    var name: String { store.name }
    var version: String { Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? "" }
    func page(_ name: String) -> Data? { try? Data(contentsOf: Bundle.main.bundleURL.appendingPathComponent("ui/\(name)")) }
    func files() -> [URL] { Outbox.files() }
    func onTrouble(_ why: String?) { onMain { self.webTrouble = why } }

    func command(_ cmd: JSON) -> String? {
        var cmd = cmd
        if ["snapshot", "record_start"].contains(cmd.text("cmd")) { cmd["upload"] = store.paired }
        return onControl(cmd)
    }

    // MARK: commands and settings

    func onControl(_ cmd: JSON) -> String? {
        let upload = cmd["upload"] as? Bool ?? true
        switch cmd.text("cmd") {
        case "set": return set(cmd)
        case "keyframe": onNeedKeyframe(); return nil
        case "record_start": return ask { self.startRecording(cmd["quality"] as? String ?? "high", upload, $0) }
        case "record_stop": return ask { done in
            if self.recorder == nil { return done("The phone is not recording") }
            self.endRecording()
            done(nil)
        }
        case "snapshot": return ask { done in
            guard let source = self.source else { return done("The camera is not running") }
            source.photo { jpeg, why in
                if let jpeg { self.outbox.photo(jpeg, upload: upload) }
                done(jpeg == nil ? why : nil)
            }
        }
        default: return "This version of the app cannot do that yet"
        }
    }

    /// Runs `block` on the engine's queue and waits for its answer: nil, or an error.
    private func ask(_ block: @escaping (@escaping (String?) -> Void) -> Void) -> String? {
        let done = DispatchSemaphore(value: 0)
        let answer = Locked<String?>(nil)
        queue.async {
            let reply = { (s: String?) in answer.withLock { $0 = s }; done.signal() }
            if self.stopped { reply("The camera is off") } else { block(reply) }
        }
        return done.wait(timeout: .now() + 6) == .success ? answer.withLock { $0 } : "The phone took too long"
    }

    /// Changes settings; returns a plain-language error or nil.
    @discardableResult
    func set(_ cmd: JSON) -> String? {
        settingsLock.withLock {
            let new: StreamSettings
            do { new = try current.with(cmd, caps) } catch { return (error as? BadSetting)?.message ?? "\(error)" }
            current = new
            current.focusPoint = nil
            store.settings = new.json.data
            onMain { [current] in self.settings = current }
            queue.async { self.change(new.focusPoint); self.sendState() }
            return nil
        }
    }

    /// What to capture now: the settings, or less when the phone is too hot.
    private func wanted() -> StreamSettings {
        let s = settingsLock.withLock { current }
        return hot && store.easeWhenHot ? s.eased(caps.camera(s.cameraID)!) : s
    }

    /// Makes the hardware follow the settings, touching only what differs.
    private func change(_ focusAt: CGPoint?) {
        if stopped { return }
        let old = applied
        applied = wanted()
        if key(applied) != opened {
            startSource()
        } else {
            let front = caps.camera(applied.cameraID)!.facing == "front"
            source?.apply(applied, focusAt: focusAt.map { Geometry.toSensor($0, turn: Geometry.turn(front: front, held: angle)) })
        }
        if applied.bitrate != old.bitrate { video?.setBitrate(applied.bitrate) } // other changes: see picture()
        if applied.audioBitrate != old.audioBitrate { startAudio() } else { audio?.setMic(applied.mic) }
    }

    /// The size the camera delivers. The stream is made smaller if a recording needs more.
    private func size(_ s: StreamSettings) -> String { recordSize.flatMap { caps.camera(s.cameraID)!.maxFPS($0) == nil ? nil : $0 } ?? s.size }
    /// What needs the camera to be opened again.
    private func key(_ s: StreamSettings) -> String { "\(s.cameraID) \(size(s)) \(s.fps)" }

    private func readPower() {
        let level = max(0, Int((UIDevice.current.batteryLevel * 100).rounded())), charging = [.charging, .full].contains(UIDevice.current.batteryState)
        let hot = ProcessInfo.processInfo.thermalState.rawValue >= ProcessInfo.ThermalState.serious.rawValue
        queue.async { [self] in
            battery = (level, charging)
            if hot != self.hot { self.hot = hot; change(nil) }
            sendState()
        }
    }

    private func sendState() {
        if stopped { return }
        var j = settingsLock.withLock { current }.json
        j["battery"] = battery.level
        j["charging"] = battery.charging
        j["hot"] = hot
        j["uploads"] = outbox.count
        if let r = recorder, let since {
            j["recording"] = ["state": "recording", "since": ISO8601DateFormatter().string(from: since), "file": r.url.lastPathComponent, "bytes": r.bytes] as JSON
        } else {
            j["recording"] = ["state": "stopped"]
        }
        client.setState(j)
        onMain { [since, n = outbox.count] in self.recordingSince = since; self.uploads = n }
    }

    // MARK: capture (engine queue)

    private func startSource() {
        source?.stop()
        source = nil
        if stopped { return }
        let s = applied
        opened = key(s)
        #if targetEnvironment(simulator)
        source = TestPicture(queue, s, size: size(s)) { [weak self] in self?.picture($0, $1) }
        source?.turn(angle)
        #else
        do {
            source = try Camera(queue, s, size: size(s), held: angle, onPicture: { [weak self] in self?.picture($0, $1) },
                                onTrouble: { [weak self] in self?.report($0) }, onLost: { [weak self] in self?.lost($0) })
            report(nil)
        } catch { lost("Cannot use the camera: \(error.localizedDescription)") }
        #endif
    }

    private func lost(_ why: String) {
        report(why)
        source?.stop()
        source = nil
        queue.asyncAfter(deadline: .now() + 1) { if self.source == nil { self.startSource() } }
    }

    private func turnTo(_ a: Int) {
        if a == angle || stopped { return }
        angle = a
        source?.turn(a)
        onMain { self.held = a }
    }

    /// One picture, upright. The encoder follows its shape, so turning the phone needs nothing else.
    private func picture(_ p: CVPixelBuffer, _ pts: Int64) {
        if stopped { return }
        let s = applied
        let d = dimensions(s.size), wide = CVPixelBufferGetWidth(p) >= CVPixelBufferGetHeight(p)
        let c = VideoEncoder.Config(codec: s.codec, width: wide ? d.w : d.h, height: wide ? d.h : d.w, fps: s.fps, keyframeInterval: s.keyframeInterval)
        if video?.config != c {
            if pts < encoderRetry { return }
            video?.finish()
            video = nil
            do { video = try encoder(c, s.bitrate) } catch {
                encoderRetry = pts + 1_000_000
                return report("This phone cannot encode \(s.size) at \(s.fps) fps: \(error.localizedDescription)")
            }
        }
        video?.encode(p, pts)
        recorder?.video(p, pts)
        preview?(p)
    }

    private var encoderRetry: Int64 = 0

    private func encoder(_ c: VideoEncoder.Config, _ bitrate: Int) throws -> VideoEncoder {
        let info: JSON = ["codec": c.codec, "width": c.width, "height": c.height, "fps": c.fps, "bitrate": bitrate]
        return try VideoEncoder(c, bitrate: bitrate, onConfig: { [weak self] data in
            guard let self else { return }
            self.videoInfo.withLock { $0 = info }
            self.client.publishConfig(Wire.video, data, streams: self.streams())
        }, onFrame: { [weak self] key, pts, data in
            self?.client.publishFrame(Wire.video, key: key, pts: pts, data)
        }, onError: { [weak self] why in
            // E.g. after the phone was locked: the next picture makes a new one.
            self?.queue.async { NSLog("video encoder: %@", why); self?.video = nil }
        })
    }

    private func streams() -> JSON {
        let audio: Any = audioBitrate.withLock { $0 }.map { ["codec": "aac", "sample_rate": AudioEncoder.rate, "channels": 1, "bitrate": $0] as JSON } ?? NSNull()
        return ["video": videoInfo.withLock { $0 } ?? NSNull(), "audio": audio]
    }

    private let audioBitrate = Locked<Int?>(nil)

    private func startAudio() {
        audio?.stop()
        audio = AudioEncoder(bitrate: applied.audioBitrate, onBlock: { [weak self] pcm, pts in
            self?.audioRecorder.withLock { $0 }?.audio(pcm, pts)
        }, onFrame: { [weak self] pts, data in
            self?.client.publishFrame(Wire.audio, key: false, pts: pts, data)
        })
        audioBitrate.withLock { $0 = audio == nil ? nil : applied.audioBitrate }
        if audio != nil { client.publishConfig(Wire.audio, AudioEncoder.config, streams: streams()) }
        audio?.setMic(applied.mic)
    }

    private func report(_ why: String?) { onMain { self.problem = why } }

    // MARK: recording (engine queue)

    private func startRecording(_ quality: String, _ upload: Bool, _ done: (String?) -> Void) {
        if recorder != nil { return done("The phone is already recording") }
        let url = Outbox.newRecording()
        if Recorder.free(url) < 2 * Recorder.spare { return done("The phone is nearly full") }
        let s = applied
        let size = quality == "max" ? caps.camera(s.cameraID)!.biggest(s.size, s.fps) : s.size
        let d = dimensions(size), wide = angle % 180 != 0
        let w = wide ? d.w : d.h, h = wide ? d.h : d.w
        do {
            recorder = try Recorder(url, width: w, height: h, fps: s.fps, bitrate: quality == "stream" ? s.bitrate : Recorder.bitrate(w, h, s.fps)) { [weak self] why in
                self?.queue.async {
                    self?.report("Recording stopped: \(why)")
                    self?.endRecording()
                }
            }
        } catch {
            NSLog("cannot record: %@", error.localizedDescription)
            return done("This phone cannot record \(size) while streaming")
        }
        since = Date()
        uploadRecording = upload
        recordSize = size == s.size ? nil : size
        if recordSize != nil { change(nil) } // opens the camera in the bigger size
        done(nil)
        recordingTick()
    }

    /// Keeps the size shown in the web page fresh.
    private func recordingTick() {
        if recorder == nil { return }
        sendState()
        queue.asyncAfter(deadline: .now() + 5) { self.recordingTick() }
    }

    private func endRecording(then done: @escaping () -> Void = {}) {
        guard let r = recorder else { return done() }
        recorder = nil
        since = nil
        r.stop { [outbox, uploadRecording] ok in
            if ok { outbox!.recorded(r.url, upload: uploadRecording) } else { try? FileManager.default.removeItem(at: r.url) }
            done()
        }
        if recordSize != nil {
            recordSize = nil
            change(nil)
        }
        sendState()
    }

    // MARK: hub

    /// Waits for the hub to connect through the cable. Runs on a client thread.
    private func hubOnCable() throws -> Socket {
        while true {
            // Made anew after trouble: iOS may close it while the app is not on screen.
            let l = try cableLock.withLock { () -> Listener in
                if let cable { return cable }
                let l = try Listener(port: store.cablePort)
                cable = l
                return l
            }
            do {
                if let s = try l.accept(0.5) { return s }
            } catch {
                cableLock.withLock { cable = nil }
                throw error
            }
            if queue.sync(execute: { stopped }) { throw LinkError("stopped") }
        }
    }

    /// The hub at the other end of the cable, last time there was one. Main thread.
    private var cableHub = ""

    /// An address typed by hand has no id until it answers: probably it is the hub on the cable.
    private func useWifi(_ h: SavedHub) { client.setAddress(h.host, h.port, token: store.token(h.id.isEmpty ? cableHub : h.id)) }

    /// Connects over Wi-Fi to this hub from now on. Main thread.
    func choose(_ h: SavedHub) {
        store.hub = h
        chosen = h
        useWifi(h)
    }

    func setPin(_ pin: String) { client.setPin(pin) }

    private func foundHub(_ h: SavedHub) {
        found[h.id] = h
        // Follow our hub to a new address; take the first one found if there is none yet.
        if chosen == nil || chosen?.id == h.id { choose(h) }
    }

    func onHub(_ hub: HubInfo, over route: Route, token: String?) {
        if let token { store.setToken(hub.id, token) }
        onMain { [self] in
            hubName = hub.name
            if route != .wifi { cableHub = hub.id }
            if route == .wifi { // the client already uses the new token on this path
                chosen?.id = hub.id
                chosen?.name = hub.name
                store.hub = chosen
            } else if let chosen, chosen.id == hub.id { // the cable decides which hub is ours; Wi-Fi then backs it up
                useWifi(chosen)
            } else if let h = found[hub.id] {
                choose(h)
            } else if let chosen, chosen.id.isEmpty {
                useWifi(chosen)
            }
        }
    }

    func onPath(_ route: Route, _ state: PathState, _ detail: String) {
        NSLog("%@: %@ %@", route.rawValue, "\(state)", detail)
        onMain { self.paths[route] = Path(state: state, detail: detail) }
    }

    func onNeedKeyframe() { queue.async { self.video?.requestKeyframe() } }

    func onFile(_ file: Outgoing, error: String?) { outbox.done(file, error) }
}

/// A value that several threads use.
final class Locked<T> {
    private var value: T
    private let lock = NSLock()
    init(_ v: T) { value = v }
    func withLock<R>(_ f: (inout T) -> R) -> R { lock.withLock { f(&value) } }
}

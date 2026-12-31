import CoreGraphics
import Foundation

/// One camera of the phone and what it can do (the "caps" event, docs/PROTOCOL.md).
struct CameraInfo {
    var id: String
    var facing: String
    var name: String
    /// Sizes and the highest frame rate each supports, biggest first.
    var sizes: [(name: String, fps: Int)]
    var fps: [Int]
    var zoom: ClosedRange<Double> = 1...1
    var torch = false
    var focusModes = ["fixed"]
    /// Distances are 0 (far away) to this (as near as the lens goes).
    var minFocusDistance = 0.0
    var ev: ClosedRange<Double> = 0...0
    var awbLock = false
    var stabilization = false

    func maxFPS(_ size: String) -> Int? { sizes.first { $0.name == size }?.fps }

    /// The biggest size that keeps the shape of `size` and can do `fps`.
    func biggest(_ size: String, _ fps: Int) -> String {
        func shape(_ s: String) -> Double { let d = dimensions(s); return Double(d.w) / Double(d.h) }
        return sizes.first { $0.fps >= fps && abs(shape($0.name) - shape(size)) < 0.01 }?.name ?? size
    }

    var json: JSON {
        ["id": id, "facing": facing, "name": name, "sizes": sizes.map(\.name), "fps": fps,
         "zoom": [zoom.lowerBound, zoom.upperBound], "torch": torch, "focus_modes": focusModes,
         "min_focus_distance": minFocusDistance, "focus_metric": false, "ev": [ev.lowerBound, ev.upperBound], "ev_step": 0.1,
         "awb_lock": awbLock, "stabilization": stabilization ? ["off", "on"] : ["off"]]
    }
}

/// Width and height of a size like "1920x1080".
func dimensions(_ size: String) -> (w: Int, h: Int) {
    let p = size.split(separator: "x").compactMap { Int($0) }
    return p.count == 2 ? (p[0], p[1]) : (1920, 1080)
}

struct Caps {
    var cameras: [CameraInfo]
    var codecs: [String]
    var maxBitrate = 60_000_000

    func camera(_ id: String) -> CameraInfo? { cameras.first { $0.id == id } }

    var json: JSON {
        ["cameras": cameras.map(\.json), "codecs": codecs, "max_bitrate": maxBitrate, "audio": true, "record": true, "snapshot": true]
    }
}

struct BadSetting: Error { let message: String; init(_ m: String) { message = m } }

/// Everything the hub or the person can change. `with` checks each change.
struct StreamSettings: Equatable {
    var cameraID: String
    var size = "1920x1080"
    var fps = 30
    var codec = "h264"
    var bitrate = 12_000_000
    var keyframeInterval = 1
    var zoom = 1.0
    var torch = false
    var focusMode = "continuous"
    var focusDistance = 0.0
    /// Where to focus in the picture, 0...1 from the top left. Not kept.
    var focusPoint: CGPoint?
    var ev = 0.0
    var aeLock = false
    var awbLock = false
    var stabilization = false
    var mic = true
    var audioBitrate = 128_000

    /// Applies a `set` command. Throws BadSetting with a message for the person.
    func with(_ cmd: JSON, _ caps: Caps) throws -> StreamSettings {
        var s = self
        s.focusPoint = nil
        if let id = cmd["camera_id"] as? String {
            if caps.camera(id) == nil { throw BadSetting("This phone has no camera \(id)") }
            if id != cameraID { s.cameraID = id; s = s.fit(caps) }
        }
        let cam = caps.camera(s.cameraID)!
        for (key, value) in cmd where !["cmd", "id", "camera_id"].contains(key) {
            func get<T>(_ v: Any? = nil, as: T.Type = T.self) throws -> T {
                guard let t = (v ?? value) as? T else { throw BadSetting("The app did not understand that setting") }
                return t
            }
            func int() throws -> Int { let n: NSNumber = try get(); return Int(exactly: n.doubleValue.rounded()) ?? 0 }
            switch key {
            case "size":
                s.size = try get()
                if cam.maxFPS(s.size) == nil { throw BadSetting("This camera cannot record \(s.size)") }
            case "fps":
                s.fps = try int()
                if !cam.fps.contains(s.fps) { throw BadSetting("This camera cannot do \(s.fps) fps") }
            case "codec":
                s.codec = try get()
                if !caps.codecs.contains(s.codec) { throw BadSetting("This phone cannot encode \(s.codec)") }
            case "bitrate": s.bitrate = clamp(try int(), 500_000...caps.maxBitrate)
            case "keyframe_interval": s.keyframeInterval = clamp(try int(), 1...10)
            case "zoom": s.zoom = clamp(try get(as: Double.self), cam.zoom)
            case "torch":
                s.torch = try get()
                if s.torch && !cam.torch { throw BadSetting("This camera has no light") }
            case "focus":
                let f: JSON = try get()
                if let m = f["mode"] { s.focusMode = try get(m) }
                if !cam.focusModes.contains(s.focusMode) { throw BadSetting("This camera cannot focus that way") }
                if let d = f["distance"] { s.focusDistance = clamp(try get(d, as: Double.self), 0...cam.minFocusDistance) }
                if let p = f["point"] {
                    let xy: [Double] = try get(p)
                    if xy.count != 2 { throw BadSetting("The app did not understand that setting") }
                    s.focusPoint = CGPoint(x: clamp(xy[0], 0...1), y: clamp(xy[1], 0...1))
                }
            case "exposure":
                let e: JSON = try get()
                if let v = e["ev"] { s.ev = clamp(try get(v, as: Double.self), cam.ev) }
                if let l = e["lock"] { s.aeLock = try get(l) }
            case "awb_lock": s.awbLock = try get(as: Bool.self) && cam.awbLock
            case "stabilization": s.stabilization = try get(as: String.self) != "off" && cam.stabilization
            case "mic": s.mic = try get()
            case "audio_bitrate": s.audioBitrate = clamp(try int(), 32_000...320_000)
            default: throw BadSetting("The app cannot change \(key)")
            }
        }
        let most = cam.maxFPS(s.size)!
        if s.fps > most { throw BadSetting("This camera does \(s.size) at up to \(most) fps") }
        return s
    }

    /// The closest settings this phone supports: after a camera change or an old save.
    func fit(_ caps: Caps) -> StreamSettings {
        let cam = caps.camera(cameraID) ?? caps.cameras[0]
        func area(_ s: String) -> Int { let d = dimensions(s); return d.w * d.h }
        var s = StreamSettings(cameraID: cam.id)
        s.size = cam.maxFPS(size) != nil ? size : cam.sizes.min { abs(area($0.name) - area(size)) < abs(area($1.name) - area(size)) }!.name
        let rates = cam.fps.filter { $0 <= cam.maxFPS(s.size)! }
        s.fps = (rates.isEmpty ? cam.fps : rates).min { abs($0 - fps) < abs($1 - fps) }!
        s.codec = caps.codecs.contains(codec) ? codec : caps.codecs[0]
        s.bitrate = min(bitrate, caps.maxBitrate)
        s.keyframeInterval = keyframeInterval
        s.zoom = clamp(1, cam.zoom)
        s.focusMode = cam.focusModes[0]
        s.stabilization = stabilization && cam.stabilization
        s.mic = mic
        s.audioBitrate = audioBitrate
        return s
    }

    /// What to actually capture when the phone is too hot: about half the work.
    func eased(_ cam: CameraInfo) -> StreamSettings {
        var s = self
        s.bitrate /= 2
        s.fps = min(fps, cam.fps.filter { $0 <= 30 }.max() ?? fps)
        return s
    }

    var json: JSON {
        ["camera_id": cameraID, "size": size, "fps": fps, "codec": codec, "bitrate": bitrate, "keyframe_interval": keyframeInterval,
         "zoom": zoom, "torch": torch, "focus": ["mode": focusMode, "distance": focusDistance] as JSON,
         "exposure": ["ev": ev, "lock": aeLock] as JSON, "awb_lock": awbLock, "stabilization": stabilization ? "on" : "off",
         "mic": mic, "audio_bitrate": audioBitrate]
    }

    /// Settings from the last run; the light and locks start off.
    static func restore(_ saved: Data?, _ caps: Caps) -> StreamSettings {
        let first = StreamSettings(cameraID: (caps.cameras.first { $0.facing == "back" } ?? caps.cameras[0]).id)
        guard let saved, let j = try? JSON(saved) else { return first.fit(caps) }
        var s = first
        s.cameraID = j["camera_id"] as? String ?? s.cameraID
        s.size = j["size"] as? String ?? s.size
        s.fps = j["fps"] as? Int ?? s.fps
        s.codec = j["codec"] as? String ?? s.codec
        s.bitrate = j["bitrate"] as? Int ?? s.bitrate
        s.keyframeInterval = j["keyframe_interval"] as? Int ?? s.keyframeInterval
        s.stabilization = j.text("stabilization") == "on"
        s.mic = j["mic"] as? Bool ?? true
        s.audioBitrate = j["audio_bitrate"] as? Int ?? s.audioBitrate
        return s.fit(caps)
    }
}

func clamp<T: Comparable>(_ v: T, _ r: ClosedRange<T>) -> T { min(max(v, r.lowerBound), r.upperBound) }

/// How the phone is held and what that means for the picture. Angles are
/// clockwise degrees; 0 is upright.
enum Geometry {
    /// Clockwise turn from the sensor's own picture to the upright one. iPhone sensors lie on their side.
    static func turn(front: Bool, held: Int) -> Int { (90 + (front ? 360 - held : held)) % 360 }

    /// Maps a point in the upright picture (0...1 from the top left) to the
    /// sensor's own picture, undoing a clockwise turn of `turn` degrees.
    static func toSensor(_ p: CGPoint, turn: Int) -> CGPoint {
        switch turn {
        case 90: return CGPoint(x: p.y, y: 1 - p.x)
        case 180: return CGPoint(x: 1 - p.x, y: 1 - p.y)
        case 270: return CGPoint(x: 1 - p.y, y: p.x)
        default: return p
        }
    }

    /// Rounds an angle to 0/90/180/270, staying at `current` near the diagonals.
    static func snap(_ angle: Int, _ current: Int) -> Int {
        let off = ((angle - current + 180) % 360 + 360) % 360 - 180
        return abs(off) <= 60 ? current : ((angle + 45) / 90 % 4) * 90
    }
}

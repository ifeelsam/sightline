import Foundation

/// Where a hub's web page is. A phone in standalone mode works as well.
struct HubAddress: Codable, Hashable {
    /// Empty when typed by hand.
    var id = ""
    var name = ""
    var host: String
    var port = 7702

    var url: URL { URL(string: "http://\(host):\(port)")! }

    init(id: String, name: String, host: String, port: Int) { (self.id, self.name, self.host, self.port) = (id, name, host, port) }

    /// "homelab", "192.168.1.10:7702" or the address of the web page; nil if it is none of these.
    init?(typed: String) {
        let t = typed.trimmingCharacters(in: .whitespaces)
        guard let c = URLComponents(string: t.contains("://") ? t : "http://" + t), c.scheme == "http",
              let host = c.host, !host.isEmpty, c.user == nil, (1...65535).contains(c.port ?? 7702) else { return nil }
        self.host = host
        port = c.port ?? 7702
        if URL(string: "http://\(host):\(port)") == nil { return nil }
    }
}

struct HubInfo: Decodable, Equatable {
    var name = ""
    var authed = false
    var pinRequired = true
    var standalone: Bool?
}

/// What a phone can do, see docs/PROTOCOL.md.
struct Caps: Decodable, Equatable {
    struct Lens: Decodable, Equatable, Identifiable {
        var id: String
        var name: String?
        var facing: String?
        var sizes: [String]?
        var fps: [Int]?
        var zoom: [Double]?
        var torch: Bool?
        var focusModes: [String]?
        var minFocusDistance: Double?
        var focusMetric: Bool?
        var ev: [Double]?
        var evStep: Double?
        var awbLock: Bool?
        var stabilization: [String]?
    }
    var cameras: [Lens]?
    var codecs: [String]?
    var maxBitrate: Int?
    var audio: Bool?
    var record: Bool?
    var snapshot: Bool?
}

struct CameraState: Decodable, Equatable {
    struct Focus: Decodable, Equatable { var mode: String?; var distance: Double? }
    struct Exposure: Decodable, Equatable { var ev: Double?; var lock: Bool? }
    struct Recording: Decodable, Equatable { var state: String?; var since: String?; var bytes: Int? }
    var cameraId: String?
    var size: String?
    var fps: Int?
    var codec: String?
    var bitrate: Int?
    var zoom: Double?
    var torch: Bool?
    var focus: Focus?
    var exposure: Exposure?
    var awbLock: Bool?
    var stabilization: String?
    var mic: Bool?
    var battery: Int?
    var charging: Bool?
    var hot: Bool?
    var uploads: Int?
    var recording: Recording?
}

struct HubRecording: Decodable, Equatable { var recording = false; var since: String? }

struct Camera: Decodable, Equatable, Identifiable {
    var id: String
    var name: String?
    var platform: String?
    var online: Bool
    var path: String?
    var caps: Caps?
    var state: CameraState?
    var hubRecording: HubRecording?

    var title: String { name.flatMap { $0.isEmpty ? nil : $0 } ?? id }
    var lens: Caps.Lens? { caps?.cameras?.first { $0.id == state?.cameraId } ?? caps?.cameras?.first }
    var phoneRecords: Bool { state?.recording?.state == "recording" }
    var recording: Bool { hubRecords || phoneRecords }
    var hubRecords: Bool { hubRecording?.recording == true }

    var pathName: String {
        if !online { return "offline" }
        return switch path {
        case "usb-aoa", "usb-adb", "usbmux": "USB"
        case "wifi": "Wi-Fi"
        case "scrcpy": "USB, no app"
        default: "online"
        }
    }
}

struct MediaFile: Decodable, Equatable, Identifiable {
    var camera: String
    var name: String
    var path: String
    var kind: String
    var source: String?
    var size: Int
    var time: String
    var id: String { path }
    var isPhoto: Bool { kind == "snapshot" }
}

struct HubError: LocalizedError {
    var errorDescription: String?
    var code = 0
}

/// Go writes up to nine digits of a second, which Foundation does not read.
func hubDate(_ s: String?) -> Date? {
    guard let s else { return nil }
    return ISO8601DateFormatter().date(from: s.replacingOccurrences(of: #"\.\d+"#, with: "", options: .regularExpression))
}

/// The hub's web API, the same one its web page uses. The session cookie is kept by the system.
struct HubAPI {
    let base: URL
    static let session: URLSession = {
        let c = URLSessionConfiguration.default
        c.timeoutIntervalForRequest = 8
        c.requestCachePolicy = .reloadIgnoringLocalCacheData
        return URLSession(configuration: c)
    }()

    static let decoder: JSONDecoder = {
        let d = JSONDecoder()
        d.keyDecodingStrategy = .convertFromSnakeCase
        return d
    }()

    /// An entry this app does not understand must not hide the others.
    private struct Lenient<T: Decodable>: Decodable {
        let value: T?
        init(from d: Decoder) { value = try? T(from: d) }
    }

    func info() async throws -> HubInfo { try Self.decoder.decode(HubInfo.self, from: await call("GET", ["api", "info"])) }
    func cameras() async throws -> [Camera] { try await list(["api", "cameras"]) }
    func files() async throws -> [MediaFile] { try await list(["api", "recordings"]) }

    private func list<T: Decodable>(_ path: [String]) async throws -> [T] {
        try Self.decoder.decode([Lenient<T>].self, from: await call("GET", path)).compactMap(\.value)
    }

    @discardableResult
    func call(_ method: String, _ path: [String], _ body: [String: Any]? = nil) async throws -> Data {
        var r = URLRequest(url: url(path))
        r.httpMethod = method
        if let body {
            r.httpBody = try JSONSerialization.data(withJSONObject: body)
            r.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        let (data, response) = try await Self.session.data(for: r)
        let code = (response as? HTTPURLResponse)?.statusCode ?? 0
        if code / 100 != 2 {
            let why = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String
            throw HubError(errorDescription: (why ?? "The hub answered with error \(code)").firstUpper, code: code)
        }
        return data
    }

    /// Every part is escaped, slashes too.
    func url(_ path: [String]) -> URL { path.reduce(base) { $0.appendingPathComponent($1) } }

    func file(_ f: MediaFile) -> URL { url(["files"] + f.path.split(separator: "/").map(String.init)) }
    func stream(_ camera: String) -> URL {
        var c = URLComponents(url: url(["ws", "stream", camera]), resolvingAgainstBaseURL: false)!
        c.scheme = "ws"
        return c.url!
    }
}

extension String { var firstUpper: String { prefix(1).uppercased() + dropFirst() } }

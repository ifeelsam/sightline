import Foundation

/// The Sightline Wire Protocol (docs/PROTOCOL.md).
enum Wire {
    static let hello: UInt8 = 0x01
    static let welcome: UInt8 = 0x02
    static let control: UInt8 = 0x03
    static let event: UInt8 = 0x04
    static let media: UInt8 = 0x10
    static let ping: UInt8 = 0x20
    static let pong: UInt8 = 0x21
    static let fileOffer: UInt8 = 0x30
    static let fileAccept: UInt8 = 0x31
    static let fileChunk: UInt8 = 0x32
    static let fileDone: UInt8 = 0x33
    static let fileAck: UInt8 = 0x34
    static let bye: UInt8 = 0x7f

    static let header = 8
    static let mediaHeader = 20
    static let chunkHeader = 12
    static let maxPayload = 32 << 20

    static let video = 0
    static let audio = 1
    static let config = 0
    static let frame = 1

    /// Where the hub listens, and on the phone where the app waits for the cable.
    static let port = 7701

    static func start(_ type: UInt8, _ size: Int) -> Data {
        var b = Data(capacity: header + chunkHeader + mediaHeader)
        b.append(contentsOf: [type, 0, 0, 0])
        b.append(big: UInt32(size))
        return b
    }

    static func start(_ u: MediaUnit) -> Data {
        var b = start(media, mediaHeader + u.data.count)
        b.append(contentsOf: [UInt8(u.track), UInt8(u.kind), u.key ? 1 : 0, 0])
        b.append(big: UInt64(u.seq))
        b.append(big: UInt64(bitPattern: u.pts))
        return b
    }
}

/// The ways to reach a hub, best first.
enum Route: String, CaseIterable {
    case usb = "usbmux"
    case wifi
}

struct Message {
    let type: UInt8
    let payload: Data

    init(_ type: UInt8, _ payload: Data) { self.type = type; self.payload = payload }
    init(_ type: UInt8, _ json: JSON) { self.init(type, json.data) }
}

/// One encoded frame or codec config. `streams` (configs only) is the "streams"
/// event that describes the stream from here on.
struct MediaUnit {
    let track: Int
    let kind: Int
    let key: Bool
    let seq: Int
    let pts: Int64
    let data: Data
    var streams: JSON?
}

typealias JSON = [String: Any]

extension JSON {
    init(_ data: Data) throws {
        guard let o = try JSONSerialization.jsonObject(with: data) as? JSON else { throw LinkError("expected a JSON object") }
        self = o
    }

    var data: Data { (try? JSONSerialization.data(withJSONObject: self)) ?? Data("{}".utf8) }

    func text(_ key: String) -> String { self[key] as? String ?? "" }
    func int(_ key: String) -> Int { (self[key] as? NSNumber)?.intValue ?? 0 }
    func flag(_ key: String) -> Bool { (self[key] as? NSNumber)?.boolValue ?? false }
}

extension Data {
    mutating func append<T: FixedWidthInteger>(big v: T) {
        Swift.withUnsafeBytes(of: v.bigEndian) { append(contentsOf: $0) }
    }

    /// Reads a big-endian number `at` bytes from the start.
    func big<T: FixedWidthInteger>(_ at: Int, as: T.Type = T.self) -> T {
        self[startIndex + at ..< startIndex + at + MemoryLayout<T>.size].reduce(0) { $0 << 8 | T($1) }
    }
}

struct LinkError: LocalizedError {
    let errorDescription: String?
    init(_ why: String) { errorDescription = why }
    static func system(_ what: String) -> LinkError { LinkError("\(what): \(String(cString: strerror(errno)))") }
}

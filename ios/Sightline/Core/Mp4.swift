import Foundation

/// The MP4 header of a track, which browsers on plain http:// pages need. Same
/// bytes as server/internal/mp4 and h26x; Mp4Tests checks that.
enum Mp4 {
    /// `config` is Annex-B parameter sets for video, the AudioSpecificConfig for AAC.
    struct Track {
        let codec: String
        let config: Data
        var width = 0, height = 0, sampleRate = 0, channels = 0
        var isVideo: Bool { codec != "aac" }
    }

    /// The units of an Annex-B buffer. Zeros before a start code belong to it, not to the unit.
    static func units(_ d: Data) -> [Data] {
        let b = [UInt8](d)
        var out: [Data] = [], start: Int?, i = 0
        func add(_ to: Int) {
            guard let s = start else { return }
            var e = to
            while e > s && b[e - 1] == 0 { e -= 1 }
            if e > s { out.append(Data(b[s..<e])) }
        }
        while i + 2 < b.count {
            if b[i] == 0 && b[i + 1] == 0 && b[i + 2] == 1 { add(i); i += 3; start = i } else { i += 1 }
        }
        add(b.count)
        return out
    }

    private static func set(_ t: Track, _ h264: UInt8, _ h265: UInt8) throws -> [UInt8] {
        let found = units(t.config).last { t.codec == "h265" ? $0[0] >> 1 & 0x3f == h265 : $0[0] & 0x1f == h264 }
        guard let found, found.count >= 4 else { throw LinkError("the encoder sent no parameter sets") }
        return [UInt8](found)
    }

    /// Profile, tier and level bytes of an H.265 SPS, without emulation prevention.
    private static func profile(_ sps: [UInt8]) throws -> [UInt8] {
        var out: [UInt8] = [], zeros = 0
        for b in sps where out.count < 15 {
            if zeros >= 2 && b == 3 { zeros = 0; continue }
            zeros = b == 0 ? zeros + 1 : 0
            out.append(b)
        }
        if out.count < 15 { throw LinkError("H.265 SPS too short") }
        return out
    }

    /// Codec string for browsers (WebCodecs and MSE).
    static func codecString(_ t: Track) throws -> String {
        if !t.isVideo { return "mp4a.40.\((t.config.first ?? 0) >> 3)" }
        let sps = try set(t, 7, 33)
        if t.codec == "h264" { return String(format: "avc1.%02x%02x%02x", sps[1], sps[2], sps[3]) }
        let p = try profile(sps)
        var compat = Data(p[4...7]).big(0, as: UInt32.self), reversed: UInt32 = 0
        for _ in 0..<32 { reversed = reversed << 1 | compat & 1; compat >>= 1 }
        var limits = p[8...13]
        while limits.last == 0 { limits.removeLast() }
        return "hvc1.\(["", "A", "B", "C"][Int(p[3] >> 6)])\(p[3] & 0x1f).\(String(reversed, radix: 16, uppercase: true))."
            + "\(p[3] & 0x20 != 0 ? "H" : "L")\(p[14])" + limits.map { String(format: ".%X", $0) }.joined()
    }

    // MARK: boxes

    private static func box(_ type: String, _ parts: Data...) -> Data {
        let body = parts.reduce(Data(), +)
        return u32(8 + body.count) + Data(type.utf8) + body
    }

    private static func full(_ type: String, _ version: Int, _ flags: Int, _ parts: Data...) -> Data {
        box(type, u32(version << 24 | flags), parts.reduce(Data(), +))
    }

    private static func u8(_ v: Int...) -> Data { Data(v.map { UInt8(truncatingIfNeeded: $0) }) }
    private static func u16(_ v: Int...) -> Data { v.reduce(into: Data()) { $0.append(big: UInt16(truncatingIfNeeded: $1)) } }
    private static func u32(_ v: Int...) -> Data { v.reduce(into: Data()) { $0.append(big: UInt32(truncatingIfNeeded: $1)) } }
    private static func zero(_ n: Int) -> Data { Data(count: n) }
    private static let matrix = u32(0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x4000_0000)

    /// The start of a file: which tracks there are.
    static func header(_ tracks: [Track]) throws -> Data {
        var parts = full("mvhd", 1, 0, zero(16), u32(1000), zero(8), u32(0x10000), u16(0x100), zero(10), matrix, zero(24), u32(tracks.count + 1))
        for (i, t) in tracks.enumerated() { parts += try trak(i + 1, t) }
        parts += box("mvex", tracks.indices.reduce(Data()) { $0 + full("trex", 0, 0, u32($1 + 1, 1, 0, 0, 0)) })
        return box("ftyp", Data("isom".utf8), u32(0x200), Data("isomiso2iso6avc1mp41".utf8)) + box("moov", parts)
    }

    private static func trak(_ id: Int, _ t: Track) throws -> Data {
        let table = box("stbl",
                        full("stsd", 0, 0, u32(1), try t.isVideo ? videoEntry(t) : audioEntry(t)),
                        full("stts", 0, 0, u32(0)), full("stsc", 0, 0, u32(0)), full("stsz", 0, 0, u32(0, 0)), full("co64", 0, 0, u32(0)))
        let info = box("minf", t.isVideo ? full("vmhd", 0, 1, zero(8)) : full("smhd", 0, 0, zero(4)),
                       box("dinf", full("dref", 0, 0, u32(1), full("url ", 0, 1))), table)
        return box("trak",
                   full("tkhd", 1, 3, zero(16), u32(id, 0), zero(20), u16(t.isVideo ? 0 : 0x100, 0), matrix, u32(t.width << 16, t.height << 16)),
                   box("mdia",
                       full("mdhd", 1, 0, zero(16), u32(t.isVideo ? 90_000 : t.sampleRate), zero(8), u16(0x55c4, 0)),
                       full("hdlr", 0, 0, u32(0), Data((t.isVideo ? "vide" : "soun").utf8), zero(12), Data("sightline\0".utf8)), info))
    }

    private static func videoEntry(_ t: Track) throws -> Data {
        let sps = try set(t, 7, 33), pps = try set(t, 8, 34)
        var config: Data
        if t.codec == "h265" {
            let q = try profile(sps), vps = try set(t, 0xff, 32)
            config = u8(1) + Data(q[3...14]) + u8(0xf0, 0, 0xfc, 0xfd, 0xf8, 0xf8, 0, 0)
            config += u8((((Int(q[2]) >> 1 & 7) + 1) & 7) << 3 | (Int(q[2]) & 1) << 2 | 3, 3)
            for (type, n) in [(32, vps), (33, sps), (34, pps)] { config += u8(0x80 | type, 0, 1) + u16(n.count) + Data(n) }
        } else {
            config = u8(1) + Data(sps[1...3]) + u8(0xff, 0xe1) + u16(sps.count) + Data(sps) + u8(1) + u16(pps.count) + Data(pps)
            if [100, 110, 122, 144].contains(sps[1]) { config += u8(0xfd, 0xf8, 0xf8, 0) }
        }
        let h265 = t.codec == "h265"
        return box(h265 ? "hvc1" : "avc1", zero(6), u16(1), zero(16), u16(t.width, t.height), u32(0x48_0000, 0x48_0000, 0), u16(1), zero(32),
                   u16(0x18, 0xffff), box(h265 ? "hvcC" : "avcC", config))
    }

    private static func audioEntry(_ t: Track) -> Data {
        func tag(_ id: Int, _ size: Int) -> Data { u8(id, 0x80, 0x80, 0x80, size) }
        let asc = t.config.count
        let esds = tag(3, 3 + 5 + 13 + 5 + asc + 5 + 1) + u8(0, 2, 0) + tag(4, 13 + 5 + asc) + u8(0x40, 0x15) + zero(11) + tag(5, asc) + t.config + tag(6, 1) + u8(2)
        return box("mp4a", zero(6), u16(1), zero(8), u16(t.channels, 16), zero(4), u32(t.sampleRate << 16), full("esds", 0, 0, esds))
    }
}

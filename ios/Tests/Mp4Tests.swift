import XCTest
@testable import SightlineCore

/// The app and the hub must write the same MP4; see server/internal/mp4/golden_test.go.
final class Mp4Tests: XCTestCase {
    func testSameHeadersAsTheHub() throws {
        let file = URL(fileURLWithPath: #filePath).deletingLastPathComponent().appendingPathComponent("../../server/internal/mp4/testdata/golden.json")
        let golden = try JSON(Data(contentsOf: file))
        func bytes(_ s: String) -> Data { Data(stride(from: 0, to: s.count, by: 2).map { UInt8(s.dropFirst($0).prefix(2), radix: 16)! }) }
        func hex(_ d: Data) -> String { d.map { String(format: "%02x", $0) }.joined() }
        let list = golden["tracks"] as! [JSON]
        let tracks = try list.map { g in
            let config = bytes(g.text("config"))
            let t = g.text("codec") == "aac" ? Mp4.Track(codec: "aac", config: config, sampleRate: 48000, channels: 1)
                : Mp4.Track(codec: g.text("codec"), config: config, width: 1920, height: 1080)
            XCTAssertEqual(try Mp4.codecString(t), g.text("string"))
            XCTAssertEqual(try hex(Mp4.header([t])), g.text("init"), t.codec)
            return t
        }
        XCTAssertGreaterThan(tracks.count, 2)
        XCTAssertEqual(try hex(Mp4.header([tracks.first!, tracks.last!])), golden.text("init"))
        XCTAssertThrowsError(try Mp4.header([Mp4.Track(codec: "h264", config: Data([1, 2]))]))
    }
}

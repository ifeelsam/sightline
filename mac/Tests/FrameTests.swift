import XCTest
@testable import Sightline

final class FrameTests: XCTestCase {
    func testTakesFramesApart() {
        let sps: [UInt8] = [0x67, 0x64, 0, 0x28], pps: [UInt8] = [0x68, 0xeb], picture: [UInt8] = [0x65, 1, 0, 0, 3, 1, 9]
        // An access unit delimiter, 3 and 4 byte start codes, and zeros at the end.
        let f = Frame(annexB: Data([0, 0, 0, 1, 9, 0xf0, 0, 0, 0, 1] + sps + [0, 0, 1] + pps + [0, 0, 0, 1] + picture + [0, 0]), h265: false)
        XCTAssertEqual(f.sets, [Data(sps), Data(pps)])
        XCTAssertEqual(f.picture, Data([0, 0, 0, 7] + picture))
        XCTAssertTrue(Frame(annexB: Data([1, 2, 3]), h265: false).picture.isEmpty)
        XCTAssertTrue(Frame(annexB: Data(), h265: true).picture.isEmpty)
        XCTAssertEqual(Frame(annexB: Data([0, 0, 1, 0x40, 1, 0, 0, 1, 0x26, 5]), h265: true).sets, [Data([0x40, 1])])
    }

    func testAddresses() {
        for (typed, url) in ["homelab": "http://homelab:7702", " 192.168.1.10:99 ": "http://192.168.1.10:99", "http://10.0.0.2:7702/view/x": "http://10.0.0.2:7702", "[fe80::1]:80": "http://[fe80::1]:80"] {
            XCTAssertEqual(HubAddress(typed: typed)?.url.absoluteString, url)
        }
        for bad in ["", "a b", "https://x", "x:99999", "ftp://x", "http://"] { XCTAssertNil(HubAddress(typed: bad), bad) }
    }

    func testClicksOnThePicture() {
        let view = CGSize(width: 1000, height: 1000), wide = CGSize(width: 1600, height: 800)
        XCTAssertEqual(LivePicture.spot(CGPoint(x: 500, y: 500), in: view, picture: wide), CGPoint(x: 0.5, y: 0.5))
        XCTAssertEqual(LivePicture.spot(CGPoint(x: 0, y: 250), in: view, picture: wide), CGPoint(x: 0, y: 0))
        XCTAssertNil(LivePicture.spot(CGPoint(x: 500, y: 100), in: view, picture: wide))
    }

    func testDatesAndNames() {
        XCTAssertEqual(hubDate("2026-12-31T10:00:00.123456789+05:30"), hubDate("2026-12-31T04:30:00Z"))
        XCTAssertNotNil(hubDate("2026-12-31T04:30:00Z"))
        let tmp = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try! FileManager.default.createDirectory(at: tmp, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tmp) }
        XCTAssertEqual(HubModel.free(tmp, "../../a.mp4").path, tmp.appendingPathComponent("a.mp4").path)
        FileManager.default.createFile(atPath: tmp.appendingPathComponent("a.mp4").path, contents: nil)
        XCTAssertEqual(HubModel.free(tmp, "a.mp4").lastPathComponent, "a 2.mp4")
    }

    func testOneStrangeCameraDoesNotHideTheOthers() throws {
        let c = try HubAPI.decoder.decode(Camera.self, from: Data(#"{"id":"x","online":true,"path":"usb-aoa","caps":null,"state":{"camera_id":"0","awb_lock":true}}"#.utf8))
        XCTAssertEqual(c.state?.awbLock, true)
        XCTAssertEqual(c.title, "x")
        XCTAssertEqual(c.pathName, "USB")
    }
}

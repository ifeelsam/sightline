import XCTest
@testable import SightlineCore

final class StreamSettingsTests: XCTestCase {
    private let caps = Caps(cameras: [
        CameraInfo(id: "0", facing: "back", name: "Back", sizes: [("3840x2160", 30), ("1920x1080", 60), ("640x480", 60)], fps: [24, 30, 60],
                   zoom: 1...10, torch: true, focusModes: ["continuous", "auto", "locked", "manual"], minFocusDistance: 1, ev: -8...8, awbLock: true, stabilization: true),
        CameraInfo(id: "1", facing: "front", name: "Front", sizes: [("1280x720", 30)], fps: [30]),
    ], codecs: ["h264"])
    private lazy var start = StreamSettings.restore(nil, caps)

    private func refused(_ json: String) -> String? {
        do { _ = try start.with(JSON(Data(json.utf8)), caps); return nil } catch { return (error as? BadSetting)?.message ?? "\(error)" }
    }

    func testChangesWhatWasAsked() throws {
        let s = try start.with(JSON(Data(#"{"cmd":"set","id":3,"zoom":2,"torch":true,"fps":60,"exposure":{"ev":-20},"focus":{"mode":"auto","point":[0.5,2]}}"#.utf8)), caps)
        XCTAssertEqual([s.zoom, s.ev], [2, -8])
        XCTAssertTrue(s.torch)
        XCTAssertEqual(s.fps, 60)
        XCTAssertEqual(s.focusPoint, CGPoint(x: 0.5, y: 1))
        XCTAssertEqual(s.json["size"] as? String, "1920x1080")
    }

    func testRefusesInPlainWords() {
        XCTAssertEqual(refused(#"{"size":"1x1"}"#), "This camera cannot record 1x1")
        XCTAssertEqual(refused(#"{"size":"3840x2160","fps":60}"#), "This camera does 3840x2160 at up to 30 fps")
        XCTAssertEqual(refused(#"{"codec":"h265"}"#), "This phone cannot encode h265")
        XCTAssertEqual(refused(#"{"camera_id":"1","torch":true}"#), "This camera has no light")
        XCTAssertEqual(refused(#"{"dance":1}"#), "The app cannot change dance")
        for bad in [#"{"zoom":"x"}"#, #"{"focus":{"mode":"auto","point":[1]}}"#, #"{"fps":null}"#, #"{"focus":7}"#] {
            XCTAssertEqual(refused(bad), "The app did not understand that setting", bad)
        }
    }

    func testAnotherCameraGetsWhatItCanDo() throws {
        let s = try start.with(["camera_id": "1"], caps)
        XCTAssertEqual([s.size, s.focusMode], ["1280x720", "fixed"])
        XCTAssertEqual(StreamSettings.restore(s.json.data, caps), s)
        XCTAssertEqual(StreamSettings.restore(Data("junk".utf8), caps), start)
        XCTAssertEqual(caps.cameras[0].biggest("1920x1080", 30), "3840x2160")
        XCTAssertEqual(caps.cameras[0].biggest("1920x1080", 60), "1920x1080")
    }

    func testGeometry() {
        XCTAssertEqual([0, 90, 180, 270].map { Geometry.turn(front: false, held: $0) }, [90, 180, 270, 0])
        XCTAssertEqual([0, 90, 180, 270].map { Geometry.turn(front: true, held: $0) }, [90, 0, 270, 180])
        XCTAssertEqual(Geometry.toSensor(CGPoint(x: 0.25, y: 0), turn: 90), CGPoint(x: 0, y: 0.75))
        XCTAssertEqual([10, 59, 61, 100, 350, 290].map { Geometry.snap($0, 0) }, [0, 0, 90, 90, 0, 270])
        XCTAssertEqual(Geometry.snap(40, 90), 90)
    }
}

import XCTest
@testable import SightlineCore

let streams: JSON = ["video": ["codec": "h264", "width": 640, "height": 360, "fps": 30, "bitrate": 1_000_000], "audio": NSNull()]

final class TestDelegate: CameraClientDelegate {
    private let lock = NSLock()
    private var _paths: [String] = [], _files: [(Outgoing, String?)] = [], _token: String?
    var paths: [String] { lock.withLock { _paths } }
    var files: [(Outgoing, String?)] { lock.withLock { _files } }
    var token: String? { lock.withLock { _token } }
    func onControl(_ cmd: JSON) -> String? { cmd.text("cmd") == "set" ? nil : "no" }
    func onPath(_ r: Route, _ s: PathState, _ detail: String) { lock.withLock { _paths.append("\(r) \(s) \(detail)".trimmingCharacters(in: .whitespaces)) } }
    func onHub(_ hub: HubInfo, over: Route, token: String?) { if let token { lock.withLock { _token = token } } }
    func onNeedKeyframe() {}
    func onFile(_ file: Outgoing, error: String?) { lock.withLock { _files.append((file, error)) } }
}

func waitFor(_ what: String, _ seconds: Double = 5, _ ok: () throws -> Bool) rethrows {
    let end = now() + seconds
    while try !ok() {
        if now() > end { return XCTFail("timed out waiting for \(what)") }
        usleep(5000)
    }
}

/// The hub's end of one path, driven by the test.
private final class HubEnd {
    let socket: Socket
    let hello: JSON

    init(_ l: Listener) throws {
        guard let s = try l.accept(3) else { throw LinkError("the app did not connect") }
        socket = s
        let m = try s.readMessage()
        XCTAssertEqual(m.type, Wire.hello)
        hello = try JSON(m.payload)
    }

    func send(_ type: UInt8, _ json: JSON) throws { try socket.write(Wire.start(type, json.data.count) + json.data) }

    @discardableResult
    func welcome(_ role: String, _ resume: Int = 0, hub: String = "h1", token: String = "") throws -> HubEnd {
        try send(Wire.welcome, ["proto": 1, "hub": "Home", "hub_id": hub, "camera_id": "c", "role": role, "resume_from": resume, "token": token])
        return self
    }

    func role(_ role: String, _ resume: Int = 0) throws { try send(Wire.control, ["id": 0, "cmd": "set_role", "role": role, "resume_from": resume]) }

    /// The next message of one of `types`; answers nothing, skips the others.
    func next(_ types: UInt8...) throws -> Message {
        while true { let m = try socket.readMessage(); if types.contains(m.type) { return m } }
    }

    func event() throws -> JSON { try JSON(next(Wire.event).payload) }
    func mediaSeq() throws -> Int { Int(try next(Wire.media).payload.big(4, as: UInt64.self)) }
}

final class CameraClientTests: XCTestCase {
    private var usb: Listener!, wifi: Listener!
    private let delegate = TestDelegate()
    private var client: CameraClient!

    override func setUpWithError() throws {
        usb = try Listener(port: 0)
        wifi = try Listener(port: 0)
        client = make(8 << 20)
    }

    override func tearDown() { client.stop() }

    private func make(_ buffer: Int) -> CameraClient {
        let c = CameraClient(.init(deviceID: "dev", name: "Phone", platform: "ios", appVersion: "1"), delegate: delegate, bufferBytes: buffer)
        c.start()
        return c
    }

    // The app waits for the hub on the cable; dialing is the same from here on.
    private func useUSB(_ c: CameraClient? = nil) { let port = usb.port; (c ?? client).setCable(token: nil) { try Socket.dial("127.0.0.1", port) } }
    private func useWifi(_ token: String? = "t") { client.setAddress("127.0.0.1", wifi.port, token: token) }

    private func frames(_ n: Int, _ c: CameraClient? = nil) {
        for i in 0..<n { (c ?? client).publishFrame(Wire.video, key: i % 10 == 0, pts: Int64(i) * 1000, Data(count: 100)) }
    }

    func testDescribesTheStreamBeforeTheFirstKeyframe() throws {
        useUSB()
        let h = try HubEnd(usb).welcome("primary")
        XCTAssertEqual(h.hello.text("path"), "usbmux")
        client.publishConfig(Wire.video, Data([1, 2]), streams: streams)
        frames(3)
        XCTAssertEqual(try JSON(h.next(Wire.event, Wire.media).payload).text("type"), "streams")
        let config = try h.next(Wire.media).payload
        XCTAssertEqual(config[1], UInt8(Wire.config))
        XCTAssertEqual(config.dropFirst(Wire.mediaHeader), Data([1, 2]))
        let key = try h.next(Wire.media).payload
        XCTAssertEqual([key[1], key[2]], [UInt8(Wire.frame), 1])
        XCTAssertEqual(try h.mediaSeq(), 2)
        // A new codec mid-stream: again described before its config.
        client.publishConfig(Wire.video, Data([3]), streams: ["video": ["codec": "h265"]])
        XCTAssertEqual(try h.mediaSeq(), 3)
        XCTAssertEqual((try h.event()["video"] as? JSON)?.text("codec"), "h265")
        XCTAssertEqual(try h.mediaSeq(), 4)
    }

    func testSwitchingPathsLosesNothing() throws {
        useUSB()
        let a = try HubEnd(usb).welcome("primary")
        useWifi()
        let b = try HubEnd(wifi).welcome("standby")
        client.publishConfig(Wire.video, Data([1]), streams: streams)
        frames(50)
        while try a.mediaSeq() < 20 {}
        a.socket.close()
        try b.role("primary", 21)
        XCTAssertEqual(try b.mediaSeq(), 0, "configs first, and nothing while on standby")
        for s in 21...50 { XCTAssertEqual(try b.mediaSeq(), s) }
        frames(1)
        XCTAssertEqual(try b.mediaSeq(), 51)
    }

    func testReturnsToThePathTheHubStillCallsPrimary() throws {
        client.publishConfig(Wire.video, Data([1]), streams: streams)
        useUSB()
        let a = try HubEnd(usb).welcome("primary")
        waitFor("USB") { delegate.paths.contains("usb active") }
        useWifi()
        let b = try HubEnd(wifi).welcome("primary")
        waitFor("Wi-Fi") { delegate.paths.contains("wifi active") }
        frames(5)
        try b.role("standby")
        for s in 0...5 { XCTAssertEqual(try a.mediaSeq(), s) }
    }

    func testSaysSoWhenTheBufferNoLongerHasWhatTheHubNeeds() throws {
        let small = make(2000)
        defer { small.stop() }
        small.publishConfig(Wire.video, Data([1]), streams: streams)
        frames(100, small) // seq 1...100, keeps about 20
        useUSB(small)
        let h = try HubEnd(usb).welcome("primary", 5)
        XCTAssertEqual(try h.event().text("type"), "discontinuity")
        XCTAssertEqual(try h.mediaSeq(), 0)
        XCTAssertEqual(try h.mediaSeq(), 91, "newest keyframe")
    }

    func testAsksForThePinOnceInsteadOfHammeringTheHub() throws {
        useWifi("old")
        let first = try HubEnd(wifi)
        XCTAssertEqual(first.hello.text("token"), "old")
        try first.send(Wire.bye, ["reason": "pairing required: enter the hub PIN in the app"])
        waitFor("PIN request") { delegate.paths.last == "wifi needsPin enter the hub PIN in the app" }
        XCTAssertNil(try wifi.accept(1.2), "retried without a PIN")
        client.setPin("4321")
        let h = try HubEnd(wifi)
        XCTAssertEqual(h.hello.text("pin"), "4321")
        XCTAssertNil(h.hello["token"])
        try h.welcome("primary", token: "new")
        waitFor("token") { delegate.token == "new" }
        h.socket.close()
        XCTAssertEqual(try HubEnd(wifi).hello.text("token"), "new")
    }

    func testStaysWithOneHub() throws {
        useWifi()
        let b = try HubEnd(wifi).welcome("primary", hub: "other")
        waitFor("Wi-Fi") { delegate.paths.contains("wifi active") }
        useUSB()
        let a = try HubEnd(usb).welcome("primary", hub: "mine")
        waitFor("USB") { delegate.paths.contains("usb active") }
        let c = try HubEnd(wifi).welcome("primary", hub: "other")
        waitFor("Wi-Fi refused") { delegate.paths.last == "wifi otherHub connected to another hub" }
        withExtendedLifetime((a, b, c)) {}
    }

    func testAnswersCommands() throws {
        useUSB()
        let h = try HubEnd(usb).welcome("primary")
        client.setState(["zoom": 2])
        XCTAssertEqual(try h.event().text("type"), "state")
        try h.send(Wire.control, ["id": 7, "cmd": "set", "zoom": 2])
        let yes = try h.event()
        XCTAssertEqual(yes.int("id"), 7)
        XCTAssertTrue(yes.flag("ok"))
        try h.send(Wire.control, ["id": 8, "cmd": "dance"])
        XCTAssertEqual(try h.event().text("error"), "no")
    }

    func testUploadsResumeAfterAPathSwitch() throws {
        let f = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString + ".mp4")
        try Data((0..<200_000).map { UInt8(truncatingIfNeeded: $0) }).write(to: f)
        defer { try? FileManager.default.removeItem(at: f) }
        useUSB()
        let a = try HubEnd(usb).welcome("primary")
        useWifi()
        let b = try HubEnd(wifi).welcome("standby")
        client.sendFile(Outgoing(name: "a.mp4", kind: "recording", size: 200_000, sha256: "", url: f))
        let offer = try JSON(a.next(Wire.fileOffer).payload)
        XCTAssertEqual(offer.int("size"), 200_000)
        try a.send(Wire.fileAccept, ["file_id": offer.int("file_id"), "offset": 0])
        _ = try a.next(Wire.fileChunk)
        a.socket.close()
        try b.role("primary")
        let again = try JSON(b.next(Wire.fileOffer).payload).int("file_id")
        try b.send(Wire.fileAccept, ["file_id": again, "offset": 65536])
        var at = 65536
        while true {
            let m = try b.next(Wire.fileChunk, Wire.fileDone)
            if m.type == Wire.fileDone { break }
            XCTAssertEqual(Int(m.payload.big(4, as: UInt64.self)), at)
            XCTAssertEqual(m.payload[Wire.chunkHeader], UInt8(truncatingIfNeeded: at))
            at += m.payload.count - Wire.chunkHeader
        }
        XCTAssertEqual(at, 200_000)
        try b.send(Wire.fileAck, ["file_id": again, "ok": true])
        waitFor("done") { delegate.files.count == 1 }
        XCTAssertNil(delegate.files[0].1)
    }
}

import XCTest
@testable import SightlineCore

final class WebServerTests: XCTestCase, WebSite {
    private let file = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString + ".mp4")
    private let bytes = Data((0..<1000).map { UInt8(truncatingIfNeeded: $0) })
    private let delegate = TestDelegate()
    private let done = NSMutableArray()
    private var client: CameraClient!
    private var web: WebServer!
    private var letIn = true

    var version: String { "1" }
    override var name: String { "Phone" }
    func page(_ name: String) -> Data? { name == "index.html" ? Data("<html>".utf8) : nil }
    func command(_ cmd: JSON) -> String? { if cmd.text("cmd") == "bad" { return "No such thing" }; done.add(cmd.text("cmd")); return nil }
    func files() -> [URL] { FileManager.default.fileExists(atPath: file.path) ? [file] : [] }
    func onTrouble(_ why: String?) {}

    override func setUpWithError() throws {
        try bytes.write(to: file)
        client = CameraClient(.init(deviceID: "d", name: "Phone", platform: "ios", appVersion: "1"), delegate: delegate)
        web = WebServer(port: 0, pin: "123456", secret: Data(count: 32), client: client, site: self) { [unowned self] _ in letIn }
        web.start()
        waitFor("the server") { web.boundPort > 0 }
    }

    override func tearDown() { web.stop(); try? FileManager.default.removeItem(at: file) }

    private func ask(_ line: String, _ body: String = "", _ headers: String...) throws -> (code: Int, head: String, body: Data) {
        let s = try Socket.dial("127.0.0.1", web.boundPort)
        try s.write(Data((["\(line) HTTP/1.1", "Host: phone", "Content-Length: \(body.utf8.count)"] + headers).joined(separator: "\r\n").utf8) + Data("\r\n\r\n\(body)".utf8))
        var all = Data()
        while case let d = try s.readSome(4096), !d.isEmpty { all.append(d) }
        guard let end = all.range(of: Data("\r\n\r\n".utf8)) else { throw LinkError("no answer") }
        let head = String(decoding: all[..<end.lowerBound], as: UTF8.self)
        return (Int(head.split(separator: " ")[1])!, head, Data(all[end.upperBound...]))
    }

    func testChangingAnythingNeedsThePin() throws {
        let set = #"{"cmd":"set"}"#
        for line in ["POST /api/cameras/phone/control", "POST /api/cameras/phone/record", "POST /api/cameras/phone/snapshot", "DELETE /api/recordings/\(file.lastPathComponent)", "GET /api/pairings"] {
            XCTAssertEqual(try ask(line, set).code, 401, line)
            XCTAssertEqual(try ask(line, set, "Cookie: sightline_session=99999999999.00").code, 401, line)
        }
        XCTAssertEqual(done.count, 0)
        let head = try ask("POST /api/login", #"{"pin":"123456"}"#).head
        let cookie = "Cookie: x=1; " + head[head.range(of: "sightline_session=[^;]+", options: .regularExpression)!]
        XCTAssertTrue(try JSON(ask("GET /api/info", "", cookie).body).flag("authed"))
        XCTAssertEqual(try ask("POST /api/cameras/phone/control", set, cookie).code, 200)
        XCTAssertEqual(try JSON(ask("POST /api/cameras/phone/control", #"{"cmd":"bad"}"#, cookie).body).text("error"), "No such thing")
        XCTAssertEqual(try ask("POST /api/cameras/phone/record", #"{"action":"start","where":"phone"}"#, cookie).code, 200)
        XCTAssertEqual(try ask("POST /api/cameras/phone/record", #"{"action":"start","where":"hub"}"#, cookie).code, 409)
        XCTAssertEqual(try ask("POST /api/cameras/phone/control", "nonsense", cookie).code, 400)
        XCTAssertEqual(done as? [String], ["set", "record_start"])
        XCTAssertEqual(try ask("DELETE /api/recordings/\(file.lastPathComponent)", "", cookie).code, 200)
        XCTAssertTrue(files().isEmpty)
    }

    func testGuessingThePinIsStopped() throws {
        for _ in 0..<5 { XCTAssertEqual(try ask("POST /api/login", #"{"pin":"000000"}"#).code, 401) }
        XCTAssertEqual(try ask("POST /api/login", #"{"pin":"123456"}"#).code, 429)
        var time = 1_000_000.0
        let lock = PinLock(pin: "1", secret: Data(count: 8)) { time }
        for _ in 0..<6 { _ = lock.check("a", "2") }
        XCTAssertNil(lock.check("b", "1"))
        XCTAssertEqual(lock.check("a", "1")?.0, 429)
        time += 5 * 60
        XCTAssertNil(lock.check("a", "1"))
        let cookie = lock.issue()
        XCTAssertTrue(lock.valid(cookie))
        XCTAssertFalse(PinLock(pin: "2", secret: Data(count: 8)) { time }.valid(cookie))
        time += 31 * 86400
        XCTAssertFalse(lock.valid(cookie))
    }

    func testPagesAndFiles() throws {
        XCTAssertEqual(try ask("GET /view/phone?clean=1").body, Data("<html>".utf8))
        for bad in ["/../secret.js", "/%2e%2e/a.js", "/missing.js", "/files/b.mp4", "/files/..%2f\(file.lastPathComponent)", "/%zz", "/files/"] {
            XCTAssertTrue([400, 404].contains(try ask("GET \(bad)").code), bad)
        }
        let all = try ask("GET /files/\(file.lastPathComponent)?download=1")
        XCTAssertEqual(all.body, bytes)
        XCTAssertTrue(all.head.contains("attachment"))
        let part = try ask("GET /files/\(file.lastPathComponent)", "", "Range: bytes=10-19")
        XCTAssertEqual(part.code, 206)
        XCTAssertTrue(part.head.contains("Content-Range: bytes 10-19/1000"))
        XCTAssertEqual(part.body, bytes[10..<20])
        XCTAssertEqual(WebServer.range("bytes=-10", 1000), 990..<1000)
        XCTAssertEqual(WebServer.range("bytes=5-", 1000), 5..<1000)
        for bad in ["bytes=1000-", "bytes=-", "bytes=a-b", "bytes=5-1", "x", "bytes=99999999999999999999-"] { XCTAssertNil(WebServer.range(bad, 1000), bad) }
        XCTAssertEqual(try ask("GET /" + String(repeating: "a", count: 9000)).code, 431)
        letIn = false
        XCTAssertThrowsError(try ask("GET /"))
    }

    private final class Browser {
        let socket: Socket
        var head = ""
        init(_ port: Int, _ headers: String...) throws {
            socket = try Socket.dial("127.0.0.1", port)
            let lines = ["GET /ws/stream/phone HTTP/1.1", "Host: phone:7702", "Upgrade: websocket", "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ=="] + headers
            try socket.write(Data((lines.joined(separator: "\r\n") + "\r\n\r\n").utf8))
            while !head.hasSuffix("\r\n\r\n") { head += String(decoding: try socket.read(1), as: UTF8.self) }
        }

        /// The next message that is not a ping or statistics.
        func next() throws -> (json: JSON, data: Data) {
            while true {
                let h = try socket.read(2)
                var n = Int(h[1])
                if n == 126 { n = Int(try socket.read(2).big(0, as: UInt16.self)) } else if n == 127 { n = Int(try socket.read(8).big(0, as: UInt64.self)) }
                let data = n == 0 ? Data() : try socket.read(n)
                if h[0] & 0xf == 2 { return ([:], data) }
                if h[0] & 0xf == 1, case let j = try JSON(data), j.text("type") != "stats" { return (j, data) }
            }
        }
    }

    private let config = Data([0, 0, 0, 1, 0x67, 0x64, 0, 0x28, 0xac, 0xd9, 0x40, 0x78, 0x02, 0x27, 0xe5, 0xc0, 0x44, 0, 0, 3, 0, 4, 0, 0, 3, 0, 0xf0, 0x3c, 0x60, 0xc6, 0x58, 0, 0, 0, 1, 0x68, 0xeb, 0xe3, 0xcb, 0x22, 0xc0])
    private func frame(_ key: Bool, _ pts: Int64) { client.publishFrame(Wire.video, key: key, pts: pts, Data(repeating: 7, count: 100)) }

    func testABrowserSeesTheStream() throws {
        client.setState(["zoom": 1])
        client.publishConfig(Wire.video, config, streams: streams)
        frame(true, 1)
        frame(false, 2)
        let b = try Browser(web.boundPort, "Origin: http://phone:7702")
        XCTAssertTrue(b.head.contains("Sec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo="), b.head)
        let camera = try b.next().json["camera"] as? JSON
        XCTAssertEqual((camera?["state"] as? JSON)?.int("zoom"), 1)
        let start = try b.next().json
        XCTAssertEqual((start["video"] as? JSON)?.text("codec"), "avc1.640028")
        XCTAssertNil(start["audio"])
        XCTAssertEqual(try b.next().data, Data([0, 1, 0, 0, 0, 0, 0, 0, 0, 1]) + config + Data(repeating: 7, count: 100))
        XCTAssertEqual(try b.next().data.count, 110)
        client.setState(["zoom": 2])
        XCTAssertEqual(try b.next().json.text("type"), "state")
        client.publishConfig(Wire.video, config, streams: streams) // the encoder restarted
        frame(true, 3)
        XCTAssertEqual(try b.next().json.text("type"), "init")
        b.socket.close()
        try waitFor("the viewer to go") {
            frame(false, 4)
            let list = try JSONSerialization.jsonObject(with: ask("GET /api/cameras").body) as? [JSON]
            return list?[0].int("viewers") == 0
        }
    }

    func testOtherWebSitesCannotWatch() throws {
        XCTAssertTrue(try Browser(web.boundPort, "Origin: http://evil.example").head.contains("403"))
        XCTAssertTrue(try Browser(web.boundPort).head.contains("101"))
    }

    func testASlowViewerSkipsToTheNewestPicture() {
        client.publishConfig(Wire.video, config, streams: streams)
        let v = CameraClient.Viewer(client)
        func next() -> MediaUnit? { if case .media(let u) = v.next(0) { return u } else { return nil } }
        frame(true, 0)
        XCTAssertEqual(next()?.kind, Wire.config)
        XCTAssertEqual(next()?.pts, 0)
        XCTAssertNil(next())
        for i in 1...400 { frame(i % 50 == 0, Int64(i)) }
        XCTAssertEqual(next()?.kind, Wire.config)
        XCTAssertEqual(next()?.pts, 400)
        XCTAssertNil(next())
    }
}

import CryptoKit
import XCTest
@testable import SightlineCore

/// The app's protocol client against the real hub. Run with scripts/interop.sh.
final class HubInteropTests: XCTestCase {
    private let api = "http://127.0.0.1:31080"

    /// The phone's end of the cable, which can be pulled.
    private final class Cable {
        private let lock = NSLock()
        private var listener: Listener?, open: Socket?
        func plug() throws { let l = try Listener(port: 31711); lock.withLock { listener = l } }
        func pull() { lock.withLock { listener = nil; open?.close(); open = nil } }
        func accept() throws -> Socket {
            guard let l = lock.withLock({ listener }), let s = try l.accept(0.2) else { throw LinkError("no hub") }
            lock.withLock { open = s }
            return s
        }
    }

    private func camera() throws -> JSON {
        let list = try JSONSerialization.jsonObject(with: Data(contentsOf: URL(string: api + "/api/cameras")!)) as? [JSON]
        return list?.first ?? [:]
    }

    private func paths() throws -> String {
        (try camera()["paths"] as? [JSON] ?? []).map { $0.text("kind") + ($0.flag("primary") ? "*" : "") }.sorted().joined(separator: " ")
    }

    private func fps() throws -> Double { (try camera()["fps"] as? NSNumber)?.doubleValue ?? 0 }
    private func gen() throws -> Int { (try camera()["streams"] as? JSON ?? [:]).int("gen") }

    private func post(_ path: String, _ json: JSON) throws -> JSON {
        var r = URLRequest(url: URL(string: api + path)!)
        r.httpMethod = "POST"
        r.httpBody = json.data
        var out = Data()
        let done = DispatchSemaphore(value: 0)
        URLSession.shared.dataTask(with: r) { d, _, _ in out = d ?? Data(); done.signal() }.resume()
        done.wait()
        return try JSON(out)
    }

    func testStreamsSwitchesPathsAndUploads() throws {
        guard let recordings = ProcessInfo.processInfo.environment["SIGHTLINE_INTEROP_RECORDINGS"] else { throw XCTSkip("needs a running hub") }
        let delegate = TestDelegate()
        let c = CameraClient(.init(deviceID: "interop", name: "Interop", platform: "ios", appVersion: "1"), delegate: delegate)
        let cable = Cable()
        try cable.plug()
        c.setCaps(["cameras": []])
        c.setState(["zoom": 1])
        c.start()
        c.setCable(token: nil, open: cable.accept)
        waitFor("pairing over USB") { delegate.token != nil }
        c.setAddress("127.0.0.1", 31701, token: delegate.token)
        try waitFor("both paths") { try paths() == "usbmux* wifi" }

        c.publishConfig(Wire.video, Data([0, 0, 0, 1, 0x67, 0x64, 0, 0x28, 0xac, 0, 0, 0, 1, 0x68, 0xee]), streams: streams)
        let running = NSLock() // held while the camera runs
        running.lock()
        let stopped = expectation(description: "camera stopped")
        startThread("camera") {
            var n = 0
            while !running.try() {
                let key = n % 30 == 0
                c.publishFrame(Wire.video, key: key, pts: Int64(n) * 10_000, Data([0, 0, 0, 1, key ? 0x65 : 0x41]) + Data(repeating: 1, count: 20_000))
                n += 1
                usleep(10_000)
            }
            stopped.fulfill()
        }
        try waitFor("video") { try fps() > 10 }
        let before = try gen()
        XCTAssertTrue(try post("/api/cameras/default/control", ["cmd": "set", "zoom": 2]).flag("ok"))

        let bytes = Data((0..<40_000_000).map { UInt8(truncatingIfNeeded: $0 &* 31 >> 3) })
        let f = FileManager.default.temporaryDirectory.appendingPathComponent("interop.mp4")
        try bytes.write(to: f)
        defer { try? FileManager.default.removeItem(at: f) }
        c.sendFile(Outgoing(name: "interop.mp4", kind: "recording", size: bytes.count, sha256: SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined(), url: f))
        let folder = URL(fileURLWithPath: recordings).appendingPathComponent(try camera().text("id"))
        let part = folder.appendingPathComponent("interop.mp4.part").path
        waitFor("part of the upload") { ((try? FileManager.default.attributesOfItem(atPath: part))?[.size] as? Int ?? 0) > 1_000_000 }
        cable.pull()
        try waitFor("Wi-Fi to take over") { try paths() == "wifi*" }
        waitFor("upload", 20) { !delegate.files.isEmpty }
        XCTAssertNil(delegate.files.first?.1)
        XCTAssertEqual(try Data(contentsOf: folder.appendingPathComponent("interop.mp4")), bytes)

        try cable.plug()
        try waitFor("back to USB") { try paths() == "usbmux* wifi" }
        try waitFor("video") { try fps() > 10 }
        XCTAssertEqual(try gen(), before, "a gap in the stream")
        running.unlock()
        wait(for: [stopped], timeout: 5)
        c.stop()
        try waitFor("goodbye") { try !camera().flag("online") }
    }
}

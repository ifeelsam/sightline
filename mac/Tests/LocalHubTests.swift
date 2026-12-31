import XCTest
@testable import Sightline

/// The hub that the app runs itself; scripts/test.sh says where it is.
@MainActor final class LocalHubTests: XCTestCase {
    private let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    private var ready: [HubAddress] = [], failed: [String] = []

    private func hub(_ config: String) throws -> LocalHub {
        guard let b = ProcessInfo.processInfo.environment["SIGHTLINE_BIN"] else { throw XCTSkip("run scripts/test.sh") }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try config.write(to: folder.appendingPathComponent("config.yaml"), atomically: true, encoding: .utf8)
        return LocalHub(binary: URL(fileURLWithPath: b), folder: folder)
    }

    private func config(http: Int) -> String {
        "device:\n  mode: off\nserver:\n  usb: false\n  http: \"127.0.0.1:\(http)\"\n  rtsp: \"\"\n  app: \"127.0.0.1:0\"\n  data_dir: \"\(folder.path)/hub\"\n"
    }

    override func tearDown() { try? FileManager.default.removeItem(at: folder) }

    private func start(_ h: LocalHub) { h.start(onReady: { self.ready.append($0) }, onFailure: { self.failed.append($0) }) }

    private func wait(_ what: String, _ done: () async -> Bool) async throws {
        for _ in 0..<100 { if await done() { return }; try await Task.sleep(nanoseconds: 100_000_000) }
        XCTFail("timed out waiting for \(what); failures: \(failed)")
        throw CancellationError()
    }

    private func pids() -> [Int32] {
        let p = Process(), out = Pipe()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/pgrep")
        p.arguments = ["-f", folder.lastPathComponent]
        p.standardOutput = out
        try? p.run()
        p.waitUntilExit()
        return String(decoding: out.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self).split(separator: "\n").compactMap { Int32($0) }
    }

    func testRunsRestartsAndStops() async throws {
        let h = try hub(config(http: 37090))
        start(h)
        try await wait("the hub") { ready.count == 1 }
        XCTAssertEqual(h.address?.url.absoluteString, "http://127.0.0.1:37090")
        let api = HubAPI(base: try XCTUnwrap(h.address).url), pin = try XCTUnwrap(h.pin)
        XCTAssertEqual(pin.count, 6)
        try await api.call("POST", ["api", "login"], ["pin": pin])
        let info = try await api.info()
        XCTAssertTrue(info.authed)

        try await Task.sleep(nanoseconds: 5_200_000_000) // long enough to count as working
        let first = try XCTUnwrap(pids().first)
        kill(first, SIGKILL)
        try await wait("it to start again") { ready.count == 2 }
        XCTAssertNotEqual(pids().first, first)
        h.stop() // only closes its input, as a crash of the app would
        XCTAssertNil(h.address)
        try await wait("it to end") { pids().isEmpty }
        XCTAssertEqual(failed, [])
    }

    func testSaysWhyItCannotStart() async throws {
        let h = try hub(config(http: 37080)) // the test hub has this port
        start(h)
        try await wait("the reason") { !failed.isEmpty }
        XCTAssertTrue(failed[0].contains("37080"), failed[0])
        XCTAssertNil(h.address)
    }
}

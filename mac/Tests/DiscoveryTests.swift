import XCTest
@testable import Sightline

final class DiscoveryTests: XCTestCase {
    /// Announced on this Mac only (-lo), so that no phone nearby sees it.
    @MainActor func testFindsAHub() {
        let p = Process(), id = UUID().uuidString
        p.executableURL = URL(fileURLWithPath: "/usr/bin/dns-sd")
        p.arguments = ["-lo", "-R", "Sightline test \(id.prefix(4))", "_sightline._tcp", "local", "37701", "name=Testhub", "id=\(id)", "app_port=37701", "http_port=37080"]
        p.standardOutput = FileHandle.nullDevice
        XCTAssertNoThrow(try p.run())
        defer { p.terminate() }
        let found = expectation(description: "the hub")
        let d = Discovery { h in
            if h.id != id { return }
            XCTAssertEqual(h.name, "Testhub")
            XCTAssertEqual(h.port, 37080)
            XCTAssertNotNil(HubAddress(typed: h.host))
            found.fulfill()
        }
        withExtendedLifetime(d) { wait(for: [found], timeout: 8) }
    }
}

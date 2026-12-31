import AVFoundation
import VideoToolbox
import XCTest
@testable import Sightline

/// Against the real hub and a fake phone; scripts/test.sh starts both.
@MainActor final class HubTests: XCTestCase {
    private var hub: HubModel!

    override func setUp() async throws {
        guard let a = ProcessInfo.processInfo.environment["SIGHTLINE_HUB"].flatMap(HubAddress.init(typed:)) else { throw XCTSkip("run scripts/test.sh") }
        hub = HubModel()
        hub.connect(a, remember: false)
        try await wait("the cameras") { self.hub.cameras.filter(\.online).count == 2 }
    }

    private func wait(_ what: String, _ done: () -> Bool) async throws {
        for _ in 0..<150 { if done() { return }; try await Task.sleep(nanoseconds: 100_000_000) }
        XCTFail("timed out waiting for \(what); trouble: \(hub.trouble ?? "none"), note: \(hub.note ?? "none")")
        throw CancellationError()
    }

    private final class Seen: @unchecked Sendable {
        let lock = NSLock()
        var pictures = 0, bad = 0, size = CGSize.zero, loudest: Float = 0, sound = 0
        var session: VTDecompressionSession?
        var decoder: AACDecoder?

        func video(_ s: CMSampleBuffer) {
            if session == nil { VTDecompressionSessionCreate(allocator: nil, formatDescription: s.formatDescription!, decoderSpecification: nil, imageBufferAttributes: nil, outputCallback: nil, decompressionSessionOut: &session) }
            VTDecompressionSessionDecodeFrame(session!, sampleBuffer: s, flags: [], infoFlagsOut: nil) { status, _, image, _, _ in
                self.lock.withLock {
                    if status != noErr { self.bad += 1 }
                    if let image { self.pictures += 1; self.size = CVImageBufferGetDisplaySize(image) }
                }
            }
        }

        func audio(_ d: Data, _ f: AVAudioFormat) {
            if decoder == nil { decoder = AACDecoder(f) }
            guard let b = decoder?.decode(d) else { return }
            lock.withLock { sound += Int(b.frameLength); for i in 0..<Int(b.frameLength) { loudest = max(loudest, abs(b.floatChannelData![0][i])) } }
        }
    }

    func testPictureAndSound() async throws {
        for (id, codec) in [("cam-h264", "h264"), ("cam-h265", "h265")] {
            let camera = try XCTUnwrap(hub.cameras.first { $0.name == id })
            let seen = Seen()
            let s = LiveStream(try XCTUnwrap(hub.streamURL(camera.id)), onEvent: { _ in }, onVideo: seen.video, onAudio: seen.audio)
            defer { s.stop() }
            try await wait("60 pictures in \(codec)") { seen.lock.withLock { seen.pictures >= 60 } }
            seen.lock.withLock {
                XCTAssertEqual(seen.bad, 0)
                XCTAssertEqual(seen.size, CGSize(width: 1280, height: 720))
                XCTAssertGreaterThan(seen.sound, 48000)
                XCTAssertGreaterThan(seen.loudest, 0.05)
            }
        }
    }

    func testControlsNeedThePin() async throws {
        await hub.logout()
        let c = try XCTUnwrap(hub.cameras.first { $0.name == "cam-h264" })
        XCTAssertFalse(hub.unlocked)
        hub.set(c.id, ["zoom": 2.0])
        try await wait("being asked for the PIN") { hub.askPin }
        await hub.login("9999")
        XCTAssertFalse(hub.unlocked)
        XCTAssertEqual(hub.note, "Wrong PIN")
        await hub.login("4321")
        XCTAssertTrue(hub.unlocked)
        hub.set(c.id, ["zoom": 2.0])
        try await wait("the zoom") { hub.cameras.first { $0.id == c.id }?.state?.zoom == 2 }

        await hub.record(c, .hub, quality: "high")
        try await wait("recording") { hub.cameras.first { $0.id == c.id }?.hubRecords == true }
        try await Task.sleep(nanoseconds: 2_000_000_000)
        await hub.record(try XCTUnwrap(hub.cameras.first { $0.id == c.id }), .hub, quality: "high")
        await hub.loadFiles()
        let f = try XCTUnwrap(hub.files.first)
        XCTAssertNotNil(hubDate(f.time))
        let video = AVURLAsset(url: try XCTUnwrap(hub.url(f)))
        let seconds = try await video.load(.duration).seconds, playable = try await video.load(.isPlayable)
        XCTAssertGreaterThan(seconds, 1)
        XCTAssertTrue(playable)
        await hub.delete(f)
        XCTAssertTrue(hub.files.isEmpty)
    }
}

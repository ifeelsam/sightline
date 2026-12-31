import AVFoundation
import CoreImage

/// Where the picture comes from: the camera, or a test picture in the simulator.
/// Everything runs on the engine's queue.
protocol PictureSource: AnyObject {
    /// Follows changes of zoom, focus, light and so on. `focusAt` is a point in the sensor's own picture.
    func apply(_ s: StreamSettings, focusAt: CGPoint?)
    /// How the phone is held, in clockwise degrees.
    func turn(_ held: Int)
    func photo(_ done: @escaping (Data?, String?) -> Void)
    func stop()
}

#if targetEnvironment(simulator)
/// The simulator has no camera. Draws moving bars and a clock's worth of motion.
final class TestPicture: PictureSource {
    private let timer: DispatchSourceTimer
    private let size: (w: Int, h: Int)
    private let onPicture: (CVPixelBuffer, Int64) -> Void
    private var held = 0
    private var n = 0
    private var zoom = 1.0
    private var last: CVPixelBuffer?
    private var pool: (Int, CVPixelBufferPool)?

    init(_ queue: DispatchQueue, _ s: StreamSettings, size: String, onPicture: @escaping (CVPixelBuffer, Int64) -> Void) {
        self.size = dimensions(size)
        self.onPicture = onPicture
        zoom = s.zoom
        timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now(), repeating: 1 / Double(s.fps), leeway: .milliseconds(1))
        timer.setEventHandler { [weak self] in self?.draw() }
        timer.resume()
    }

    static let caps = Caps(cameras: [
        CameraInfo(id: "back", facing: "back", name: "Back (test picture)", sizes: [("3840x2160", 30), ("1920x1080", 60), ("1280x720", 60)], fps: [24, 30, 60],
                   zoom: 1...10, torch: true, focusModes: ["continuous", "auto", "locked", "manual"], minFocusDistance: 1, ev: -8...8, awbLock: true, stabilization: true),
        CameraInfo(id: "front", facing: "front", name: "Front (test picture)", sizes: [("1280x720", 30)], fps: [30]),
    ], codecs: VideoEncoder.codecs())

    private func draw() {
        let wide = held % 180 != 0
        let w = wide ? size.w : size.h, h = wide ? size.h : size.w
        if pool?.0 != w {
            var p: CVPixelBufferPool?
            CVPixelBufferPoolCreate(nil, nil, [
                kCVPixelBufferWidthKey: w, kCVPixelBufferHeightKey: h, kCVPixelBufferIOSurfacePropertiesKey: [:] as CFDictionary,
                kCVPixelBufferPixelFormatTypeKey: kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange,
            ] as CFDictionary, &p)
            pool = p.map { (w, $0) }
        }
        var b: CVPixelBuffer?
        guard let pool, CVPixelBufferPoolCreatePixelBuffer(nil, pool.1, &b) == kCVReturnSuccess, let b else { return }
        CVPixelBufferLockBaseAddress(b, [])
        let y = CVPixelBufferGetBaseAddressOfPlane(b, 0)!, c = CVPixelBufferGetBaseAddressOfPlane(b, 1)!
        let ys = CVPixelBufferGetBytesPerRowOfPlane(b, 0), cs = CVPixelBufferGetBytesPerRowOfPlane(b, 1)
        let bar = (n * 8) % h
        for row in 0..<h { memset(y + row * ys, abs(row - bar) < 40 ? 235 : Int32(40 + row * 120 / h), w) }
        for row in 0..<h / 2 { memset(c + row * cs, Int32(100 + Int(zoom * 10) + row * 60 / h), w) }
        CVPixelBufferUnlockBaseAddress(b, [])
        n += 1
        last = b
        onPicture(b, Int64(now() * 1e6))
    }

    func apply(_ s: StreamSettings, focusAt: CGPoint?) { zoom = s.zoom }
    func turn(_ held: Int) { self.held = held }
    func stop() { timer.cancel() }

    func photo(_ done: @escaping (Data?, String?) -> Void) {
        let jpeg = last.flatMap { CIContext().jpegRepresentation(of: CIImage(cvPixelBuffer: $0), colorSpace: CGColorSpace(name: CGColorSpace.sRGB)!) }
        done(jpeg, jpeg == nil ? "There is no picture yet" : nil)
    }
}
#endif

#if DEBUG
import AVFoundation
import AppKit

/// For tests: `-look folder` saves pictures of the windows, and of what the video
/// layer shows (which a window's own picture leaves out), a few seconds after the start.
@MainActor enum Look {
    static func start() {
        guard let folder = UserDefaults.standard.string(forKey: "look") else { return }
        let to = URL(fileURLWithPath: folder)
        DispatchQueue.main.asyncAfter(deadline: .now() + 6) {
            for (i, w) in NSApp.windows.enumerated() where w.isVisible && w.frame.height > 100 {
                guard let v = w.contentView?.superview, let r = v.bitmapImageRepForCachingDisplay(in: v.bounds) else { continue }
                v.cacheDisplay(in: v.bounds, to: r)
                try? r.representation(using: .png, properties: [:])?.write(to: to.appendingPathComponent("window\(i).png"))
                if #available(macOS 14.4, *), let p = layer(v.layer)?.sampleBufferRenderer.displayedPixelBuffer() {
                    try? NSBitmapImageRep(ciImage: CIImage(cvPixelBuffer: p)).representation(using: .png, properties: [:])?.write(to: to.appendingPathComponent("video.png"))
                }
            }
        }
    }

    private static func layer(_ l: CALayer?) -> AVSampleBufferDisplayLayer? {
        l as? AVSampleBufferDisplayLayer ?? l?.sublayers?.lazy.compactMap { layer($0) }.first
    }
}
#endif

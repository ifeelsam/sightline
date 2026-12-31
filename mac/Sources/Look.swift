#if DEBUG
import AVFoundation
import AppKit

/// For tests: `-look folder` opens and closes the window and then the panel, says so on
/// standard output, and saves pictures of both and of what the video layer shows (which a
/// window's own picture leaves out).
@MainActor enum Look {
    static func start() {
        guard let folder = UserDefaults.standard.string(forKey: "look") else { return }
        let to = URL(fileURLWithPath: folder)
        Task {
            await step("start", 4)
            NotificationCenter.default.post(name: AppDelegate.openWindow, object: nil)
            await step("window open", 5)
            let window = NSApp.windows.first { $0.isVisible && $0.canBecomeMain && $0.frame.height > 100 }
            save(window, to, "window")
            window?.performClose(nil)
            await step("window closed", 4)
            let icon = NSApp.windows.lazy.compactMap { $0.responds(to: Selector(("statusItem"))) ? $0.value(forKey: "statusItem") as? NSStatusItem : nil }.first
            let before = Set(NSApp.windows.filter(\.isVisible).map(ObjectIdentifier.init))
            NSApp.activate(ignoringOtherApps: true) // a real click does this
            icon?.button?.performClick(nil)
            await step("panel open", 5)
            save(NSApp.windows.first { $0.isVisible && $0.frame.height > 100 && !before.contains(ObjectIdentifier($0)) }, to, "panel")
            icon?.button?.performClick(nil)
            await step("panel closed", 4)
            NSApp.terminate(nil)
        }
    }

    private static func step(_ name: String, _ seconds: UInt64) async {
        try? await Task.sleep(nanoseconds: 300_000_000) // the Dock follows a moment later
        print("\(name), \(NSApp.activationPolicy() == .regular ? "in" : "not in") the Dock")
        fflush(stdout)
        try? await Task.sleep(nanoseconds: seconds * 1_000_000_000)
    }

    private static func save(_ window: NSWindow?, _ folder: URL, _ name: String) {
        guard let v = window?.contentView?.superview, let r = v.bitmapImageRepForCachingDisplay(in: v.bounds) else { return print("no \(name)") }
        v.cacheDisplay(in: v.bounds, to: r)
        try? r.representation(using: .png, properties: [:])?.write(to: folder.appendingPathComponent("\(name).png"))
        if #available(macOS 14.4, *), let p = layer(v.layer)?.sampleBufferRenderer.displayedPixelBuffer() {
            try? NSBitmapImageRep(ciImage: CIImage(cvPixelBuffer: p)).representation(using: .png, properties: [:])?.write(to: folder.appendingPathComponent("\(name)-video.png"))
        }
    }

    private static func layer(_ l: CALayer?) -> AVSampleBufferDisplayLayer? {
        l as? AVSampleBufferDisplayLayer ?? l?.sublayers?.lazy.compactMap { layer($0) }.first
    }
}
#endif

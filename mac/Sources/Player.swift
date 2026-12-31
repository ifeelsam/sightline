import AVFoundation
import SwiftUI

/// Shows one camera live. The system decodes and draws the picture.
@MainActor final class Player: ObservableObject {
    @Published private(set) var connected = false
    @Published private(set) var online = false
    @Published private(set) var playing = false
    @Published private(set) var stats = LiveStream.Stats()
    @Published private(set) var size = CGSize(width: 16, height: 9)
    @Published var muted: Bool { didSet { sound.setMuted(muted); UserDefaults.standard.set(muted, forKey: mutedKey) } }
    private let mutedKey: String

    let layer = AVSampleBufferDisplayLayer()
    private let sound = Sound()
    private var stream: LiveStream?
    private var url: URL?
    private var awake: NSObjectProtocol?

    /// The panel and the window remember their sound apart, so that both open do not echo.
    init(mutedKey: String = "muted") {
        UserDefaults.standard.register(defaults: ["panelMuted": true])
        self.mutedKey = mutedKey
        muted = UserDefaults.standard.bool(forKey: mutedKey)
        layer.videoGravity = .resizeAspect
        layer.backgroundColor = .black
    }

    func play(_ url: URL, camera: String, in hub: HubModel) {
        if stream != nil && url == self.url { return }
        stop()
        self.url = url
        sound.setMuted(muted)
        // Watching is using the Mac: keep the screen on.
        awake = ProcessInfo.processInfo.beginActivity(options: [.userInitiated, .idleDisplaySleepDisabled], reason: "Showing a camera")
        let layer = layer, sound = sound
        var broken = false
        stream = LiveStream(url, onEvent: { [weak self, weak hub] e in
            Task { @MainActor in if let self, let hub { self.on(e, camera, hub) } }
        }, onVideo: { [weak self] s in
            if layer.status == .failed || layer.requiresFlushToResumeDecoding { layer.flush(); broken = true }
            if !layer.isReadyForMoreMediaData { broken = true }
            if broken && s.isDelta { return } // go on from the next keyframe
            broken = false
            layer.enqueue(s)
            Task { @MainActor in if let self, !self.playing { self.playing = true } }
        }, onAudio: { sound.play($0, $1) })
    }

    func stop() {
        stream?.stop()
        stream = nil
        sound.setMuted(true)
        awake.map(ProcessInfo.processInfo.endActivity)
        awake = nil
        (connected, online, playing) = (false, false, false)
        layer.flushAndRemoveImage()
    }

    private func on(_ e: LiveStream.Event, _ camera: String, _ hub: HubModel) {
        if stream == nil { return }
        switch e {
        case .connected: connected = true
        case .lost: connected = false
        case .online(let on, let path):
            if !on { playing = false }
            online = on
            hub.update(camera) { $0.online = on; $0.path = path }
        case .size(let w, let h): size = CGSize(width: w, height: h)
        case .state(let s): hub.update(camera) { $0.state = s }
        case .caps: Task { await hub.refresh() }
        case .stats(let s, let r):
            stats = s
            hub.update(camera) { $0.hubRecording = r }
        }
    }
}

extension CMSampleBuffer {
    /// Whether it only makes sense after the frames before it.
    var isDelta: Bool {
        let a = (CMSampleBufferGetSampleAttachmentsArray(self, createIfNecessary: false) as? [NSDictionary])?.first
        return a?[kCMSampleAttachmentKey_NotSync] as? Bool ?? false
    }
}

struct PlayerView: NSViewRepresentable {
    let player: Player

    func makeNSView(context: Context) -> NSView {
        let v = NSView()
        v.layer = player.layer // first, so that the view uses this one
        v.wantsLayer = true
        return v
    }

    func updateNSView(_ v: NSView, context: Context) {}
}

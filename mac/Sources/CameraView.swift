import SwiftUI

/// The live picture of one camera, and its controls.
struct CameraView: View {
    let camera: Camera
    @StateObject private var player = Player()
    @AppStorage("showControls") private var showControls = true

    var body: some View {
        HStack(spacing: 0) {
            LivePicture(camera: camera, player: player)
            if showControls { ControlsView(camera: camera).frame(width: 290) }
        }
        .navigationTitle(camera.title)
        .navigationSubtitle(player.summary(camera))
        .toolbar {
            ToolbarItemGroup {
                CameraButtons(camera: camera, player: player)
                Button { showControls.toggle() } label: { Label("Controls", systemImage: "slider.horizontal.3") }
                    .help(showControls ? "Hide the controls" : "Show the controls").keyboardShortcut("i", modifiers: [.command, .option])
            }
        }
    }
}

/// The picture itself; it plays while it is on the screen. A click focuses there.
struct LivePicture: View {
    @EnvironmentObject private var hub: HubModel
    let camera: Camera
    @ObservedObject var player: Player
    @State private var shown = false
    @State private var focus: CGPoint?

    /// What to play now: nothing while the window is closed.
    private var source: URL? { shown ? hub.streamURL(camera.id) : nil }
    private func play(_ url: URL?) { if let url { player.play(url, camera: camera.id, in: hub) } else { player.stop() } }

    var body: some View {
        ZStack {
            Color.black
            PlayerView(player: player).accessibilityLabel("Live picture of \(camera.title)")
            GeometryReader { g in
                Color.clear.contentShape(Rectangle()).gesture(SpatialTapGesture().onEnded { tap($0.location, g.size) })
                if let f = focus { Circle().stroke(.yellow, lineWidth: 2).frame(width: 60, height: 60).position(f) }
            }
            if let t = waiting { Text(t).font(.title3).foregroundColor(.white).padding(12).background(.black.opacity(0.6), in: RoundedRectangle(cornerRadius: 8)) }
        }
        .overlay(alignment: .topLeading) { if camera.recording { recordingBadge } }
        .onWindowShown { shown = $0; play($0 ? hub.streamURL(camera.id) : nil) }
        .onDisappear { player.stop() }
        .onChange(of: source, perform: play) // the same camera id at another hub address
    }

    private var recordingBadge: some View {
        TimelineView(.periodic(from: .now, by: 1)) { t in
            let since = hubDate(camera.hubRecords ? camera.hubRecording?.since : camera.state?.recording?.since) ?? t.date
            Label(Duration.seconds(max(0, t.date.timeIntervalSince(since))).formatted(.time(pattern: .hourMinuteSecond)), systemImage: "record.circle")
                .monospacedDigit().foregroundColor(.white).padding(8).background(.red, in: RoundedRectangle(cornerRadius: 8)).padding(12)
        }
    }

    /// Focuses where the picture is clicked. It sits centred, with black bars around it.
    private func tap(_ p: CGPoint, _ view: CGSize) {
        guard camera.lens?.focusModes?.contains("auto") == true, player.playing, let at = Self.spot(p, in: view, picture: player.size) else { return }
        if !hub.unlocked { hub.askPin = true; return }
        focus = p
        Task { try? await Task.sleep(nanoseconds: 900_000_000); if focus == p { focus = nil } }
        hub.set(camera.id, ["focus": ["mode": "auto", "point": [at.x, at.y].map { ($0 * 1000).rounded() / 1000 }] as [String: Any]])
    }

    /// Where on the picture a click landed, from 0 to 1; nil beside it.
    static func spot(_ p: CGPoint, in view: CGSize, picture: CGSize) -> CGPoint? {
        let s = min(view.width / picture.width, view.height / picture.height)
        let w = picture.width * s, h = picture.height * s
        let x = (p.x - (view.width - w) / 2) / w, y = (p.y - (view.height - h) / 2) / h
        return (0...1).contains(x) && (0...1).contains(y) ? CGPoint(x: x, y: y) : nil
    }

    private var waiting: String? {
        if !player.connected { return "Connecting…" }
        if !player.online { return "The phone is not connected. Waiting for it…" }
        return player.playing ? nil : "Waiting for the picture…"
    }
}

/// Sound, photo and record: in the window's toolbar and in the panel.
struct CameraButtons: View {
    @EnvironmentObject private var hub: HubModel
    let camera: Camera
    @ObservedObject var player: Player
    @AppStorage("recordPlace") private var place = HubModel.Place.phone
    @AppStorage("recordQuality") private var quality = "high"

    private var canPhone: Bool { camera.caps?.record != false }
    private var standalone: Bool { hub.info?.standalone == true }
    private var at: HubModel.Place { standalone ? .phone : canPhone ? place : .hub }

    @ViewBuilder var body: some View {
        Button { player.muted.toggle() } label: { Label("Sound", systemImage: player.muted ? "speaker.slash" : "speaker.wave.2") }
            .help(player.muted ? "Turn the sound on" : "Turn the sound off").keyboardShortcut("m", modifiers: .option)
        Button { Task { await hub.photo(camera.id) } } label: { Label("Photo", systemImage: "camera") }
            .help(camera.caps?.snapshot == true ? "Take a full-size photo on the phone" : "This camera cannot take photos")
            .disabled(!player.online || camera.caps?.snapshot != true).keyboardShortcut("p", modifiers: [.command, .shift])
        if camera.recording {
            Button { Task { await hub.record(camera, at, quality: quality) } } label: { Label("Stop recording", systemImage: "stop.circle.fill").foregroundStyle(.red) }
                .help("Stop recording").keyboardShortcut("r")
        } else {
            Menu {
                if !standalone {
                    Picker("Record on", selection: $place) {
                        Text("The phone (best quality)").tag(HubModel.Place.phone)
                        Text("The hub").tag(HubModel.Place.hub)
                        Text("Both").tag(HubModel.Place.both)
                    }.pickerStyle(.inline).disabled(!canPhone)
                }
                if at != .hub {
                    Picker("Quality on the phone", selection: $quality) {
                        Text("High").tag("high"); Text("Biggest size").tag("max"); Text("Same as the stream").tag("stream")
                    }.pickerStyle(.inline)
                }
            } label: { Label("Record", systemImage: "record.circle") } primaryAction: { Task { await hub.record(camera, at, quality: quality) } }
                .help("Record. Hold to choose where").disabled(!player.online)
        }
    }
}

extension Player {
    /// "USB · 30 fps · 3.2 Mbit/s · 1 watching"
    func summary(_ camera: Camera) -> String {
        guard online else { return camera.pathName }
        return "\(camera.pathName) · \(stats.fps) fps · " + String(format: "%.1f Mbit/s", stats.mbit) + " · \(stats.viewers) watching"
    }
}

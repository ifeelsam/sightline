import SwiftUI

/// The live picture of one camera.
struct CameraView: View {
    @EnvironmentObject private var hub: HubModel
    let camera: Camera
    @StateObject private var player = Player()

    var body: some View {
        ZStack {
            Color.black
            PlayerView(player: player).accessibilityLabel("Live picture of \(camera.title)")
            if let t = waiting { Text(t).font(.title3).foregroundColor(.white).padding(12).background(.black.opacity(0.6), in: RoundedRectangle(cornerRadius: 8)) }
        }
        .navigationTitle(camera.title)
        .navigationSubtitle(subtitle)
        .toolbar {
            ToolbarItemGroup {
                Button { player.muted.toggle() } label: { Label(player.muted ? "Sound on" : "Sound off", systemImage: player.muted ? "speaker.slash" : "speaker.wave.2") }
                    .help(player.muted ? "Turn the sound on" : "Turn the sound off").keyboardShortcut("m", modifiers: [])
            }
        }
        .onAppear { if let u = hub.streamURL(camera.id) { player.play(u, camera: camera.id, in: hub) } }
        .onDisappear { player.stop() }
        // The same camera id at another hub address.
        .onChange(of: hub.streamURL(camera.id)) { u in if let u { player.play(u, camera: camera.id, in: hub) } }
    }

    private var waiting: String? {
        if !player.connected { return "Connecting…" }
        if !player.online { return "The phone is not connected. Waiting for it…" }
        return player.playing ? nil : "Waiting for the picture…"
    }

    private var subtitle: String {
        guard player.online else { return camera.pathName }
        let s = player.stats
        return "\(camera.pathName) · \(s.fps) fps · " + String(format: "%.1f Mbit/s", s.mbit) + " · \(s.viewers) watching"
    }
}

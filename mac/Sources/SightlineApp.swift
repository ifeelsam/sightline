import SwiftUI

@main struct SightlineApp: App {
    @StateObject private var hub = HubModel()

    @Environment(\.openWindow) private var openWindow

    var body: some Scene {
        Window("Sightline", id: "main") {
            MainView().environmentObject(hub).onAppear {
                if hub.hub == nil { hub.start() }
                #if DEBUG
                Look.start()
                #endif
            }
        }
        .defaultSize(width: 1180, height: 700)
        .commands {
            SidebarCommands()
            CommandGroup(replacing: .help) { Link("Sightline Guide", destination: URL(string: "https://github.com/ifeelsam/sightline/blob/main/docs/GUIDE.md")!) }
        }
        MenuBarExtra("Sightline", systemImage: hub.cameras.contains { $0.hubRecords || $0.phoneRecords } ? "record.circle" : hub.cameras.contains(where: \.online) ? "video.fill" : "video.slash") {
            Text(hub.trouble == nil ? hub.hubName : "\(hub.hubName) does not answer")
            ForEach(hub.cameras) { c in
                let recording = c.hubRecords || c.phoneRecords
                Text("\(c.title): \(recording ? "recording" : c.pathName)")
                if recording { Button("Stop recording") { Task { await hub.record(c, .hub, quality: "high") } } }
            }
            Divider()
            Toggle("Run a hub on this Mac", isOn: Binding(get: { hub.mine.wanted }, set: { hub.runMine($0) }))
            Button("Open Sightline") { openWindow(id: "main"); NSApp.activate(ignoringOtherApps: true) }
            Button("Quit") { NSApp.terminate(nil) }
        }
    }
}

import SwiftUI

@main struct SightlineApp: App {
    @StateObject private var hub = HubModel()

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
        .commands { CommandGroup(replacing: .help) { Link("Sightline Guide", destination: URL(string: "https://github.com/ifeelsam/sightline/blob/main/docs/GUIDE.md")!) } }
    }
}

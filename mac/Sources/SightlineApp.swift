import SwiftUI

let guide = URL(string: "https://github.com/ifeelsam/sightline/blob/main/docs/GUIDE.md")!

/// Lives in the menu bar. It is in the Dock only while its window is open.
@main struct SightlineApp: App {
    @NSApplicationDelegateAdaptor private var delegate: AppDelegate
    @StateObject private var hub: HubModel

    init() {
        let h = HubModel()
        _hub = StateObject(wrappedValue: h)
        h.start()
    }

    var body: some Scene {
        MenuBarExtra { PanelView().environmentObject(hub) } label: { MenuBarIcon(hub: hub) }.menuBarExtraStyle(.window)
        Window("Sightline", id: "main") {
            MainView().environmentObject(hub)
                .onWindowShown { open in
                    NSApp.setActivationPolicy(open ? .regular : .accessory)
                    hub.askPin = false // asked for in the panel meanwhile
                    if open { NSApp.activate(ignoringOtherApps: true) }
                }
        }
        .defaultSize(width: 1180, height: 700)
        .commands {
            SidebarCommands()
            CommandGroup(replacing: .help) { Link("Sightline Guide", destination: guide) }
        }
    }
}

/// Always there, so it also opens the window for the parts of the app that are no views.
private struct MenuBarIcon: View {
    @ObservedObject var hub: HubModel
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        Image(systemName: hub.cameras.contains(where: \.recording) ? "record.circle" : hub.cameras.contains(where: \.online) ? "video.fill" : "video.slash")
            .accessibilityLabel("Sightline")
            .onReceive(NotificationCenter.default.publisher(for: AppDelegate.openWindow)) { _ in openWindow(id: "main") }
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    static let openWindow = Notification.Name("openWindow")

    func applicationDidFinishLaunching(_: Notification) {
        NSApp.setActivationPolicy(.accessory)
        // The first time, a window says more than a small new icon.
        if UserDefaults.standard.object(forKey: "opened") == nil {
            UserDefaults.standard.set(true, forKey: "opened")
            DispatchQueue.main.async { NotificationCenter.default.post(name: Self.openWindow, object: nil) }
        }
        #if DEBUG
        Look.start()
        #endif
    }

    /// Opened again from Finder or Spotlight while it runs.
    func applicationShouldHandleReopen(_: NSApplication, hasVisibleWindows: Bool) -> Bool {
        NotificationCenter.default.post(name: Self.openWindow, object: nil)
        return false
    }
}

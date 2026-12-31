import ServiceManagement
import SwiftUI

/// What the menu bar icon opens: the picture and everything used often. The rest is in the window.
struct PanelView: View {
    @EnvironmentObject private var hub: HubModel
    @Environment(\.openWindow) private var openWindow
    @State private var typing = false
    @State private var text = ""

    var body: some View {
        VStack(spacing: 10) {
            if let c = hub.camera { PanelCamera(camera: c).id(c.id) } else { NoCamera(typing: $typing).frame(minHeight: 160).fixedSize(horizontal: false, vertical: true) }
            // Alerts would close the panel, so it asks in place.
            if typing {
                ask("192.168.1.10", "Connect", hint: "The address of the hub's web page, or the one a phone shows when it works without a hub.") {
                    if let a = HubAddress(typed: $0) { hub.connect(a); typing = false } else { hub.say("That is not an address") }
                }
            } else if hub.info != nil, !hub.unlocked, !hub.usesMine {
                ask("PIN", "Unlock", secret: true, hint: "To change anything. " + hub.pinHint) { p in Task { await hub.login(p) } }
            }
            if let n = hub.note { Text(n).font(.callout).foregroundStyle(.secondary) }
            Divider()
            HStack {
                HubMenu(typing: $typing).fixedSize()
                Spacer()
                Button { open(files: true) } label: { Image(systemName: "film.stack") }.help("Recordings").accessibilityLabel("Recordings").disabled(hub.info == nil)
                Button { open(files: false) } label: { Image(systemName: "macwindow") }.help("Open the window: big picture and all settings").accessibilityLabel("Open the window")
                Menu {
                    Toggle("Open at login", isOn: Binding(get: { SMAppService.mainApp.status == .enabled }, set: { on in
                        do { if on { try SMAppService.mainApp.register() } else { try SMAppService.mainApp.unregister() } } catch { hub.say(error.localizedDescription) }
                    }))
                    Link("Guide", destination: guide)
                    Divider()
                    Button("Quit Sightline") { NSApp.terminate(nil) }
                } label: { Image(systemName: "gearshape") }.menuIndicator(.hidden).fixedSize().accessibilityLabel("More")
            }
            .buttonStyle(.borderless)
        }
        .padding(12)
        .frame(width: 340)
    }

    private func open(files: Bool) {
        hub.showFiles = files
        openWindow(id: "main")
        NSApp.activate(ignoringOtherApps: true)
    }

    private func ask(_ prompt: String, _ button: String, secret: Bool = false, hint: String, _ done: @escaping (String) -> Void) -> some View {
        let go = { let t = text.trimmingCharacters(in: .whitespaces); text = ""; if !t.isEmpty { done(t) } }
        return VStack(alignment: .leading, spacing: 4) {
            HStack {
                Group { if secret { SecureField(prompt, text: $text) } else { TextField(prompt, text: $text) } }.textFieldStyle(.roundedBorder).onSubmit(go)
                Button(button, action: go)
                if !secret { Button("Cancel") { typing = false; text = "" } }
            }
            Text(hint).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        }
    }
}

private struct PanelCamera: View {
    @EnvironmentObject private var hub: HubModel
    let camera: Camera
    @StateObject private var player = Player(mutedKey: "panelMuted")

    var body: some View {
        HStack {
            if hub.cameras.count > 1 {
                Picker("Camera", selection: Binding(get: { camera.id }, set: { hub.chosen = $0 })) {
                    ForEach(hub.cameras) { Text($0.title).tag($0.id) }
                }.labelsHidden().fixedSize()
            } else { Text(camera.title).font(.headline) }
            Spacer()
            if let b = camera.state?.battery { Label("\(b)%", systemImage: camera.state?.charging == true ? "battery.100.bolt" : "battery.50").font(.caption).foregroundStyle(.secondary) }
        }
        LivePicture(camera: camera, player: player)
            // The panel has no height of its own to fit it in. An upright picture gets bars beside it.
            .frame(height: min(340, 316 * player.size.height / max(player.size.width, 1))).clipShape(RoundedRectangle(cornerRadius: 8))
        HStack {
            Text(player.summary(camera)).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            Spacer()
            CameraButtons(camera: camera, player: player).labelStyle(.iconOnly).buttonStyle(.borderless).menuStyle(.borderlessButton).fixedSize()
        }
        if camera.state?.hot == true { Text("The phone is hot. Lower the frame rate or size.").font(.callout).foregroundStyle(.orange) }
        ControlsView(camera: camera, short: true)
            .scrollDisabled(true).scrollContentBackground(.hidden).fixedSize(horizontal: false, vertical: true).padding(.horizontal, -12)
    }
}

import SwiftUI

struct MainView: View {
    @EnvironmentObject private var hub: HubModel
    /// A camera's id, or the recordings.
    private static let recordings = "/recordings"
    @State private var chosen: String? = UserDefaults.standard.string(forKey: "open")
    @State private var typing = false
    @State private var address = ""
    @State private var pin = ""

    /// The camera to show: the chosen one, or the first that is there.
    private var camera: Camera? { hub.cameras.first { $0.id == chosen } ?? hub.cameras.first(where: \.online) ?? hub.cameras.first }

    var body: some View {
        NavigationSplitView {
            List(selection: Binding(get: { chosen == Self.recordings ? chosen : camera?.id }, set: { chosen = $0 })) {
                Section("Cameras") {
                    ForEach(hub.cameras) { c in
                        Label {
                            VStack(alignment: .leading) {
                                Text(c.title)
                                Text(c.pathName).font(.caption).foregroundStyle(.secondary)
                            }
                        } icon: { Image(systemName: c.online ? "video.fill" : "video.slash").foregroundStyle(c.online ? .green : .secondary) }
                        .tag(c.id)
                    }
                }
                if hub.info != nil { Section("Library") { Label("Recordings", systemImage: "film.stack").tag(Self.recordings) } }
            }
            .safeAreaInset(edge: .bottom) { hubMenu.padding(10) }
            .navigationSplitViewColumnWidth(min: 190, ideal: 210)
        } detail: {
            if chosen == Self.recordings && hub.info != nil { FilesView() } else if let c = camera { CameraView(camera: c).id(c.id) } else { empty }
        }
        .overlay(alignment: .bottom) {
            if let n = hub.note { Text(n).padding(.horizontal, 14).padding(.vertical, 8).background(.regularMaterial, in: Capsule()).padding(24) }
        }
        .alert("Unlock the controls", isPresented: $hub.askPin) {
            SecureField("PIN", text: $pin)
            Button("Unlock") { let p = pin.trimmingCharacters(in: .whitespaces); pin = ""; Task { await hub.login(p) } }
            Button("Cancel", role: .cancel) { pin = "" }
        } message: { Text(hub.info?.standalone == true ? "The PIN is in the app on the phone." : "Run \"sightline pin\" on the hub's computer to see the PIN.") }
        .alert("Hub address", isPresented: $typing) {
            TextField("192.168.1.10", text: $address)
            Button("Connect") {
                if let a = HubAddress(typed: address) { hub.connect(a) } else { hub.say("That is not an address") }
            }
            Button("Cancel", role: .cancel) {}
        } message: { Text("The address of the hub's web page, or the one a phone shows when it works without a hub.") }
    }

    private var hubMenu: some View {
        Menu {
            ForEach(hub.found, id: \.id) { h in
                Button("\(h.name) (\(h.host))" + (h.url == hub.hub?.url ? " ✓" : "")) { hub.connect(h) }
            }
            Button("Type an address…") { address = hub.hub.map { "\($0.host):\($0.port)" } ?? ""; typing = true }
            if hub.info?.pinRequired == true {
                Divider()
                if hub.unlocked { Button("Lock the controls") { Task { await hub.logout() } } } else { Button("Unlock the controls…") { hub.askPin = true } }
            }
        } label: { Label(hub.hubName, systemImage: hub.trouble == nil && hub.hub != nil ? "server.rack" : "exclamationmark.triangle") }
    }

    private var empty: some View {
        VStack(spacing: 10) {
            Image(systemName: "video.slash").font(.largeTitle).foregroundStyle(.secondary)
            if hub.hub == nil {
                Text("Looking for a hub on this network…").font(.title3)
                Button("Type an address…") { typing = true }
            } else if let why = hub.trouble {
                Text("\(hub.hubName) does not answer").font(.title3)
                Text(why).foregroundStyle(.secondary)
                Text("Trying again by itself.").foregroundStyle(.secondary)
            } else if hub.info == nil {
                ProgressView()
            } else {
                Text("No phone yet").font(.title3)
                Text("Open the Sightline app on the phone, or plug it into the hub's computer.").foregroundStyle(.secondary)
            }
        }
        .multilineTextAlignment(.center).padding().frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

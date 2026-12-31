import AVFoundation
import SwiftUI

/// The one screen: the picture, how the phone is connected, and a few settings.
struct MainView: View {
    @ObservedObject var power: Power

    var body: some View {
        if let e = power.engine {
            CameraView(engine: e)
        } else {
            VStack(spacing: 16) {
                Text(power.trouble ?? "Starting the camera…").multilineTextAlignment(.center)
                if power.trouble != nil {
                    Button("Open settings") { UIApplication.shared.open(URL(string: UIApplication.openSettingsURLString)!) }
                }
            }.padding()
        }
    }
}

struct CameraView: View {
    @ObservedObject var engine: Engine
    @State private var showSettings = false
    @State private var showHubs = false
    @State private var askPin = false
    @State private var dismissedPin = false
    @State private var typeAddress = false
    @State private var text = ""
    @State private var message: String?
    /// The screen's brightness before it was dimmed.
    @State private var dimmed: CGFloat?

    var body: some View {
        ZStack(alignment: .bottom) {
            Color.black.ignoresSafeArea()
            if dimmed == nil { Picture(engine: engine) { message = $0 } }
            panel
            if dimmed != nil {
                Color.black.ignoresSafeArea().overlay(Text("Streaming goes on. Tap to wake the screen.").font(.footnote).foregroundColor(Color(white: 0.3)))
                    .onTapGesture(perform: wake).accessibilityAddTraits(.isButton)
            }
        }
        .statusBarHidden(dimmed != nil)
        .persistentSystemOverlays(dimmed == nil ? .automatic : .hidden)
        .onDisappear(perform: wake)
        .onChange(of: needsPin) { needs in
            if needs && !dismissedPin { text = ""; askPin = true }
            if !needs { dismissedPin = false }
        }
        .sheet(isPresented: $showSettings) { SettingsView(engine: engine, draft: engine.settings) }
        .confirmationDialog(engine.found.isEmpty ? "No hubs found on this network" : "Hub", isPresented: $showHubs, titleVisibility: .visible) {
            ForEach(engine.found.values.sorted { $0.name < $1.name }, id: \.id) { h in
                Button("\(h.name) (\(h.host))" + (h.id == engine.chosen?.id ? " ✓" : "")) { engine.choose(h) }
            }
            Button("Type an address…") { text = engine.chosen?.host ?? ""; typeAddress = true }
        }
        .alert("Pair with \(engine.chosen.map(\.name).flatMap { $0.isEmpty ? nil : $0 } ?? "the hub")", isPresented: $askPin) {
            SecureField("PIN", text: $text).keyboardType(.numberPad)
            Button("Pair") { engine.setPin(text.trimmingCharacters(in: .whitespaces)) }
            Button("Not now", role: .cancel) { dismissedPin = true }
        } message: { Text("The PIN is on the hub: run \"sightline pin\" there. Plugging in USB pairs without it.") }
        .alert("Hub address", isPresented: $typeAddress) {
            TextField("192.168.1.10", text: $text).keyboardType(.URL).autocorrectionDisabled().textInputAutocapitalization(.never)
            Button("Connect", action: connect)
            Button("Cancel", role: .cancel) {}
        }
        .alert(message ?? "", isPresented: Binding(get: { message != nil }, set: { if !$0 { message = nil } })) { Button("OK") {} }
    }

    private var panel: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(status).font(.headline)
            Text("USB: " + path(.usb))
            Text("Wi-Fi: " + path(.wifi))
            // Looks again now and then, because the phone's address can change.
            TimelineView(.periodic(from: .now, by: 3)) { _ in
                if let note = engine.webNote { Text(note).textSelection(.enabled) }
            }
            if engine.uploads > 0 { Text("\(engine.uploads) file\(engine.uploads == 1 ? "" : "s") to copy to the hub") }
            HStack {
                Button("Hub") { if needsPin { text = ""; askPin = true } else { showHubs = true } }
                Button("Settings") { showSettings = true }
                Button("Dim screen") { dimmed = UIScreen.main.brightness; UIScreen.main.brightness = 0 }
            }.buttonStyle(.bordered).padding(.top, 6)
        }
        .font(.subheadline)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding()
        .background(.ultraThinMaterial)
    }

    private func wake() { if let b = dimmed { UIScreen.main.brightness = b; dimmed = nil } }

    private var needsPin: Bool {
        // Over USB the hub pairs the phone by itself, so do not bother anyone then.
        engine.paths[.wifi]?.state == .needsPin && engine.paths[.usb]?.state != .active
    }

    private var status: String {
        if let p = engine.problem { return p }
        let live = engine.paths.values.contains { $0.state == .active }
        let to = live ? "Streaming to \(engine.hubName ?? "the hub")" : "Not connected to a hub"
        return engine.recordingSince == nil ? to : to + " · recording"
    }

    private func path(_ r: Route) -> String {
        switch engine.paths[r]?.state {
        case nil, .off: r == .wifi ? "looking for a hub on this network" : "off"
        case .searching: r == .usb ? "not connected" : "trying \(engine.chosen?.host ?? "the hub")"
        case .standby: "ready to take over"
        case .active: "streaming"
        case .needsPin: "needs the hub PIN"
        case .otherHub: "leads to another hub"
        }
    }

    private func connect() {
        let t = text.trimmingCharacters(in: .whitespaces).replacingOccurrences(of: "http://", with: "").split(separator: "/").first ?? ""
        let p = t.split(separator: ":")
        let port = p.count == 2 ? Int(p[1]) ?? 0 : Wire.port
        guard let host = p.first, p.count <= 2, (1...65535).contains(port) else { message = "That is not an address"; return }
        engine.choose(SavedHub(id: "", name: "", host: String(host), port: port))
    }
}

/// The picture as people will see it. Tapping focuses there.
private struct Picture: View {
    @ObservedObject var engine: Engine
    let onError: (String) -> Void
    @State private var screen = 0

    var body: some View {
        GeometryReader { g in
            // The picture is upright in the room. Turn it back if the screen did not turn along (rotation lock).
            let off = (screen - engine.held + 360) % 360
            let sideways = off % 180 != 0
            let d = dimensions(engine.settings.size)
            let aspect = engine.held % 180 != 0 ? CGFloat(d.w) / CGFloat(d.h) : CGFloat(d.h) / CGFloat(d.w)
            Frames(engine: engine)
                .aspectRatio(aspect, contentMode: .fit)
                .overlay(GeometryReader { p in
                    Color.clear.contentShape(Rectangle()).gesture(SpatialTapGesture().onEnded { focus($0.location, p.size) })
                })
                .frame(width: sideways ? g.size.height : g.size.width, height: sideways ? g.size.width : g.size.height)
                .rotationEffect(.degrees(Double(off)))
                .position(x: g.size.width / 2, y: g.size.height / 2)
                .onAppear(perform: readScreen)
                .onChange(of: g.size) { _ in readScreen() }
                .onChange(of: engine.held) { _ in readScreen() }
        }
        .ignoresSafeArea()
        .accessibilityLabel("Camera picture")
    }

    private func readScreen() {
        let o = (UIApplication.shared.connectedScenes.first as? UIWindowScene)?.interfaceOrientation
        screen = switch o { case .landscapeLeft: 90; case .landscapeRight: 270; case .portraitUpsideDown: 180; default: 0 }
    }

    private func focus(_ at: CGPoint, _ size: CGSize) {
        guard engine.caps.camera(engine.settings.cameraID)!.focusModes.contains("auto") else { return }
        if let e = engine.set(["focus": ["mode": "auto", "point": [at.x / size.width, at.y / size.height].map(Double.init)] as JSON]) { onError(e) }
    }
}

private struct Frames: UIViewRepresentable {
    let engine: Engine

    final class View: UIView {
        override class var layerClass: AnyClass { AVSampleBufferDisplayLayer.self }
        var display: AVSampleBufferDisplayLayer { layer as! AVSampleBufferDisplayLayer }
        weak var engine: Engine?
    }

    func makeUIView(context: Context) -> View {
        let v = View()
        let layer = v.display
        v.engine = engine
        engine.preview = { p in
            guard let f = try? CMVideoFormatDescription(imageBuffer: p),
                  let s = try? CMSampleBuffer(imageBuffer: p, formatDescription: f, sampleTiming: CMSampleTimingInfo(duration: .invalid, presentationTimeStamp: .zero, decodeTimeStamp: .invalid)) else { return }
            (CMSampleBufferGetSampleAttachmentsArray(s, createIfNecessary: true) as? [NSMutableDictionary])?.first?[kCMSampleAttachmentKey_DisplayImmediately] = true
            if layer.status == .failed { layer.flush() }
            layer.enqueue(s)
        }
        return v
    }

    func updateUIView(_ v: View, context: Context) {}
    static func dismantleUIView(_ v: View, coordinator: ()) { v.engine?.preview = nil }
}

private struct SettingsView: View {
    @ObservedObject var engine: Engine
    @State var draft: StreamSettings
    @State private var keep = true
    @State private var ease = false
    @State private var web = false
    @State private var error: String?
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        let cam = engine.caps.camera(draft.cameraID)!
        NavigationView {
            Form {
                Section {
                    Picker("Camera", selection: Binding(get: { draft.cameraID }, set: { draft.cameraID = $0; draft = draft.fit(engine.caps) })) {
                        ForEach(engine.caps.cameras, id: \.id) { Text($0.name).tag($0.id) }
                    }
                    Picker("Size", selection: $draft.size) { ForEach(cam.sizes.map(\.name), id: \.self) { Text($0.replacingOccurrences(of: "x", with: " × ")) } }
                    Picker("Frames per second", selection: $draft.fps) { ForEach(cam.fps, id: \.self) { Text("\($0)") } }
                    Picker("Format", selection: $draft.codec) {
                        ForEach(engine.caps.codecs, id: \.self) { Text($0 == "h265" ? "H.265 (smaller, fewer players)" : "H.264 (plays everywhere)") }
                    }
                    Picker("Quality", selection: $draft.bitrate) {
                        ForEach(Set([4, 8, 12, 20, 40].map { $0 * 1_000_000 } + [draft.bitrate]).sorted(), id: \.self) { Text("\($0 / 1_000_000) Mbit/s") }
                    }
                    Toggle("Microphone", isOn: $draft.mic)
                    if cam.torch { Toggle("Light", isOn: $draft.torch) }
                    if cam.stabilization { Toggle("Stabilization", isOn: $draft.stabilization) }
                }
                Section {
                    Toggle("Watch in a browser without a hub", isOn: $web)
                } footer: {
                    Text("Anyone on the same network can then see the picture and your recordings; the controls need a PIN.")
                }
                Section {
                    Toggle("Keep recordings on the phone after copying them to the hub", isOn: $keep)
                    Toggle("Lower the quality when the phone gets hot", isOn: $ease)
                } footer: {
                    Text("Recordings and photos are in the Files app, under On My iPhone › Sightline. Version \(Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? ""). More controls are in the hub's web page.")
                }
            }
            .navigationTitle("Settings").navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
                ToolbarItem(placement: .confirmationAction) { Button("Save", action: save) }
            }
            .alert(error ?? "", isPresented: Binding(get: { error != nil }, set: { if !$0 { error = nil } })) { Button("OK") {} }
        }
        .navigationViewStyle(.stack)
        .onAppear { keep = engine.store.keepAfterUpload; ease = engine.store.easeWhenHot; web = engine.store.standalone }
    }

    private func save() {
        engine.store.keepAfterUpload = keep
        engine.store.easeWhenHot = ease
        // Only what was changed here: the hub may have changed the rest meanwhile.
        let before = engine.settings.json, after = draft.json
        let keys = ["camera_id", "size", "fps", "codec", "bitrate", "mic", "torch", "stabilization"]
        let cmd = after.filter { k, v in keys.contains(k) && !(before[k] as? NSObject == v as? NSObject) }
        error = cmd.isEmpty ? nil : engine.set(cmd)
        if error == nil { engine.setStandalone(web); dismiss() }
    }
}

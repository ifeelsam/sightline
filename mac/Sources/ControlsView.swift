import SwiftUI

/// The settings of the phone's camera, as far as it has them.
struct ControlsView: View {
    @EnvironmentObject private var hub: HubModel
    let camera: Camera
    /// Only what people change often, for the panel.
    var short = false

    var body: some View {
        Form {
            if !hub.unlocked && !short {
                Section { Button("Unlock the controls…") { hub.askPin = true } }
            }
            if let caps = camera.caps, let state = camera.state, let lens = camera.lens {
                Group { settings(caps, state, lens) }.disabled(!hub.unlocked || !camera.online)
            } else {
                Text("Waiting for the camera to report its settings…").foregroundStyle(.secondary)
            }
        }
        .formStyle(.grouped)
    }

    private func set(_ patch: [String: Any]) { hub.set(camera.id, patch) }

    @ViewBuilder private func settings(_ caps: Caps, _ s: CameraState, _ lens: Caps.Lens) -> some View {
        if short {
            Section { picture(caps, s, lens); optics(caps, s, lens) }
        } else {
            Section("Picture") { picture(caps, s, lens) }
            Section("Camera") { optics(caps, s, lens) }
            Section("Phone") {
                if let b = s.battery { LabeledContent("Battery", value: "\(b)%" + (s.charging == true ? ", charging" : "")) }
                if s.hot == true { Text("The phone is hot. Lower the frame rate or size, or move it out of the sun.").foregroundStyle(.orange) }
                if let n = s.uploads, n > 0 { Text("\(n) file\(n == 1 ? "" : "s") still copying from the phone") }
            }
        }
    }

    @ViewBuilder private func picture(_ caps: Caps, _ s: CameraState, _ lens: Caps.Lens) -> some View {
        if let all = caps.cameras, all.count > 1 { pick("Lens", all.map { ($0.id, $0.name ?? $0.facing ?? $0.id) }, s.cameraId) { set(["camera_id": $0]) } }
        if let v = lens.sizes, !v.isEmpty { pick("Size", v.map { ($0, $0.replacingOccurrences(of: "x", with: " × ")) }, s.size) { set(["size": $0]) } }
        if let v = lens.fps, !v.isEmpty { pick("Frame rate", v.map { ($0, "\($0) fps") }, s.fps) { set(["fps": $0]) } }
        if !short, let v = caps.codecs, v.count > 1 { pick("Format", v.map { ($0, $0 == "h265" ? "H.265" : "H.264") }, s.codec) { set(["codec": $0]) } }
        if !short, let b = s.bitrate {
            SliderRow(label: "Quality", value: Double(b) / 1e6, range: 1...max(2, Double(caps.maxBitrate ?? 50_000_000) / 1e6), step: 1, text: { "\(Int($0)) Mbit/s" }) { set(["bitrate": Int($0) * 1_000_000]) }
        }
        if !short, let v = lens.stabilization, v.count > 1 { pick("Stabilization", v.map { ($0, $0.firstUpper) }, s.stabilization ?? "off") { set(["stabilization": $0]) } }
    }

    @ViewBuilder private func optics(_ caps: Caps, _ s: CameraState, _ lens: Caps.Lens) -> some View {
        if let z = lens.zoom, z.count == 2, z[1] > z[0] {
            SliderRow(label: "Zoom", value: s.zoom ?? 1, range: z[0]...z[1], step: 0.1, text: { String(format: "%.1f×", $0) }) { set(["zoom": $0]) }
        }
        if let m = lens.focusModes, !m.isEmpty {
            let names = ["continuous": "Continuous", "auto": "Click the picture", "locked": "Locked", "manual": "Manual"]
            pick("Focus", m.map { ($0, names[$0] ?? $0) }, s.focus?.mode ?? "continuous") { set(["focus": ["mode": $0]]) }
            if s.focus?.mode == "manual", let near = lens.minFocusDistance, near > 0 {
                SliderRow(label: "Distance", value: s.focus?.distance ?? 0, range: 0...near, step: 0.01,
                          text: { $0 == 0 ? "∞" : lens.focusMetric == false ? "\(Int(($0 * 100).rounded()))% near" : String(format: "%.2f m", 1 / $0) }) {
                    set(["focus": ["mode": "manual", "distance": $0] as [String: Any]])
                }
            }
        }
        if let ev = lens.ev, ev.count == 2, ev[1] > ev[0] {
            SliderRow(label: "Exposure", value: s.exposure?.ev ?? 0, range: ev[0]...ev[1], step: max(lens.evStep ?? 0.1, 0.01), text: { String(format: "%+.1f EV", $0) }) { set(["exposure": ["ev": $0]]) }
            if !short { toggle("Lock exposure", s.exposure?.lock) { set(["exposure": ["lock": $0]]) } }
        }
        if !short, lens.awbLock == true { toggle("Lock white balance", s.awbLock) { set(["awb_lock": $0]) } }
        if lens.torch == true { toggle("Light", s.torch) { set(["torch": $0]) } }
        if caps.audio == true { toggle("Microphone", s.mic) { set(["mic": $0]) } }
    }

    /// The phone's answer moves the choice, not the click: it may refuse.
    private func pick<T: Hashable>(_ label: String, _ options: [(T, String)], _ now: T?, _ on: @escaping (T) -> Void) -> some View {
        Picker(label, selection: Binding<T?>(get: { now }, set: { if let v = $0, v != now { on(v) } })) {
            if !options.contains(where: { $0.0 == now }) { Text("–").tag(now) }
            ForEach(options, id: \.0) { Text($0.1).tag(T?.some($0.0)) }
        }
    }

    private func toggle(_ label: String, _ now: Bool?, _ on: @escaping (Bool) -> Void) -> some View {
        Toggle(label, isOn: Binding(get: { now ?? false }, set: on))
    }
}

/// A slider that sends its value when it is let go.
private struct SliderRow: View {
    let label: String
    let value: Double
    let range: ClosedRange<Double>
    let step: Double
    let text: (Double) -> String
    let on: (Double) -> Void
    @State private var draft: Double?

    var body: some View {
        let now = min(max(draft ?? value, range.lowerBound), range.upperBound)
        VStack(alignment: .leading, spacing: 2) {
            LabeledContent(label) { Text(text(now)).monospacedDigit() }
            // No step in the slider itself: macOS would draw a mark for each.
            Slider(value: Binding(get: { now }, set: { draft = min(($0 / step).rounded() * step, range.upperBound) }), in: range) { editing in
                if !editing, let d = draft { on(d) }
            }.labelsHidden().accessibilityLabel(label)
        }
        .onChange(of: value) { _ in draft = nil }
        // The phone may keep its old value, and then nothing changes.
        .task(id: draft) { if draft != nil { try? await Task.sleep(nanoseconds: 4_000_000_000); if !Task.isCancelled { draft = nil } } }
    }
}

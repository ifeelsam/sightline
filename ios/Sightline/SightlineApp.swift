import AVFoundation
import SwiftUI

@main
struct SightlineApp: App {
    @Environment(\.scenePhase) private var phase
    @StateObject private var power = Power()

    var body: some Scene {
        WindowGroup { MainView(power: power).preferredColorScheme(.dark) }
            .onChange(of: phase) { p in
                if p == .active { power.on() }
                if p == .background { power.off() }
            }
    }
}

/// Runs the engine while the app is on screen.
final class Power: ObservableObject {
    @Published private(set) var engine: Engine?
    /// Why there is no engine, or nil.
    @Published private(set) var trouble: String?
    private var asking = false

    func on() {
        UIApplication.shared.isIdleTimerDisabled = true // the camera stops when the screen locks
        if engine != nil || asking { return }
        asking = true
        allowed(.video) { camera in
            self.allowed(.audio) { _ in // without it there is no sound
                self.asking = false
                if !camera { self.trouble = "Sightline needs the camera. Allow it in the app's settings."; return }
                if UIApplication.shared.applicationState == .background { return }
                self.engine = Engine()
                self.engine?.start()
                self.trouble = self.engine == nil ? "This phone has no camera the app can use." : nil
            }
        }
    }

    func off() {
        UIApplication.shared.isIdleTimerDisabled = false
        guard let e = engine else { return }
        engine = nil
        // A few seconds more, to finish a recording and say goodbye to the hub.
        var task = UIBackgroundTaskIdentifier.invalid
        let end = { if task != .invalid { UIApplication.shared.endBackgroundTask(task); task = .invalid } }
        task = UIApplication.shared.beginBackgroundTask(expirationHandler: end)
        e.stop { DispatchQueue.main.asyncAfter(deadline: .now() + 1, execute: end) }
    }

    private func allowed(_ t: AVMediaType, _ then: @escaping (Bool) -> Void) {
        #if targetEnvironment(simulator)
        then(true)
        #else
        AVCaptureDevice.requestAccess(for: t) { ok in DispatchQueue.main.async { then(ok) } }
        #endif
    }
}

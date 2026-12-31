import SwiftUI

extension View {
    /// Says whether the window or panel around a view is open. SwiftUI keeps the views of
    /// closed ones, without onDisappear or any updates, so they would go on streaming.
    func onWindowShown(_ on: @escaping (Bool) -> Void) -> some View { background(Spy(on: on)) }
}

private struct Spy: NSViewRepresentable {
    let on: (Bool) -> Void

    final class Watcher: NSView {
        var on: (Bool) -> Void = { _ in }
        private var last: Bool?
        private var watch: NSKeyValueObservation?

        override func viewDidMoveToWindow() {
            watch = window?.observe(\.isVisible, options: [.initial, .new]) { [weak self] _, _ in
                // Later, because views must not change while they are being updated.
                DispatchQueue.main.async {
                    guard let self, let w = self.window else { return }
                    let now = w.isVisible || w.isMiniaturized
                    if now != self.last { self.last = now; self.on(now) }
                }
            }
        }
    }

    func makeNSView(context: Context) -> Watcher { let v = Watcher(); v.on = on; return v }
    func updateNSView(_ v: Watcher, context: Context) { v.on = on }
}

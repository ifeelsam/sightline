import AppKit
import Foundation

/// The hub this app shows, its cameras and files.
@MainActor final class HubModel: ObservableObject {
    @Published private(set) var hub: HubAddress?
    @Published private(set) var found: [HubAddress] = []
    @Published private(set) var info: HubInfo?
    @Published private(set) var cameras: [Camera] = []
    @Published private(set) var files: [MediaFile] = []
    /// Why the hub does not answer, or nil.
    @Published private(set) var trouble: String?
    /// Shown for a moment at the bottom of the window.
    @Published private(set) var note: String?
    @Published var askPin = false
    /// What the window shows; the panel shows the same camera.
    @Published var chosen: String?
    @Published var showFiles = UserDefaults.standard.string(forKey: "open") == "recordings"
    /// The camera to show: the chosen one, or the first that is there.
    var camera: Camera? { cameras.first { $0.id == chosen } ?? cameras.first(where: \.online) ?? cameras.first }

    /// The hub inside this app.
    let mine = LocalHub()
    private var discovery: Discovery?
    private var polling: Task<Void, Never>?
    private var loggingIn = false
    private var noteTask: Task<Void, Never>?
    private let defaults = UserDefaults.standard

    /// Changing anything needs the PIN, unless the hub has none.
    var unlocked: Bool { info.map { $0.authed || !$0.pinRequired } ?? false }
    var hubName: String { [info?.name, hub?.name, hub?.host].compactMap { $0 }.first { !$0.isEmpty } ?? "No hub" }
    var pinHint: String { info?.standalone == true ? "The PIN is in the app on the phone." : "Run \"sightline pin\" on the hub's computer to see the PIN." }
    private var api: HubAPI? { hub.map { HubAPI(base: $0.url) } }

    /// Starts with the last hub. `-hub host:port` uses that one and looks for no others: for tests.
    func start() {
        if let t = defaults.string(forKey: "hub").flatMap(HubAddress.init(typed:)) { return connect(t, remember: false) }
        if !mine.wanted, let s = Self.saved { connect(s) }
        discovery = Discovery { [weak self] h in MainActor.assumeIsolated { self?.found(h) } }
        if mine.wanted { runMine(true) }
    }

    var usesMine: Bool { mine.address != nil && hub == mine.address }

    /// Runs a hub on this Mac and shows it, or goes back to the one before.
    func runMine(_ on: Bool) {
        mine.wanted = on
        if !on {
            let used = usesMine
            mine.stop()
            objectWillChange.send()
            if used { disconnect(); if let s = Self.saved ?? found.first { connect(s) } }
            return
        }
        mine.start(onReady: { [weak self] a in
            guard let self else { return }
            self.found.removeAll { $0.id == self.mine.id }
            self.connect(a, remember: false)
        }, onFailure: { [weak self] why in
            guard let self else { return }
            self.runMine(false)
            self.say(why)
        })
    }

    private func disconnect() {
        polling?.cancel()
        (hub, info, cameras, files, trouble) = (nil, nil, [], [], nil)
    }

    private static var saved: HubAddress? { UserDefaults.standard.data(forKey: "lastHub").flatMap { try? JSONDecoder().decode(HubAddress.self, from: $0) } }

    private func found(_ h: HubAddress) {
        if h.id == mine.id { return } // already known, at a shorter way
        found = (found.filter { $0.id != h.id } + [h]).sorted { $0.name < $1.name }
        // Follow our hub to a new address; take the first one if there is none yet.
        if hub == nil && !mine.wanted || hub?.id == h.id && hub != h { connect(h) }
    }

    func connect(_ h: HubAddress, remember: Bool = true) {
        if remember { defaults.set(try? JSONEncoder().encode(h), forKey: "lastHub") }
        if h.url != hub?.url { (info, cameras, files, trouble) = (nil, [], [], nil) }
        hub = h
        polling?.cancel()
        polling = Task { [weak self] in
            while !Task.isCancelled {
                await self?.refresh()
                try? await Task.sleep(nanoseconds: 3_000_000_000)
            }
        }
    }

    func refresh() async {
        guard let api else { return }
        do {
            async let i = api.info()
            async let c = api.cameras()
            let (newInfo, list) = try await (i, c)
            if hub?.url != api.base { return } // another hub was chosen meanwhile
            // App-free mode is always listed; it only counts while a phone uses it.
            let shown = list.filter { $0.online || $0.platform != "scrcpy" }
            if info != newInfo { info = newInfo }
            if cameras != shown { cameras = shown }
            if trouble != nil { trouble = nil }
            if usesMine, !unlocked, !loggingIn, let pin = mine.pin { // this Mac's own hub needs no typing
                loggingIn = true
                await login(pin)
                loggingIn = false
            }
        } catch {
            if hub?.url == api.base && !Task.isCancelled { trouble = error.localizedDescription }
        }
    }

    func loadFiles() async {
        guard let api, let list = try? await api.files(), hub?.url == api.base else { return }
        if files != list { files = list }
    }

    func streamURL(_ camera: String) -> URL? { api?.stream(camera) }
    func url(_ f: MediaFile) -> URL? { api?.file(f) }

    func say(_ text: String) {
        note = text
        noteTask?.cancel()
        noteTask = Task { try? await Task.sleep(nanoseconds: 3_500_000_000); if !Task.isCancelled { note = nil } }
    }

    /// News from the live stream, faster than asking.
    func update(_ camera: String, _ change: (inout Camera) -> Void) {
        guard let i = cameras.firstIndex(where: { $0.id == camera }) else { return }
        var c = cameras[i]
        change(&c)
        if c != cameras[i] { cameras[i] = c }
    }

    // MARK: things that need the PIN

    func login(_ pin: String) async {
        do { try await api?.call("POST", ["api", "login"], ["pin": pin]) } catch { return say(error.localizedDescription) }
        await refresh()
    }

    func logout() async {
        _ = try? await api?.call("POST", ["api", "logout"])
        await refresh()
    }

    /// Runs a request; errors are shown, and a missing PIN is asked for.
    @discardableResult
    private func send(_ method: String, _ path: [String], _ body: [String: Any]? = nil) async -> Bool {
        do {
            try await api?.call(method, path, body)
            return api != nil
        } catch {
            if (error as? HubError)?.code == 401 { askPin = true; say("That needs the PIN"); await refresh() } else { say(error.localizedDescription) }
            return false
        }
    }

    func set(_ camera: String, _ patch: [String: Any]) {
        Task { await send("POST", ["api", "cameras", camera, "control"], patch.merging(["cmd": "set"]) { a, _ in a }); await refresh() }
    }

    func photo(_ camera: String) async {
        if await send("POST", ["api", "cameras", camera, "snapshot"], [:]) { say("Photo taken") }
    }

    enum Place: String, CaseIterable { case phone, hub, both }

    func record(_ c: Camera, _ place: Place, quality: String) async {
        let stop = c.hubRecords || c.phoneRecords
        let at: Place = stop ? (c.hubRecords && c.phoneRecords ? .both : c.hubRecords ? .hub : .phone) : place
        if await send("POST", ["api", "cameras", c.id, "record"], ["action": stop ? "stop" : "start", "where": at.rawValue, "quality": quality]) {
            say(!stop ? "Recording" : at == .hub ? "Saved on the hub" : info?.standalone == true ? "Saved on the phone" : "Stopped. The phone copies its file to the hub")
        }
        await refresh()
    }

    func delete(_ f: MediaFile) async {
        await send("DELETE", ["api", "recordings"] + f.path.split(separator: "/").map(String.init))
        await loadFiles()
    }

    /// Saves a copy in Downloads and shows it in Finder.
    func save(_ f: MediaFile) async {
        guard let from = url(f) else { return }
        say("Saving \(f.name)…")
        do {
            let (part, response) = try await HubAPI.session.download(from: from)
            guard (response as? HTTPURLResponse)?.statusCode == 200 else { throw HubError(errorDescription: "The hub does not have \(f.name) any more") }
            let to = Self.free(FileManager.default.urls(for: .downloadsDirectory, in: .userDomainMask)[0], f.name)
            try FileManager.default.moveItem(at: part, to: to)
            say("Saved in Downloads")
            NSWorkspace.shared.activateFileViewerSelecting([to])
        } catch { say(error.localizedDescription) }
    }

    /// A name that is not taken yet: "a.mp4", "a 2.mp4", ... Never leads out of the folder.
    nonisolated static func free(_ folder: URL, _ name: String) -> URL {
        let safe = (name as NSString).lastPathComponent as NSString
        return (1...).lazy.map { folder.appendingPathComponent($0 == 1 ? safe as String : "\(safe.deletingPathExtension) \($0).\(safe.pathExtension)") }
            .first { !FileManager.default.fileExists(atPath: $0.path) }!
    }
}

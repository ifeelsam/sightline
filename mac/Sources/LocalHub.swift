import Foundation

/// The hub that comes with the app, run as a helper. It stops when the app
/// quits or crashes, because its input closes then.
@MainActor final class LocalHub {
    private let binary: URL
    private let folder: URL
    private var process: Process?
    private var input: Pipe?
    private var started = Date.distantPast
    private var onReady: (HubAddress) -> Void = { _ in }
    private var onFailure: (String) -> Void = { _ in }
    /// Set while it runs.
    private(set) var address: HubAddress?

    /// Whether it should run, also after the app starts again.
    var wanted: Bool {
        get { UserDefaults.standard.bool(forKey: "hubOnThisMac") }
        set { UserDefaults.standard.set(newValue, forKey: "hubOnThisMac") }
    }

    init(binary: URL = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/sightline"),
         folder: URL = UserDefaults.standard.string(forKey: "hubFolder").map(URL.init(fileURLWithPath:)) // for tests
            ?? FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0].appendingPathComponent("Sightline")) {
        self.binary = binary
        self.folder = folder
    }

    private func read(_ name: String) -> String? {
        (try? String(contentsOf: folder.appendingPathComponent("hub/\(name)"), encoding: .utf8))?.trimmingCharacters(in: .whitespacesAndNewlines)
    }
    var pin: String? { address == nil ? nil : read("pin") }
    var id: String? { read("hub-id") }

    /// The first settings; people can change the file.
    private func config() throws -> URL {
        let f = folder.appendingPathComponent("config.yaml")
        if FileManager.default.fileExists(atPath: f.path) { return f }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let name = (Host.current().localizedName ?? "Mac").filter { !"\"\\".contains($0) && !$0.isNewline }
        let movies = FileManager.default.urls(for: .moviesDirectory, in: .userDomainMask)[0].appendingPathComponent("Sightline")
        try """
        # Settings of the hub in the Mac app. All of them: sightline init
        device:
          # App-free mode only over the cable, so that it leaves a phone alone that another hub uses.
          mode: usb
        server:
          name: "\(name)"
          data_dir: "\(folder.appendingPathComponent("hub").path)"
        record:
          dir: "\(movies.path)"

        """.write(to: f, atomically: true, encoding: .utf8)
        return f
    }

    func start(onReady: @escaping (HubAddress) -> Void, onFailure: @escaping (String) -> Void) {
        if process != nil { return }
        self.onReady = onReady
        self.onFailure = onFailure
        launch()
    }

    func stop() {
        process?.terminationHandler = nil
        try? input?.fileHandleForWriting.close()
        (process, input, address) = (nil, nil, nil)
    }

    private func launch() {
        let p = Process(), toHub = Pipe(), log = Pipe()
        do {
            p.executableURL = binary
            p.arguments = ["run", "-until-stdin-closes", "-config", try config().path]
        } catch { return onFailure("Cannot write the hub's settings: \(error.localizedDescription)") }
        // Apps do not get the Terminal's PATH, and the hub looks for adb.
        var env = ProcessInfo.processInfo.environment
        env["PATH"] = [env["PATH"] ?? "/usr/bin:/bin", "/opt/homebrew/bin", "/usr/local/bin", NSHomeDirectory() + "/Library/Android/sdk/platform-tools"].joined(separator: ":")
        p.environment = env
        p.standardInput = toHub
        p.standardError = log
        p.standardOutput = FileHandle.nullDevice
        let logFile = folder.appendingPathComponent("hub.log")
        FileManager.default.createFile(atPath: logFile.path, contents: nil)
        let saved = try? FileHandle(forWritingTo: logFile)
        let lines = Lines()
        log.fileHandleForReading.readabilityHandler = { [weak self, weak p] h in
            let d = h.availableData
            if d.isEmpty { h.readabilityHandler = nil; return }
            try? saved?.write(contentsOf: d)
            for l in lines.add(d) where l.contains("sightline is running") {
                guard let r = l.range(of: #"web=http://[^ ]+"#, options: .regularExpression), let port = l[r].split(separator: ":").last.flatMap({ Int($0) }) else { continue }
                Task { @MainActor in if let self, let p, self.process === p { self.ready(port) } }
            }
        }
        p.terminationHandler = { [weak self] p in
            Task { @MainActor in if let self, self.process === p { self.ended(lines.last) } }
        }
        do { try p.run() } catch { return onFailure("Cannot start the hub: \(error.localizedDescription)") }
        (process, input, started) = (p, toHub, Date())
    }

    private func ready(_ port: Int) {
        let a = HubAddress(id: "", name: "This Mac", host: "127.0.0.1", port: port)
        address = a
        onReady(a)
    }

    /// It ended by itself. Something it cannot start with, such as a port in use, is for people to solve.
    private func ended(_ why: String) {
        let worked = address != nil && Date().timeIntervalSince(started) > 5
        stop()
        if worked { launch() } else { onFailure("The hub stopped: " + why.replacingOccurrences(of: "error: ", with: "")) }
    }

    /// Puts pieces of a log together into lines.
    private final class Lines: @unchecked Sendable {
        private let lock = NSLock()
        private var rest = Data()
        private var _last = "no reason given"
        var last: String { lock.withLock { rest.isEmpty ? _last : String(decoding: rest, as: UTF8.self) } }

        func add(_ d: Data) -> [String] {
            lock.withLock {
                rest.append(d)
                var out: [String] = []
                while let i = rest.firstIndex(of: 10) {
                    out.append(String(decoding: rest[rest.startIndex..<i], as: UTF8.self))
                    rest = Data(rest[(i + 1)...])
                }
                if let l = out.last { _last = l }
                return out
            }
        }
    }
}

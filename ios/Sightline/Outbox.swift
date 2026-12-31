import CryptoKit
import Foundation

/// Finished recordings and photos, and which of them still have to reach the
/// hub. That list survives restarts. They are in the app's folder in Files.
final class Outbox {
    static let folder = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
    /// Recordings that are still being written, or were when the app ended.
    private static let unfinished = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0].appendingPathComponent("unfinished")

    private let store: Store
    private let client: CameraClient
    private let onChange: () -> Void
    private let queue = DispatchQueue(label: "files", qos: .utility)
    private let lock = NSLock()
    private var waiting: [[String: String]] // name, kind, size, sha256

    init(_ store: Store, _ client: CameraClient, onChange: @escaping () -> Void) {
        self.store = store
        self.client = client
        self.onChange = onChange
        waiting = store.outbox
        try? FileManager.default.createDirectory(at: Self.unfinished, withIntermediateDirectories: true)
    }

    var count: Int { lock.withLock { waiting.count } }

    /// Sends what the last run left. Call once, before anything is recorded.
    func start() {
        waiting.forEach(send)
        let left = (try? FileManager.default.contentsOfDirectory(at: Self.unfinished, includingPropertiesForKeys: nil)) ?? []
        queue.async { for f in left { self.keep(f, upload: self.store.paired) } }
    }

    /// Finished recordings and photos, newest first.
    static func files() -> [URL] {
        func time(_ f: URL) -> Date { (try? f.resourceValues(forKeys: [.contentModificationDateKey]).contentModificationDate) ?? .distantPast }
        let all = (try? FileManager.default.contentsOfDirectory(at: folder, includingPropertiesForKeys: [.contentModificationDateKey, .fileSizeKey])) ?? []
        return all.filter { ["mp4", "jpg"].contains($0.pathExtension) }.map { ($0, time($0)) }.sorted { $0.1 > $1.1 }.map(\.0)
    }

    static func newRecording() -> URL { unfinished.appendingPathComponent(name("mp4")) }

    private static func name(_ type: String) -> String {
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "yyyy-MM-dd_HHmmss"
        let base = f.string(from: Date())
        // Two photos within a second.
        return (1...).lazy.map { base + ($0 > 1 ? "-\($0)" : "") + "." + type }
            .first { !FileManager.default.fileExists(atPath: folder.appendingPathComponent($0).path) }!
    }

    func recorded(_ f: URL, upload: Bool) { queue.async { self.keep(f, upload: upload) } }

    func photo(_ jpeg: Data, upload: Bool) {
        queue.async {
            let f = Self.folder.appendingPathComponent(Self.name("jpg"))
            do { try jpeg.write(to: f, options: .atomic) } catch { return NSLog("cannot save the photo: %@", error.localizedDescription) }
            if upload { self.add(f, "snapshot") }
        }
    }

    private func keep(_ part: URL, upload: Bool) {
        let f = Self.folder.appendingPathComponent(part.lastPathComponent)
        do {
            if Self.size(part) == 0 { return try FileManager.default.removeItem(at: part) } // killed in its first second
            try FileManager.default.moveItem(at: part, to: f)
        } catch { return NSLog("cannot finish %@: %@", part.lastPathComponent, error.localizedDescription) }
        if upload { add(f, "recording") }
    }

    private static func size(_ f: URL) -> Int { (try? FileManager.default.attributesOfItem(atPath: f.path)[.size] as? Int) ?? 0 }

    private func add(_ f: URL, _ kind: String) {
        guard let h = try? FileHandle(forReadingFrom: f) else { return }
        var hash = SHA256()
        while autoreleasepool(invoking: {
            guard let d = try? h.read(upToCount: 1 << 20), !d.isEmpty else { return false }
            hash.update(data: d)
            return true
        }) {}
        let entry = ["name": f.lastPathComponent, "kind": kind, "size": String(Self.size(f)), "sha256": hash.finalize().map { String(format: "%02x", $0) }.joined()]
        lock.withLock { waiting.append(entry); store.outbox = waiting }
        send(entry)
        onChange()
    }

    private func send(_ e: [String: String]) {
        client.sendFile(Outgoing(name: e["name"]!, kind: e["kind"]!, size: Int(e["size"]!)!, sha256: e["sha256"]!, url: Self.folder.appendingPathComponent(e["name"]!)))
    }

    /// The hub has the file, or it cannot be sent.
    func done(_ file: Outgoing, _ error: String?) {
        if let error {
            NSLog("%@ not sent: %@", file.name, error)
            // Still on the phone: keep it on the list for the next start. Deleted by the person: forget it.
            if FileManager.default.fileExists(atPath: file.url.path) { return }
        } else if !store.keepAfterUpload {
            try? FileManager.default.removeItem(at: file.url)
        }
        lock.withLock { waiting.removeAll { $0["name"] == file.name }; store.outbox = waiting }
        onChange()
    }
}

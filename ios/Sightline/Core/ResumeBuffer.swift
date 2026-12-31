import Foundation

/// The most recent media, so a path switch can resend what was in flight. It
/// always starts at a video keyframe and has no gaps in `seq`. Not thread-safe:
/// CameraClient guards it.
struct ResumeBuffer {
    private var units: [MediaUnit] = []
    private(set) var bytes = 0
    let limit: Int

    init(limit: Int) { self.limit = limit }

    var isEmpty: Bool { units.isEmpty }
    var first: Int { units[0].seq }
    var end: Int { units[units.count - 1].seq + 1 }

    /// Returns false when even one group of pictures is far too big and had to go.
    mutating func add(_ u: MediaUnit) -> Bool {
        let key = Self.isKey(u)
        if units.isEmpty && !key { return true }
        if key { trim() }
        units.append(u)
        bytes += u.data.count
        if bytes <= 2 * limit { return true }
        units.removeAll()
        bytes = 0
        return false
    }

    /// Drops whole groups of pictures from the front while over the limit.
    private mutating func trim() {
        var n = 0
        while bytes > limit && n < units.count {
            repeat {
                bytes -= units[n].data.count
                n += 1
            } while n < units.count && !Self.isKey(units[n])
        }
        units.removeFirst(n)
    }

    subscript(seq: Int) -> MediaUnit? {
        units.isEmpty || seq < first || seq >= end ? nil : units[seq - first]
    }

    var newestKey: Int? { units.last(where: Self.isKey)?.seq }

    private static func isKey(_ u: MediaUnit) -> Bool { u.track == Wire.video && u.kind == Wire.frame && u.key }
}

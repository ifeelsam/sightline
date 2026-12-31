import Foundation

/// A TCP connection with blocking calls and time limits. `close` may be called
/// from any thread; the descriptor itself goes when nobody uses the object.
final class Socket {
    private let fd: Int32

    /// Reads and writes fail when nothing moves for this long.
    static let deadAfter = 2.0

    init(fd: Int32, timeout: Double = deadAfter) {
        self.fd = fd
        set(SOL_SOCKET, SO_NOSIGPIPE, Int32(1))
        set(IPPROTO_TCP, TCP_NODELAY, Int32(1))
        set(SOL_SOCKET, SO_SNDBUF, Int32(256 << 10)) // or an upload queues seconds of data ahead of live frames
        let t = timeval(tv_sec: Int(timeout), tv_usec: Int32((timeout - Double(Int(timeout))) * 1e6))
        set(SOL_SOCKET, SO_RCVTIMEO, t)
        set(SOL_SOCKET, SO_SNDTIMEO, t)
    }

    deinit { Darwin.close(fd) }

    private func set<T>(_ level: Int32, _ option: Int32, _ value: T) {
        withUnsafePointer(to: value) { _ = setsockopt(fd, level, option, $0, socklen_t(MemoryLayout<T>.size)) }
    }

    static func dial(_ host: String, _ port: Int) throws -> Socket {
        var hints = addrinfo()
        hints.ai_socktype = SOCK_STREAM
        var list: UnsafeMutablePointer<addrinfo>?
        guard getaddrinfo(host, String(port), &hints, &list) == 0 else { throw LinkError("cannot find \(host)") }
        defer { freeaddrinfo(list) }
        var last = LinkError("cannot find \(host)")
        for a in sequence(first: list, next: { $0?.pointee.ai_next }).compactMap({ $0?.pointee }) {
            let fd = socket(a.ai_family, a.ai_socktype, a.ai_protocol)
            if fd < 0 { continue }
            let s = Socket(fd: fd)
            // Connecting has no time limit of its own.
            let flags = fcntl(fd, F_GETFL)
            _ = fcntl(fd, F_SETFL, flags | O_NONBLOCK)
            if connect(fd, a.ai_addr, a.ai_addrlen) != 0 {
                var p = pollfd(fd: fd, events: Int16(POLLOUT), revents: 0)
                var error = errno
                if error == EINPROGRESS {
                    error = ETIMEDOUT
                    var size = socklen_t(MemoryLayout<Int32>.size)
                    if poll(&p, 1, Int32(deadAfter * 1000)) > 0 { getsockopt(fd, SOL_SOCKET, SO_ERROR, &error, &size) }
                }
                if error != 0 { errno = error; last = .system("cannot reach \(host)"); continue }
            }
            _ = fcntl(fd, F_SETFL, flags)
            return s
        }
        throw last
    }

    func close() { shutdown(fd, SHUT_RDWR) }

    /// The address this connection came in on.
    var localAddress: String? { address(getsockname) }
    var peerAddress: String? { address(getpeername) }

    private func address(_ get: (Int32, UnsafeMutablePointer<sockaddr>?, UnsafeMutablePointer<socklen_t>?) -> Int32) -> String? {
        var s = sockaddr_storage()
        var n = socklen_t(MemoryLayout<sockaddr_storage>.size)
        return withUnsafeMutablePointer(to: &s) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { p in
                get(fd, p, &n) == 0 ? numericHost(p) : nil
            }
        }
    }

    func write(_ parts: Data...) throws {
        // One call for header and payload, so small messages stay one packet.
        var bytes = parts.count > 1 && parts[0].count + parts[1].count <= 1400 ? [parts.reduce(Data(), +)] : parts
        while !bytes.isEmpty {
            let d = bytes.removeFirst()
            try d.withUnsafeBytes { b in
                var at = 0
                while at < b.count {
                    let n = Darwin.send(fd, b.baseAddress! + at, b.count - at, 0)
                    if n < 0 && errno == EINTR { continue }
                    if n <= 0 { throw LinkError.system("cannot send") }
                    at += n
                }
            }
        }
    }

    /// Reads what is there, up to `count` bytes; empty at the end.
    func readSome(_ count: Int) throws -> Data {
        var d = Data(count: count)
        let n = try d.withUnsafeMutableBytes { try receive($0.baseAddress!, count) }
        return d.prefix(n)
    }

    func read(_ count: Int) throws -> Data {
        var d = Data(count: count)
        try d.withUnsafeMutableBytes { b in
            var at = 0
            while at < count {
                let n = try receive(b.baseAddress! + at, count - at)
                if n == 0 { throw LinkError("connection closed") }
                at += n
            }
        }
        return d
    }

    private func receive(_ to: UnsafeMutableRawPointer, _ count: Int) throws -> Int {
        while true {
            let n = recv(fd, to, count, 0)
            if n >= 0 { return n }
            if errno != EINTR { throw LinkError.system("cannot read") }
        }
    }

    func readMessage() throws -> Message {
        let h = try read(Wire.header)
        let n: UInt32 = h.big(4)
        if n > Wire.maxPayload { throw LinkError("message too big") }
        return Message(h[0], n == 0 ? Data() : try read(Int(n)))
    }
}

func numericHost(_ a: UnsafePointer<sockaddr>) -> String? {
    var name = [CChar](repeating: 0, count: Int(NI_MAXHOST))
    guard getnameinfo(a, socklen_t(a.pointee.sa_len), &name, socklen_t(name.count), nil, 0, NI_NUMERICHOST) == 0 else { return nil }
    return String(cString: name)
}

/// This phone's IPv4 addresses on Wi-Fi, hotspot or cable, not on the mobile network or a VPN.
func localAddresses() -> [String] {
    var list: UnsafeMutablePointer<ifaddrs>?
    guard getifaddrs(&list) == 0 else { return [] }
    defer { freeifaddrs(list) }
    return sequence(first: list, next: { $0?.pointee.ifa_next }).compactMap { $0?.pointee }.compactMap { i in
        let name = String(cString: i.ifa_name)
        guard let a = i.ifa_addr, a.pointee.sa_family == sa_family_t(AF_INET), i.ifa_flags & UInt32(IFF_UP) != 0,
              name.hasPrefix("en") || name.hasPrefix("bridge") else { return nil }
        return numericHost(a)
    }
}

/// Waits for connections on a port of this phone.
final class Listener {
    private let fd: Int32
    let port: Int

    /// `everywhere` also takes connections from the network, not just from the phone itself and the cable.
    init(port: Int, everywhere: Bool = false) throws {
        fd = socket(AF_INET, SOCK_STREAM, 0)
        if fd < 0 { throw LinkError.system("cannot listen") }
        var on: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &on, socklen_t(MemoryLayout<Int32>.size))
        var a = sockaddr_in()
        a.sin_family = sa_family_t(AF_INET)
        a.sin_port = in_port_t(port).bigEndian
        a.sin_addr.s_addr = everywhere ? INADDR_ANY : INADDR_LOOPBACK.bigEndian
        var n = socklen_t(MemoryLayout<sockaddr_in>.size)
        let descriptor = fd
        let ok = withUnsafeMutablePointer(to: &a) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                bind(descriptor, $0, n) == 0 && listen(descriptor, 16) == 0 && getsockname(descriptor, $0, &n) == 0
            }
        }
        self.port = Int(in_port_t(bigEndian: a.sin_port))
        if !ok { throw LinkError.system("cannot listen on port \(port)") } // deinit closes fd
    }

    deinit { Darwin.close(fd) }

    /// The next connection, or nil when there was none for `seconds`.
    func accept(_ seconds: Double, timeout: Double = Socket.deadAfter) throws -> Socket? {
        var p = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
        let ready = poll(&p, 1, Int32(seconds * 1000))
        if ready == 0 || ready < 0 && errno == EINTR { return nil }
        let c = Darwin.accept(fd, nil, nil)
        if c < 0 { throw LinkError.system("cannot accept") }
        return Socket(fd: c, timeout: timeout)
    }
}

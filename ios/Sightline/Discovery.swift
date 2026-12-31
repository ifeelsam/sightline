import Foundation

/// Finds hubs on the network (`_sightline._tcp`). Main thread only.
/// NetService is old, but the newer Network framework does not tell the address,
/// which the app remembers for networks where finding hubs does not work.
final class Discovery: NSObject, NetServiceBrowserDelegate, NetServiceDelegate {
    private let browser = NetServiceBrowser()
    private var services: Set<NetService> = []
    private let onFound: (SavedHub) -> Void

    init(onFound: @escaping (SavedHub) -> Void) {
        self.onFound = onFound
        super.init()
        browser.delegate = self
        browser.searchForServices(ofType: "_sightline._tcp.", inDomain: "local.")
    }

    func stop() {
        browser.stop()
        services.forEach { $0.stop() }
        services = []
    }

    func netServiceBrowser(_ b: NetServiceBrowser, didFind s: NetService, moreComing: Bool) {
        services.insert(s)
        s.delegate = self
        s.resolve(withTimeout: 10)
        s.startMonitoring() // notices a hub that starts again
    }

    func netServiceBrowser(_ b: NetServiceBrowser, didRemove s: NetService, moreComing: Bool) {
        services.remove(s) // the address may still work; the client keeps trying it
    }

    func netService(_ s: NetService, didUpdateTXTRecord data: Data) { s.resolve(withTimeout: 10) }

    func netServiceDidResolveAddress(_ s: NetService) {
        let txt = s.txtRecordData().map(NetService.dictionary(fromTXTRecord:)) ?? [:]
        func text(_ k: String) -> String? { txt[k].map { String(decoding: $0, as: UTF8.self) } }
        let host = (s.addresses ?? []).lazy.compactMap { d in
            d.withUnsafeBytes { onOurNetwork($0.baseAddress!.assumingMemoryBound(to: sockaddr.self)) }
        }.first
        if let id = text("id"), let host { onFound(SavedHub(id: id, name: text("name") ?? s.name, host: host, port: s.port)) }
    }
}

/// The address as text if it is IPv4, which the hub advertises, and on a network
/// this phone is on. A computer may also announce addresses that only exist inside it (Docker).
private func onOurNetwork(_ a: UnsafePointer<sockaddr>) -> String? {
    func ip(_ p: UnsafePointer<sockaddr>) -> UInt32 { p.withMemoryRebound(to: sockaddr_in.self, capacity: 1) { $0.pointee.sin_addr.s_addr } }
    guard a.pointee.sa_family == sa_family_t(AF_INET) else { return nil }
    var list: UnsafeMutablePointer<ifaddrs>?
    guard getifaddrs(&list) == 0 else { return numericHost(a) }
    defer { freeifaddrs(list) }
    for i in sequence(first: list, next: { $0?.pointee.ifa_next }).compactMap({ $0?.pointee }) {
        guard let own = i.ifa_addr, own.pointee.sa_family == sa_family_t(AF_INET), let mask = i.ifa_netmask else { continue }
        if (ip(own) ^ ip(a)) & ip(mask) == 0 { return numericHost(a) }
    }
    return nil
}

import Foundation
import Security
import UIKit

/// The hub to use over Wi-Fi. `id` is empty until an address typed by hand has answered.
struct SavedHub: Codable, Equatable {
    var id, name, host: String
    var port = Wire.port
}

/// What the app remembers. Pairing tokens are in the keychain and never leave this phone.
/// Any value can be set when starting the app for a test: `-cablePort 7711`.
final class Store {
    private let d = UserDefaults.standard

    lazy var deviceID: String = d.string(forKey: "deviceID") ?? {
        let id = UUID().uuidString
        d.set(id, forKey: "deviceID")
        return id
    }()

    var name: String { get { d.string(forKey: "name") ?? UIDevice.current.name } set { d.set(newValue, forKey: "name") } }
    var settings: Data? { get { d.data(forKey: "settings") } set { d.set(newValue, forKey: "settings") } }
    var keepAfterUpload: Bool { get { d.object(forKey: "keepAfterUpload") as? Bool ?? true } set { d.set(newValue, forKey: "keepAfterUpload") } }
    /// Lower the quality of the stream when the phone gets hot.
    var easeWhenHot: Bool { get { d.bool(forKey: "easeWhenHot") } set { d.set(newValue, forKey: "easeWhenHot") } }
    /// Where the app waits for the hub on the cable; the hub expects the default.
    var cablePort: Int { let p = d.integer(forKey: "cablePort"); return p == 0 ? Wire.port : p }

    /// A hub to use instead of looking for one, "host:port": tests must not find somebody's real hub.
    var testHub: SavedHub? {
        guard let p = d.string(forKey: "testHub")?.split(separator: ":"), p.count == 2, let port = Int(p[1]) else { return nil }
        return SavedHub(id: "", name: "", host: String(p[0]), port: port)
    }

    /// Standalone mode: show the picture to browsers without a hub.
    var standalone: Bool { get { d.bool(forKey: "standalone") } set { d.set(newValue, forKey: "standalone") } }
    /// The same port as the hub's web page.
    var webPort: Int { let p = d.integer(forKey: "webPort"); return p == 0 ? 7702 : p }
    /// Unlocks the controls in standalone mode.
    lazy var webPin: String = d.string(forKey: "webPin") ?? {
        let pin = String(format: "%06d", Int.random(in: 0..<1_000_000))
        d.set(pin, forKey: "webPin")
        return pin
    }()
    /// Signs the cookies of browsers that gave the PIN.
    lazy var webSecret: Data = d.data(forKey: "webSecret") ?? {
        let secret = Data((0..<32).map { _ in UInt8.random(in: 0...255) })
        d.set(secret, forKey: "webSecret")
        return secret
    }()

    /// How the phone is held at the start; the simulator cannot be tilted.
    var testHeld: Int { d.integer(forKey: "testHeld") }

    /// Files still to be copied to the hub, see Outbox.
    var outbox: [[String: String]] { get { d.array(forKey: "outbox") as? [[String: String]] ?? [] } set { d.set(newValue, forKey: "outbox") } }

    var hub: SavedHub? {
        get { d.data(forKey: "hub").flatMap { try? JSONDecoder().decode(SavedHub.self, from: $0) } }
        set { d.set(try? JSONEncoder().encode(newValue), forKey: "hub") }
    }

    /// Whether some hub, over USB or Wi-Fi, has this phone as its camera.
    var paired: Bool { get { d.bool(forKey: "paired") } set { d.set(newValue, forKey: "paired") } }

    private func query(_ hub: String) -> [CFString: Any] {
        [kSecClass: kSecClassGenericPassword, kSecAttrService: "dev.ifeelsam.sightline.pairing", kSecAttrAccount: hub]
    }

    func token(_ hub: String) -> String? {
        var out: AnyObject?
        let q = query(hub).merging([kSecReturnData: true]) { $1 }
        return SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess ? (out as? Data).map { String(decoding: $0, as: UTF8.self) } : nil
    }

    func setToken(_ hub: String, _ token: String) {
        SecItemDelete(query(hub) as CFDictionary)
        let item = query(hub).merging([kSecValueData: Data(token.utf8), kSecAttrAccessible: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly]) { $1 }
        let status = SecItemAdd(item as CFDictionary, nil)
        if status != errSecSuccess { NSLog("cannot save the pairing (%d)", status) }
        paired = true
    }
}

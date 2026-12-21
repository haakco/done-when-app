import Foundation

/// Per-device permission state for running a macOS Shortcut from a meeting template.
public enum ShortcutPermissionDecision: String, Codable, Sendable, Equatable {
    case ask
    case allow
    case deny
}

/// Minimal key-value store abstraction for device-local preferences.
public protocol KeyValueStoring: Sendable {
    func string(forKey key: String) -> String?
    func set(_ value: String?, forKey key: String)
    func removeObject(forKey key: String)
}

/// UserDefaults wrapper for production device-local shortcut permissions.
public final class UserDefaultsKeyValueStore: KeyValueStoring, @unchecked Sendable {
    private let defaults: UserDefaults

    public init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
    }

    public func string(forKey key: String) -> String? {
        defaults.string(forKey: key)
    }

    public func set(_ value: String?, forKey key: String) {
        defaults.set(value, forKey: key)
    }

    public func removeObject(forKey key: String) {
        defaults.removeObject(forKey: key)
    }
}

/// Thread-safe in-memory key-value store for unit tests.
public final class InMemoryKeyValueStore: KeyValueStoring, @unchecked Sendable {
    private let lock = NSLock()
    private var values: [String: String] = [:]

    public init() {}

    public func string(forKey key: String) -> String? {
        lock.lock()
        defer { lock.unlock() }
        return values[key]
    }

    public func set(_ value: String?, forKey key: String) {
        lock.lock()
        defer { lock.unlock() }
        if let value {
            values[key] = value
        } else {
            values.removeValue(forKey: key)
        }
    }

    public func removeObject(forKey key: String) {
        lock.lock()
        defer { lock.unlock() }
        values.removeValue(forKey: key)
    }
}

/// Device-local permission store for template-declared macOS Shortcuts.
/// Never synced across devices; unknown shortcuts always default to `.ask`.
public final class ShortcutPermissionStore: Sendable {
    public static let storageKey = "shortcutPermissions"
    private let store: any KeyValueStoring
    private let lock = NSLock()

    public init(store: any KeyValueStoring = UserDefaultsKeyValueStore()) {
        self.store = store
    }

    public func decision(for shortcutName: String) -> ShortcutPermissionDecision {
        let key = normalize(shortcutName)
        guard !key.isEmpty else { return .deny }
        lock.lock()
        defer { lock.unlock() }
        return loadMap()[key] ?? .ask
    }

    public func setDecision(_ decision: ShortcutPermissionDecision, for shortcutName: String) {
        let key = normalize(shortcutName)
        guard !key.isEmpty else { return }
        lock.lock()
        defer { lock.unlock() }
        var map = loadMap()
        if decision == .ask {
            map.removeValue(forKey: key)
        } else {
            map[key] = decision
        }
        saveMap(map)
    }

    public func shouldRunImmediately(shortcutName: String) -> Bool {
        decision(for: shortcutName) == .allow
    }

    public func isDenied(shortcutName: String) -> Bool {
        decision(for: shortcutName) == .deny
    }

    public func allDecisions() -> [String: ShortcutPermissionDecision] {
        lock.lock()
        defer { lock.unlock() }
        return loadMap()
    }

    public func resetAll() {
        lock.lock()
        defer { lock.unlock() }
        store.removeObject(forKey: Self.storageKey)
    }

    private func normalize(_ name: String) -> String {
        name.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private func loadMap() -> [String: ShortcutPermissionDecision] {
        guard let raw = store.string(forKey: Self.storageKey),
            let data = raw.data(using: .utf8),
            let decoded = try? JSONDecoder().decode([String: ShortcutPermissionDecision].self, from: data)
        else { return [:] }
        return decoded
    }

    private func saveMap(_ map: [String: ShortcutPermissionDecision]) {
        if map.isEmpty {
            store.removeObject(forKey: Self.storageKey)
            return
        }
        guard let data = try? JSONEncoder().encode(map),
            let json = String(data: data, encoding: .utf8)
        else { return }
        store.set(json, forKey: Self.storageKey)
    }
}

import Foundation
import Security

/// Abstraction for persisting OAuth tokens securely on device.
public protocol TokenStore: Sendable {
    func load() throws -> AuthTokens?
    func save(_ tokens: AuthTokens) throws
    func clear() throws
}

/// Thread-safe in-memory token store for unit tests.
public final class InMemoryTokenStore: TokenStore, @unchecked Sendable {
    private let lock = NSLock()
    private var stored: AuthTokens?

    public init(initialTokens: AuthTokens? = nil) {
        self.stored = initialTokens
    }

    public func load() throws -> AuthTokens? {
        lock.lock()
        defer { lock.unlock() }
        return stored
    }

    public func save(_ tokens: AuthTokens) throws {
        lock.lock()
        defer { lock.unlock() }
        stored = tokens
    }

    public func clear() throws {
        lock.lock()
        defer { lock.unlock() }
        stored = nil
    }
}

/// Keychain-backed token storage using Security.framework generic passwords.
public final class KeychainTokenStore: TokenStore, Sendable {
    public let service: String
    public let account: String

    public init(
        service: String = "co.uk.brandtraction.meeting-hud.auth",
        account: String = "done-when-oauth-tokens"
    ) {
        self.service = service
        self.account = account
    }

    public func load() throws -> AuthTokens? {
        var query = baseQuery()
        query[kSecReturnData as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne

        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        if status == errSecItemNotFound { return nil }
        guard status == errSecSuccess else {
            throw AuthError.keychainFailure(status: status)
        }
        guard let data = item as? Data else {
            throw AuthError.invalidResponse
        }
        return try JSONDecoder().decode(AuthTokens.self, from: data)
    }

    public func save(_ tokens: AuthTokens) throws {
        let data = try JSONEncoder().encode(tokens)
        let query = baseQuery()
        let attributes: [String: Any] = [
            kSecValueData as String: data,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
        ]
        let updateStatus = SecItemUpdate(query as CFDictionary, attributes as CFDictionary)
        if updateStatus == errSecSuccess { return }
        if updateStatus != errSecItemNotFound {
            throw AuthError.keychainFailure(status: updateStatus)
        }
        var addQuery = query
        for (key, value) in attributes { addQuery[key] = value }
        let addStatus = SecItemAdd(addQuery as CFDictionary, nil)
        guard addStatus == errSecSuccess else {
            throw AuthError.keychainFailure(status: addStatus)
        }
    }

    public func clear() throws {
        let status = SecItemDelete(baseQuery() as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw AuthError.keychainFailure(status: status)
        }
    }

    private func baseQuery() -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
    }
}

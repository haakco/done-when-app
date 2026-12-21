import CryptoKit
import Foundation
import Security

/// OAuth 2.0 + PKCE configuration for Done When authentication.
public struct AuthConfiguration: Sendable, Equatable {
    public let issuerURL: URL
    public let apiBaseURL: URL
    public let clientId: String
    public let redirectURI: URL
    public let scopes: [String]
    public let authorizationEndpoint: URL
    public let tokenEndpoint: URL

    public init(
        issuerURL: URL,
        apiBaseURL: URL,
        clientId: String,
        redirectURI: URL = URL(string: "donewhen://callback")!,
        scopes: [String] = ["openid", "profile", "offline_access"],
        authorizationEndpoint: URL? = nil,
        tokenEndpoint: URL? = nil
    ) {
        self.issuerURL = issuerURL
        self.apiBaseURL = apiBaseURL
        self.clientId = clientId
        self.redirectURI = redirectURI
        self.scopes = scopes
        self.authorizationEndpoint = authorizationEndpoint ?? issuerURL.appending(path: "oauth2/auth")
        self.tokenEndpoint = tokenEndpoint ?? issuerURL.appending(path: "oauth2/token")
    }

    public static var `default`: AuthConfiguration {
        let issuer = URL(string: "https://auth.donewhen.app")!
        let api = URL(string: "https://api.donewhen.app")!
        return AuthConfiguration(
            issuerURL: issuer,
            apiBaseURL: api,
            clientId: "done-when-macos"
        )
    }
}

/// Persisted OAuth token bundle.
public struct AuthTokens: Codable, Sendable, Equatable {
    public let accessToken: String
    public let refreshToken: String?
    public let idToken: String?
    public let tokenType: String
    public let expiresAt: Date?

    public init(
        accessToken: String,
        refreshToken: String? = nil,
        idToken: String? = nil,
        tokenType: String = "Bearer",
        expiresAt: Date? = nil
    ) {
        self.accessToken = accessToken
        self.refreshToken = refreshToken
        self.idToken = idToken
        self.tokenType = tokenType
        self.expiresAt = expiresAt
    }

    /// True when the token has expired or is within `leeway` seconds of expiring.
    public func isExpired(at now: Date, leeway: TimeInterval = 30) -> Bool {
        guard let expiresAt else { return false }
        return now.addingTimeInterval(leeway) >= expiresAt
    }
}

/// User-visible authentication status.
public enum AuthState: Sendable, Equatable {
    case signedOut
    case signedIn(expiresAt: Date?)
    case sessionExpired

    public var isSignedIn: Bool {
        if case .signedIn = self { return true }
        return false
    }
}

/// Typed errors raised during OAuth sign-in, callback validation, or token refresh.
public enum AuthError: Error, Sendable, Equatable, CustomStringConvertible {
    case invalidCallback(String)
    case oauthError(code: String, description: String?)
    case stateMismatch
    case missingAuthorizationCode
    case tokenExchangeFailed(statusCode: Int, message: String)
    case tokenRefreshFailed(statusCode: Int, message: String)
    case sessionExpired
    case keychainFailure(status: Int32)
    case randomGenerationFailed(status: Int32)
    case cancelled
    case invalidResponse
    case networkError(String)

    public var description: String {
        switch self {
        case .invalidCallback(let reason): "Invalid sign-in callback: \(reason)"
        case .oauthError(let code, let detail):
            if let detail, !detail.isEmpty { "\(code): \(detail)" } else { code }
        case .stateMismatch: "Sign-in state did not match. Please try again."
        case .missingAuthorizationCode: "Sign-in callback did not include an authorization code."
        case .tokenExchangeFailed(let status, let message): "Token exchange failed (\(status)): \(message)"
        case .tokenRefreshFailed(let status, let message): "Token refresh failed (\(status)): \(message)"
        case .sessionExpired: "Your session expired. Sign in again to resume syncing."
        case .keychainFailure(let status): "Keychain error (\(status))."
        case .randomGenerationFailed(let status): "Could not generate secure random bytes (\(status))."
        case .cancelled: "Sign-in was cancelled."
        case .invalidResponse: "Authentication server returned an invalid response."
        case .networkError(let message): "Network error during authentication: \(message)"
        }
    }
}

/// PKCE (RFC 7636) S256 verifier and challenge pair.
public struct PKCEChallenge: Sendable, Equatable {
    public let verifier: String
    public let challenge: String
    public let method: String

    public init(verifier: String) {
        self.verifier = verifier
        self.challenge = Self.challenge(for: verifier)
        self.method = "S256"
    }

    public static func generate() throws -> PKCEChallenge {
        var bytes = [UInt8](repeating: 0, count: 32)
        let status = SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes)
        guard status == errSecSuccess else {
            throw AuthError.randomGenerationFailed(status: status)
        }
        return PKCEChallenge(verifier: base64URLEncode(Data(bytes)))
    }

    public static func challenge(for verifier: String) -> String {
        let digest = SHA256.hash(data: Data(verifier.utf8))
        return base64URLEncode(Data(digest))
    }

    public static func generateState() throws -> String {
        var bytes = [UInt8](repeating: 0, count: 24)
        let status = SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes)
        guard status == errSecSuccess else {
            throw AuthError.randomGenerationFailed(status: status)
        }
        return base64URLEncode(Data(bytes))
    }

    static func base64URLEncode(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }
}

/// URL construction and callback parsing for OAuth 2.0 Authorization Code + PKCE.
public enum OAuthURLBuilder {
    private static let unreserved = CharacterSet(
        charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"
    )

    public static func authorizationURL(
        configuration: AuthConfiguration,
        state: String,
        pkce: PKCEChallenge
    ) throws -> URL {
        guard var components = URLComponents(url: configuration.authorizationEndpoint, resolvingAgainstBaseURL: false)
        else {
            throw AuthError.invalidCallback("Invalid authorization endpoint URL")
        }
        var items: [URLQueryItem] = [
            URLQueryItem(name: "response_type", value: "code"),
            URLQueryItem(name: "client_id", value: configuration.clientId),
            URLQueryItem(name: "redirect_uri", value: configuration.redirectURI.absoluteString),
            URLQueryItem(name: "state", value: state),
            URLQueryItem(name: "code_challenge", value: pkce.challenge),
            URLQueryItem(name: "code_challenge_method", value: pkce.method),
        ]
        if !configuration.scopes.isEmpty {
            items.append(URLQueryItem(name: "scope", value: configuration.scopes.joined(separator: " ")))
        }
        components.percentEncodedQuery = encodeFormItems(items.map { ($0.name, $0.value ?? "") })
        guard let url = components.url else {
            throw AuthError.invalidCallback("Could not build authorization URL")
        }
        return url
    }

    public static func parseCallbackURL(
        _ url: URL,
        expectedRedirectURI: URL,
        expectedState: String
    ) throws -> String {
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false) else {
            throw AuthError.invalidCallback("Malformed callback URL")
        }
        guard url.scheme?.lowercased() == expectedRedirectURI.scheme?.lowercased() else {
            throw AuthError.invalidCallback("Unexpected URL scheme")
        }
        if let expectedHost = expectedRedirectURI.host, !expectedHost.isEmpty {
            guard url.host?.lowercased() == expectedHost.lowercased() else {
                throw AuthError.invalidCallback("Unexpected callback host")
            }
        }
        let expectedPath = expectedRedirectURI.path
        if !expectedPath.isEmpty && expectedPath != "/" {
            guard url.path == expectedPath else {
                throw AuthError.invalidCallback("Unexpected callback path")
            }
        }
        let queryItems = components.queryItems ?? []
        if let errorCode = queryItems.first(where: { $0.name == "error" })?.value {
            let description = queryItems.first(where: { $0.name == "error_description" })?.value
            throw AuthError.oauthError(code: errorCode, description: description)
        }
        let returnedState = queryItems.first(where: { $0.name == "state" })?.value
        guard returnedState == expectedState else {
            throw AuthError.stateMismatch
        }
        guard let code = queryItems.first(where: { $0.name == "code" })?.value, !code.isEmpty else {
            throw AuthError.missingAuthorizationCode
        }
        return code
    }

    public static func tokenRequestBody(
        code: String,
        configuration: AuthConfiguration,
        pkce: PKCEChallenge
    ) -> Data {
        let pairs: [(String, String)] = [
            ("grant_type", "authorization_code"),
            ("client_id", configuration.clientId),
            ("code", code),
            ("redirect_uri", configuration.redirectURI.absoluteString),
            ("code_verifier", pkce.verifier),
        ]
        return Data(encodeFormItems(pairs).utf8)
    }

    public static func refreshRequestBody(
        refreshToken: String,
        configuration: AuthConfiguration
    ) -> Data {
        let pairs: [(String, String)] = [
            ("grant_type", "refresh_token"),
            ("client_id", configuration.clientId),
            ("refresh_token", refreshToken),
        ]
        return Data(encodeFormItems(pairs).utf8)
    }

    private static func encodeFormItems(_ items: [(String, String)]) -> String {
        items.map { key, value in
            "\(encodeComponent(key))=\(encodeComponent(value))"
        }.joined(separator: "&")
    }

    private static func encodeComponent(_ value: String) -> String {
        value.addingPercentEncoding(withAllowedCharacters: unreserved) ?? value
    }
}

import Foundation

/// Abstracts interactive OAuth browser authentication (ASWebAuthenticationSession on macOS).
public protocol WebAuthenticationSessionPerforming: Sendable {
    func authenticate(url: URL, callbackURLScheme: String) async throws -> URL
}

private struct TokenEndpointResponseDTO: Decodable {
    let accessToken: String
    let refreshToken: String?
    let idToken: String?
    let tokenType: String?
    let expiresIn: Double?

    enum CodingKeys: String, CodingKey {
        case accessToken = "access_token"
        case refreshToken = "refresh_token"
        case idToken = "id_token"
        case tokenType = "token_type"
        case expiresIn = "expires_in"
    }
}

private struct TokenErrorResponseDTO: Decodable {
    let error: String?
    let errorDescription: String?

    enum CodingKeys: String, CodingKey {
        case error
        case errorDescription = "error_description"
    }
}

/// Manages OAuth 2.0 Authorization Code + PKCE sign-in, token persistence,
/// refresh, and revocation without touching local SQLite meeting data.
public actor AuthSessionManager {
    public nonisolated let configuration: AuthConfiguration
    private let tokenStore: any TokenStore
    private let session: URLSession
    private let clock: @Sendable () -> Date
    private var state: AuthState

    public init(
        configuration: AuthConfiguration = .default,
        tokenStore: any TokenStore = KeychainTokenStore(),
        session: URLSession = .shared,
        clock: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.configuration = configuration
        self.tokenStore = tokenStore
        self.session = session
        self.clock = clock
        if let tokens = try? tokenStore.load() {
            self.state = .signedIn(expiresAt: tokens.expiresAt)
        } else {
            self.state = .signedOut
        }
    }

    public func currentState() -> AuthState {
        state
    }

    public func currentTokens() throws -> AuthTokens? {
        try tokenStore.load()
    }

    public func signIn(using authenticator: any WebAuthenticationSessionPerforming) async throws -> AuthTokens {
        let pkce = try PKCEChallenge.generate()
        let oauthState = try PKCEChallenge.generateState()
        let authURL = try OAuthURLBuilder.authorizationURL(
            configuration: configuration,
            state: oauthState,
            pkce: pkce
        )
        let scheme = configuration.redirectURI.scheme ?? "donewhen"
        let callbackURL = try await authenticator.authenticate(url: authURL, callbackURLScheme: scheme)
        let code = try OAuthURLBuilder.parseCallbackURL(
            callbackURL,
            expectedRedirectURI: configuration.redirectURI,
            expectedState: oauthState
        )
        return try await exchangeCode(code, pkce: pkce)
    }

    public func exchangeCode(_ code: String, pkce: PKCEChallenge) async throws -> AuthTokens {
        let body = OAuthURLBuilder.tokenRequestBody(code: code, configuration: configuration, pkce: pkce)
        let tokens = try await postTokenRequest(body: body, isRefresh: false, previousRefreshToken: nil)
        try tokenStore.save(tokens)
        state = .signedIn(expiresAt: tokens.expiresAt)
        return tokens
    }

    public func validAccessToken() async throws -> String {
        guard let existing = try tokenStore.load() else {
            state = .signedOut
            throw AuthError.sessionExpired
        }
        let now = clock()
        if !existing.isExpired(at: now) {
            state = .signedIn(expiresAt: existing.expiresAt)
            return existing.accessToken
        }
        guard let refreshToken = existing.refreshToken, !refreshToken.isEmpty else {
            _ = try? handleUnauthorized(markExpired: true)
            throw AuthError.sessionExpired
        }
        let refreshed = try await refreshTokens(using: refreshToken)
        return refreshed.accessToken
    }

    public func refreshTokens(using refreshToken: String) async throws -> AuthTokens {
        let body = OAuthURLBuilder.refreshRequestBody(refreshToken: refreshToken, configuration: configuration)
        do {
            let tokens = try await postTokenRequest(body: body, isRefresh: true, previousRefreshToken: refreshToken)
            try tokenStore.save(tokens)
            state = .signedIn(expiresAt: tokens.expiresAt)
            return tokens
        } catch let error as AuthError {
            if case .tokenRefreshFailed(let statusCode, _) = error, statusCode == 400 || statusCode == 401 {
                _ = try? handleUnauthorized(markExpired: true)
                throw AuthError.sessionExpired
            }
            throw error
        }
    }

    /// Clear tokens on 401 or revoked session without deleting local SQLite data.
    @discardableResult
    public func handleUnauthorized(markExpired: Bool = true) throws -> AuthState {
        try tokenStore.clear()
        state = markExpired ? .sessionExpired : .signedOut
        return state
    }

    /// Explicitly sign out and clear stored credentials without touching local data.
    @discardableResult
    public func signOut() throws -> AuthState {
        try tokenStore.clear()
        state = .signedOut
        return state
    }

    private func postTokenRequest(
        body: Data,
        isRefresh: Bool,
        previousRefreshToken: String?
    ) async throws -> AuthTokens {
        var request = URLRequest(url: configuration.tokenEndpoint)
        request.httpMethod = "POST"
        request.setValue("application/x-www-form-urlencoded", forHTTPHeaderField: "Content-Type")
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        request.httpBody = body

        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: request)
        } catch {
            throw AuthError.networkError(error.localizedDescription)
        }
        guard let http = response as? HTTPURLResponse else {
            throw AuthError.invalidResponse
        }
        guard (200..<300).contains(http.statusCode) else {
            let decoded = try? JSONDecoder().decode(TokenErrorResponseDTO.self, from: data)
            let message =
                decoded?.errorDescription ?? decoded?.error ?? String(data: data, encoding: .utf8) ?? "Unknown error"
            throw isRefresh
                ? AuthError.tokenRefreshFailed(statusCode: http.statusCode, message: message)
                : AuthError.tokenExchangeFailed(statusCode: http.statusCode, message: message)
        }
        let dto = try JSONDecoder().decode(TokenEndpointResponseDTO.self, from: data)
        let expiresAt = dto.expiresIn.map { clock().addingTimeInterval($0) }
        return AuthTokens(
            accessToken: dto.accessToken,
            refreshToken: dto.refreshToken ?? previousRefreshToken,
            idToken: dto.idToken,
            tokenType: dto.tokenType ?? "Bearer",
            expiresAt: expiresAt
        )
    }
}

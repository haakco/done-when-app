import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("OAuth 2.0 + PKCE authentication")
struct AuthTests {
    @Test func pkceMatchesRFC7636S256Vector() {
        let verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
        let challenge = PKCEChallenge.challenge(for: verifier)
        #expect(challenge == "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM")

        let generated = try? PKCEChallenge.generate()
        #expect(generated != nil)
        #expect(generated?.method == "S256")
        #expect(generated?.verifier.isEmpty == false)
        #expect(generated?.challenge == generated.map { PKCEChallenge.challenge(for: $0.verifier) })
    }

    @Test func authorizationURLIncludesPKCEAndValidatesCallback() throws {
        let config = AuthConfiguration(
            issuerURL: URL(string: "https://auth.example.test")!,
            apiBaseURL: URL(string: "https://api.example.test")!,
            clientId: "done-when-macos",
            redirectURI: URL(string: "donewhen://callback")!,
            scopes: ["openid", "offline_access"]
        )
        let pkce = PKCEChallenge(verifier: "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")
        let url = try OAuthURLBuilder.authorizationURL(configuration: config, state: "state+1", pkce: pkce)
        let items = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []
        func value(_ name: String) -> String? { items.first { $0.name == name }?.value }

        #expect(url.path == "/oauth2/auth")
        #expect(value("response_type") == "code")
        #expect(value("client_id") == "done-when-macos")
        #expect(value("redirect_uri") == "donewhen://callback")
        #expect(value("state") == "state+1")
        #expect(value("code_challenge") == "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM")
        #expect(value("code_challenge_method") == "S256")
        #expect(value("scope") == "openid offline_access")
        #expect(url.absoluteString.contains("state=state%2B1"))

        let goodCallback = URL(string: "donewhen://callback?code=abc123&state=state%2B1")!
        #expect(
            try OAuthURLBuilder.parseCallbackURL(
                goodCallback,
                expectedRedirectURI: config.redirectURI,
                expectedState: "state+1"
            ) == "abc123"
        )

        let wrongState = URL(string: "donewhen://callback?code=abc123&state=other")!
        #expect(throws: AuthError.stateMismatch) {
            try OAuthURLBuilder.parseCallbackURL(
                wrongState,
                expectedRedirectURI: config.redirectURI,
                expectedState: "state+1"
            )
        }

        let errorCallback = URL(string: "donewhen://callback?error=access_denied&error_description=Nope")!
        #expect(throws: AuthError.oauthError(code: "access_denied", description: "Nope")) {
            try OAuthURLBuilder.parseCallbackURL(
                errorCallback,
                expectedRedirectURI: config.redirectURI,
                expectedState: "state+1"
            )
        }
    }

    @Test func tokenPersistenceAndRefreshWorkWithTokenStore() async throws {
        let host = "auth-refresh-\(UUID().uuidString.lowercased()).donewhen.invalid"
        defer { FakeServerURLProtocol.removeHandler(host: host) }

        let session = FakeServerURLProtocol.makeSession(host: host) { request, body in
            let form = String(data: body ?? Data(), encoding: .utf8) ?? ""
            #expect(request.httpMethod == "POST")
            #expect(form.contains("grant_type=refresh_token"))
            #expect(form.contains("refresh_token=old-refresh"))
            return FakeServerURLProtocol.jsonResponse(
                url: request.url!,
                body: """
                    {"access_token":"fresh-access","refresh_token":"new-refresh","token_type":"Bearer","expires_in":3600}
                    """
            )
        }

        let base = URL(string: "https://\(host)")!
        let config = AuthConfiguration(issuerURL: base, apiBaseURL: base, clientId: "done-when-macos")
        let tokenStore = InMemoryTokenStore(
            initialTokens: AuthTokens(
                accessToken: "expired-access",
                refreshToken: "old-refresh",
                expiresAt: Date(timeIntervalSince1970: 1_800_000_000 - 10)
            )
        )
        let manager = AuthSessionManager(
            configuration: config,
            tokenStore: tokenStore,
            session: session,
            clock: { Date(timeIntervalSince1970: 1_800_000_000) }
        )

        let token = try await manager.validAccessToken()
        #expect(token == "fresh-access")
        #expect(try tokenStore.load()?.refreshToken == "new-refresh")
        let signedInState = await manager.currentState()
        #expect(signedInState.isSignedIn)
    }

    @MainActor
    @Test func unauthorizedClearsTokensWithoutLosingLocalSQLiteData() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let workspace = Workspace(root: root)
        try workspace.ensureDirectories()
        try """
        title: Weekly
        durationMinutes: 30
        sections:
          - slug: s
            title: Section
            todos:
              - slug: a
                title: First
        """.write(to: workspace.templateURL("weekly"), atomically: true, encoding: .utf8)

        let store = MeetingStore(clock: { Date(timeIntervalSince1970: 1_800_000_000) })
        store.initialize(workspace: workspace)
        store.startNewRun(templateId: "weekly")
        let localRunId = try #require(store.run?.id)
        store.upsertNote(path: "s/a", body: "Preserve me locally")

        let host = "auth-401-\(UUID().uuidString.lowercased()).donewhen.invalid"
        defer { FakeServerURLProtocol.removeHandler(host: host) }
        let session = FakeServerURLProtocol.makeSession(host: host) { request, _ in
            FakeServerURLProtocol.jsonResponse(
                url: request.url!,
                statusCode: 401,
                body: #"{"error":"unauthorized","message":"token revoked"}"#
            )
        }

        let base = URL(string: "https://\(host)")!
        let config = AuthConfiguration(issuerURL: base, apiBaseURL: base, clientId: "done-when-macos")
        let tokenStore = InMemoryTokenStore(
            initialTokens: AuthTokens(
                accessToken: "revoked-token",
                refreshToken: "revoked-refresh",
                expiresAt: Date(timeIntervalSince1970: 1_800_003_600)
            )
        )
        let manager = AuthSessionManager(
            configuration: config,
            tokenStore: tokenStore,
            session: session,
            clock: { Date(timeIntervalSince1970: 1_800_000_000) }
        )
        let apiClient = DoneWhenAPIClient(
            baseURL: base,
            session: session,
            tokenProvider: { try await manager.validAccessToken() },
            onUnauthorized: { _ = try? await manager.handleUnauthorized(markExpired: true) }
        )
        let repository = try #require(store.repository)
        let engine = SyncEngine(repository: repository, apiClient: apiClient)

        let state = await engine.syncNow()
        let pendingCount = try repository.syncOutboxPendingCount()
        #expect(state == .signedOut(pendingCount: pendingCount))
        #expect(try tokenStore.load() == nil)
        let finalAuthState = await manager.currentState()
        #expect(finalAuthState == .sessionExpired)

        // Local SQLite meeting and note remain intact.
        #expect(try repository.run(id: localRunId)?.id == localRunId)
        #expect(try repository.notes(runId: localRunId).first?.body == "Preserve me locally")
    }
}

import Foundation
import MeetingHUDCore
import Observation

/// Coordinates authentication, background sync, and device-local shortcut
/// permissions for the macOS app without blocking local SQLite writes.
@MainActor
@Observable
final class AppSessionController {
    private(set) var authState: AuthState = .signedOut
    private(set) var isSigningIn = false
    private(set) var authError: String?
    private(set) var syncState: SyncState = .idle
    private(set) var serverTimeOffset: TimeInterval = 0

    let shortcutPermissions: ShortcutPermissionStore
    @ObservationIgnored private let authManager: AuthSessionManager
    @ObservationIgnored private let authenticator: SystemWebAuthenticationSession
    @ObservationIgnored private var syncEngine: SyncEngine?
    @ObservationIgnored private var syncTask: Task<Void, Never>?
    @ObservationIgnored private weak var boundStore: MeetingStore?

    init(
        configuration: AuthConfiguration = .default,
        tokenStore: any TokenStore = KeychainTokenStore(),
        shortcutPermissions: ShortcutPermissionStore = ShortcutPermissionStore()
    ) {
        self.shortcutPermissions = shortcutPermissions
        self.authManager = AuthSessionManager(configuration: configuration, tokenStore: tokenStore)
        self.authenticator = SystemWebAuthenticationSession()
    }

    func bootstrap(store: MeetingStore) {
        boundStore = store
        if store.status == .idle {
            store.initialize(workspace: Workspace.applicationSupport())
        }
        store.onLocalMutation = { [weak self] in
            self?.scheduleSync()
        }
        if let repository = store.repository {
            configureSyncEngine(repository: repository, store: store)
        }
        Task { [weak self] in
            guard let self else { return }
            let state = await self.authManager.currentState()
            self.authState = state
            if state.isSignedIn {
                await self.syncNow()
            } else {
                let pending = (try? store.repository?.syncOutboxPendingCount()) ?? 0
                self.syncState = .signedOut(pendingCount: pending)
            }
        }
    }

    func signIn() {
        guard !isSigningIn else { return }
        isSigningIn = true
        authError = nil
        Task { [weak self] in
            guard let self else { return }
            defer { self.isSigningIn = false }
            do {
                let tokens = try await self.authManager.signIn(using: self.authenticator)
                self.authState = .signedIn(expiresAt: tokens.expiresAt)
                await self.syncNow()
            } catch AuthError.cancelled {
                self.authError = nil
            } catch {
                self.authError = String(describing: error)
            }
        }
    }

    func signOut() {
        syncTask?.cancel()
        syncTask = nil
        Task { [weak self] in
            guard let self else { return }
            self.authState = (try? await self.authManager.signOut()) ?? .signedOut
            self.authError = nil
            let pending = (try? self.boundStore?.repository?.syncOutboxPendingCount()) ?? 0
            self.syncState = .signedOut(pendingCount: pending)
        }
    }

    func scheduleSync() {
        guard authState.isSignedIn else {
            let pending = (try? boundStore?.repository?.syncOutboxPendingCount()) ?? 0
            syncState = .signedOut(pendingCount: pending)
            return
        }
        syncTask?.cancel()
        syncTask = Task { [weak self] in
            try? await Task.sleep(for: .milliseconds(300))
            guard !Task.isCancelled else { return }
            await self?.syncNow()
        }
    }

    func syncNow() async {
        guard authState.isSignedIn else { return }
        if syncEngine == nil, let store = boundStore, let repository = store.repository {
            configureSyncEngine(repository: repository, store: store)
        }
        guard let syncEngine else { return }
        _ = await syncEngine.syncNow()
    }

    private func configureSyncEngine(repository: Repository, store: MeetingStore) {
        let authManager = self.authManager
        let apiClient = DoneWhenAPIClient(
            baseURL: authManager.configuration.apiBaseURL,
            tokenProvider: {
                try await authManager.validAccessToken()
            },
            onUnauthorized: { [weak self] in
                _ = try? await authManager.handleUnauthorized(markExpired: true)
                await MainActor.run {
                    guard let self else { return }
                    self.authState = .sessionExpired
                    let pending = (try? self.boundStore?.repository?.syncOutboxPendingCount()) ?? 0
                    self.syncState = .signedOut(pendingCount: pending)
                }
            }
        )
        self.syncEngine = SyncEngine(
            repository: repository,
            apiClient: apiClient,
            onStatusChange: { [weak self] state, offset in
                Task { @MainActor in
                    self?.syncState = state
                    self?.serverTimeOffset = offset
                }
            },
            onRemoteChange: { [weak store] in
                Task { @MainActor in
                    store?.reloadFromRepository()
                }
            }
        )
    }
}

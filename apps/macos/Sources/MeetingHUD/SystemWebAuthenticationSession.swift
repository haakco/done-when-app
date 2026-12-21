import AppKit
import AuthenticationServices
import Foundation
import MeetingHUDCore

/// Runs OAuth 2.0 browser sign-in via `ASWebAuthenticationSession`.
@MainActor
final class SystemWebAuthenticationSession: WebAuthenticationSessionPerforming {
    private var activeSession: ASWebAuthenticationSession?
    private var contextProvider: PresentationContextProvider?

    nonisolated init() {}

    func authenticate(url: URL, callbackURLScheme: String) async throws -> URL {
        try await withCheckedThrowingContinuation { continuation in
            let provider = PresentationContextProvider()
            let session = ASWebAuthenticationSession(
                url: url,
                callbackURLScheme: callbackURLScheme
            ) { [weak self] callbackURL, error in
                Task { @MainActor in
                    self?.activeSession = nil
                    self?.contextProvider = nil
                    if let error {
                        if let authError = error as? ASWebAuthenticationSessionError,
                            authError.code == .canceledLogin
                        {
                            continuation.resume(throwing: AuthError.cancelled)
                        } else {
                            continuation.resume(throwing: AuthError.networkError(error.localizedDescription))
                        }
                        return
                    }
                    guard let callbackURL else {
                        continuation.resume(throwing: AuthError.invalidCallback("Missing callback URL"))
                        return
                    }
                    continuation.resume(returning: callbackURL)
                }
            }
            session.presentationContextProvider = provider
            session.prefersEphemeralWebBrowserSession = false
            self.contextProvider = provider
            self.activeSession = session
            if !session.start() {
                self.activeSession = nil
                self.contextProvider = nil
                continuation.resume(throwing: AuthError.invalidCallback("Could not start authentication session"))
            }
        }
    }
}

@MainActor
private final class PresentationContextProvider: NSObject, ASWebAuthenticationPresentationContextProviding {
    func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor {
        NSApplication.shared.keyWindow
            ?? NSApplication.shared.windows.first(where: \.isVisible)
            ?? NSWindow()
    }
}

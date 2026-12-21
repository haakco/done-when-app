import MeetingHUDCore
import SwiftUI

struct SignedOutView: View {
    let authState: AuthState
    let isSigningIn: Bool
    let errorMessage: String?
    let onSignIn: () -> Void

    var body: some View {
        VStack(spacing: 14) {
            ContentUnavailableView {
                Label("Done When", systemImage: "calendar.badge.clock")
            } description: {
                Text(descriptionText)
                    .multilineTextAlignment(.center)
            } actions: {
                Button(isSigningIn ? "Signing in…" : "Sign in to Done When", action: onSignIn)
                    .buttonStyle(.borderedProminent)
                    .disabled(isSigningIn)
            }

            if let errorMessage, !errorMessage.isEmpty {
                Text(errorMessage)
                    .font(.caption)
                    .foregroundStyle(.red)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: 360)
            }
        }
        .padding(32)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private var descriptionText: String {
        switch authState {
        case .sessionExpired:
            "Your session expired or was revoked. Your local meetings are safe. Sign in to resume syncing."
        case .signedOut, .signedIn:
            "Sign in to sync your meeting types and runs across devices."
        }
    }
}

struct SyncStatusLabel: View {
    let state: SyncState
    var compact: Bool = false

    var body: some View {
        HStack(spacing: 4) {
            Circle()
                .fill(dotColor)
                .frame(width: 5, height: 5)
            Text(state.summaryText)
                .font(compact ? HUD.mono(10) : .caption)
                .foregroundStyle(compact ? HUD.muted : .secondary)
                .lineLimit(1)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel("Sync status: \(state.summaryText)")
    }

    private var dotColor: Color {
        switch state {
        case .synced: HUD.success
        case .syncing: HUD.accent
        case .offline: HUD.amber
        case .failed: HUD.danger
        case .idle, .signedOut: HUD.muted
        }
    }
}

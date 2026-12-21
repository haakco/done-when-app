import AppKit
import MeetingHUDCore
import SwiftUI

/// Entry point. `--snapshot <path>` renders the HUD to a PNG and exits, which
/// is how the layout gets checked without a human at the screen.
@main
enum Main {
    @MainActor
    static func main() {
        let arguments = CommandLine.arguments
        if let flag = arguments.firstIndex(of: "--snapshot"), flag + 1 < arguments.count {
            Snapshot.render(to: URL(filePath: arguments[flag + 1]))
            return
        }
        MeetingHUDApp.main()
    }
}

struct MeetingHUDApp: App {
    @State private var store = MeetingStore()
    @State private var controller = HUDWindowController()
    @State private var session = AppSessionController()

    var body: some Scene {
        Window("Meetings", id: "meetings") {
            Group {
                if session.authState.isSignedIn {
                    MeetingLibrary()
                } else {
                    SignedOutView(
                        authState: session.authState,
                        isSigningIn: session.isSigningIn,
                        errorMessage: session.authError,
                        onSignIn: { session.signIn() }
                    )
                }
            }
            .environment(store)
            .environment(session)
            .onAppear {
                if store.status == .idle { session.bootstrap(store: store) }
            }
        }
        .defaultSize(width: 900, height: 640)
        .commands {
            CommandGroup(replacing: .newItem) {
                if session.authState.isSignedIn {
                    Button("Sync Now") {
                        Task { await session.syncNow() }
                    }
                    .keyboardShortcut("r", modifiers: [.command, .shift])

                    Button("Sign Out") {
                        session.signOut()
                    }
                } else {
                    Button("Sign in to Done When") {
                        session.signIn()
                    }
                }
            }
        }

        Window("Meeting HUD", id: "hud") {
            if store.run != nil || store.status == .error {
                ContentView(windowController: controller)
                    .id(store.run?.id)
                    .environment(store)
                    .environment(session)
                    .preferredColorScheme(.dark)
            } else {
                ContentUnavailableView("No current meeting", systemImage: "calendar")
            }
        }
        .defaultLaunchBehavior(.suppressed)
        .restorationBehavior(.disabled)
        .windowStyle(.hiddenTitleBar)
        .defaultSize(width: 440, height: 1000)
        .commands {
            CommandMenu("HUD") {
                Button(controller.isFloating ? "Stop Floating" : "Float Above Other Windows") {
                    controller.toggleFloating()
                }
                .keyboardShortcut("t", modifiers: [.command, .shift])

                Button("Snap to Right Quarter") { controller.snapToRightQuarter() }
                    .keyboardShortcut(.rightArrow, modifiers: [.command, .option])
            }
        }
    }
}

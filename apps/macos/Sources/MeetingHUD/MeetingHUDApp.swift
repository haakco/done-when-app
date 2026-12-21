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
    @State private var workspaceAccess = WorkspaceAccess()

    var body: some Scene {
        Window("Meetings", id: "meetings") {
            MeetingLibrary(onPickWorkspace: pickWorkspace)
                .environment(store)
                .onAppear {
                    if store.status == .idle { store.initialize(workspace: workspaceAccess.resolve()) }
                }
        }
        .defaultSize(width: 900, height: 640)
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("Choose Workspace Folder…", action: pickWorkspace)
            }
        }

        Window("Meeting HUD", id: "hud") {
            if store.run != nil || store.status == .error {
                ContentView(windowController: controller, onPickWorkspace: pickWorkspace)
                    .id(store.run?.id)
                    .environment(store)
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

    /// The workspace is the checkout that holds `meetings/` and
    /// `meeting-hud.db`.
    private func pickWorkspace() {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.prompt = "Use Folder"
        panel.message = "Choose the meeting-hud folder (the one containing meetings/)."
        guard panel.runModal() == .OK, let url = panel.url else { return }
        store.initialize(workspace: workspaceAccess.select(url))
    }
}

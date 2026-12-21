import MeetingHUDCore
import SwiftUI

struct ContentView: View {
    @Environment(MeetingStore.self) private var store
    @Environment(AppSessionController.self) private var session
    @Environment(\.dismissWindow) private var dismissWindow
    @Environment(\.openWindow) private var openWindow
    @State private var deletion: MeetingRun?
    @FocusState private var focus: HudField?
    @State private var exportError: String?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let windowController: HUDWindowController?

    var body: some View {
        Group {
            switch store.status {
            case .idle, .loading:
                centered { Text("Initialising…").font(HUD.mono(11)).foregroundStyle(HUD.muted) }
            case .error:
                errorPanel
            case .ready:
                hud
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(HUD.bg)
        .environment(\.colorScheme, .dark)
        .alert(
            "Could not export meeting",
            isPresented: Binding(
                get: { exportError != nil }, set: { if !$0 { exportError = nil } }
            )
        ) {
            Button("OK") { exportError = nil }
        } message: {
            Text(exportError ?? "")
        }
        .onReceive(Timer.publish(every: 1, on: .main, in: .common).autoconnect()) { _ in
            store.tick()
        }
        .background {
            if let windowController {
                HUDWindowAttachment(controller: windowController, onCommand: handle)
            }
        }
    }

    // ── Layout ────────────────────────────────────────────────────────────────

    private var hud: some View {
        VStack(spacing: 0) {
            HudHeaderView(
                onToggleFloat: { windowController?.toggleFloating() },
                isFloating: windowController?.isFloating ?? false)

            // Checked-off progress across the whole meeting.
            let progress = store.todoProgress
            GeometryReader { geometry in
                ZStack(alignment: .leading) {
                    HUD.border
                    HUD.accent.opacity(0.6)
                        .frame(
                            width: progress.total > 0
                                ? geometry.size.width * CGFloat(progress.completed) / CGFloat(progress.total)
                                : 0
                        )
                        .animation(reduceMotion ? nil : .easeOut(duration: 0.4), value: progress.completed)
                }
            }
            .frame(height: 2)

            HStack(spacing: 0) {
                VStack(spacing: 0) {
                    AgendaView()
                    DoneButtonView(isFocused: store.doneActive, onActivate: finish)
                    NotesPanelView(focus: $focus)
                    SpinOffPanelView(focus: $focus)
                }
                .frame(maxWidth: .infinity)

                if let pacing = store.pacing, let template = store.template {
                    ProgressRailView(
                        layout: computeRailLayout(
                            template: template,
                            pacing: pacing,
                            activePath: store.activePath
                        ),
                        totalMs: pacing.totalMs,
                        elapsedMs: pacing.elapsedMs,
                        bankedMs: pacing.bankedMs
                    )
                }
            }
            .frame(maxHeight: .infinity)

            footer
        }
    }

    private var footer: some View {
        HStack(spacing: 10) {
            ForEach(Self.hints, id: \.0) { key, label in
                HStack(spacing: 3) {
                    Text(key).font(HUD.mono(10)).foregroundStyle(HUD.muted)
                    Text(label).font(HUD.mono(10)).foregroundStyle(HUD.muted.opacity(0.5))
                }
            }
            Spacer(minLength: 0)
            SyncStatusLabel(state: session.syncState, compact: true)
            if let current = store.currentRun {
                Button("Cancel") { deletion = current }
                    .buttonStyle(HudChipStyle(tint: HUD.danger))
                    .help("Cancel and delete this instance")
            }
        }
        .modifier(
            DeleteInstanceConfirmation(target: $deletion) {
                openWindow(id: "meetings")
                dismissWindow(id: "hud")
            }
        )
        .padding(.horizontal, 10)
        .padding(.vertical, 3)
        .background(HUD.surface)
        .overlay(alignment: .top) { HairLine() }
    }

    private static let hints: [(String, String)] = [
        ("j/k", "nav"),
        ("spc", "done+next"),
        ("↵", "notes"),
        ("p", "spin-off"),
        ("r", "rebalance"),
    ]

    private var errorPanel: some View {
        centered {
            VStack(alignment: .leading, spacing: 8) {
                Text("Meeting could not be loaded or saved")
                    .font(HUD.mono(12, weight: .semibold))
                    .foregroundStyle(HUD.danger)
                ForEach(Array(store.errorMessages.enumerated()), id: \.offset) { _, message in
                    HStack(alignment: .firstTextBaseline, spacing: 6) {
                        Text("✗").foregroundStyle(HUD.danger)
                        Text(message)
                            .font(HUD.mono(11))
                            .foregroundStyle(HUD.text)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                Button("Retry") { store.reloadFromRepository() }
                    .buttonStyle(HudChipStyle(tint: HUD.accent))
            }
            .padding(14)
            .hudPanel()
            .padding(20)
        }
    }

    private func centered<Content: View>(@ViewBuilder _ content: () -> Content) -> some View {
        VStack {
            Spacer()
            content()
            Spacer()
        }
        .frame(maxWidth: .infinity)
    }

    // ── Keyboard ──────────────────────────────────────────────────────────────

    private func handle(_ command: HudCommand) {
        guard store.status == .ready else { return }
        switch command {
        case .next: store.selectRelative(1)
        case .previous: store.selectRelative(-1)
        case .toggleDone:
            if store.doneActive {
                finish()
            } else if store.activePath != nil {
                store.completeActiveAndAdvance()
            }
        case .focusNotes: focus = .notes
        case .focusSpinOff: focus = .spinOff
        case .rebalance: store.equalizeWeights()
        case .blur: focus = nil
        }
    }

    private func finish() {
        guard store.run?.completedAt == nil else { return }
        do {
            _ = try store.finish()
        } catch {
            exportError = String(describing: error)
        }
    }
}

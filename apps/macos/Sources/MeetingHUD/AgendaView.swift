import MeetingHUDCore
import SwiftUI

/// The agenda: sections, their descriptions, and their leaves. Keeps the active
/// leaf scrolled into view so keyboard navigation never walks off-screen.
struct AgendaView: View {
    @Environment(MeetingStore.self) private var store
    @Environment(\.hudSnapshot) private var isSnapshot

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    private var sections: some View {
        VStack(alignment: .leading, spacing: 4) {
            if let template = store.template {
                ForEach(template.sections) { section in
                    SectionBlockView(section: section)
                }
            }
        }
        .padding(.vertical, 4)
    }

    var body: some View {
        // ImageRenderer draws nothing for a ScrollView's contents, so the
        // snapshot path lays the agenda out directly.
        if isSnapshot {
            // GeometryReader so the agenda takes the space offered rather than
            // forcing the window taller than the frame being rendered.
            GeometryReader { geometry in
                sections
                    .frame(width: geometry.size.width, height: geometry.size.height, alignment: .top)
                    .clipped()
            }
            .background(HUD.bg)
        } else {
            ScrollViewReader { proxy in
                ScrollView {
                    sections
                }
                .scrollContentBackground(.hidden)
                .background(HUD.bg)
                .onChange(of: store.activePath) { _, path in
                    guard let path else { return }
                    withAnimation(reduceMotion ? nil : .easeOut(duration: 0.2)) {
                        proxy.scrollTo(path, anchor: .center)
                    }
                }
            }
        }
    }
}

private struct SectionBlockView: View {
    @Environment(MeetingStore.self) private var store
    @Environment(AppSessionController.self) private var session
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let section: MeetingSection
    @State private var actionRunning = false
    @State private var actionError: String?
    @State private var pendingShortcutName: String?
    @State private var deniedShortcutName: String?

    private var allocation: SectionAllocation? {
        store.pacing?.sections.first { $0.slug == section.slug }
    }

    // A section is "active" when one of its items is — sections are never
    // activated directly.
    private var isActive: Bool {
        section.items.contains { $0.path == store.activePath }
    }

    private var isComplete: Bool { allocation?.isComplete ?? false }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
            ForEach(Array(section.paragraphs.enumerated()), id: \.offset) { _, paragraph in
                Text(paragraph)
                    .font(HUD.mono(11))
                    .italic()
                    .foregroundStyle(HUD.muted)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.horizontal, 18)
                    .padding(.vertical, 1)
                    .contentShape(Rectangle())
                    .onTapGesture {
                        if let path = section.items.first?.path { store.setActivePath(path) }
                    }
            }
            if let action = section.machineAction {
                Button {
                    run(action)
                } label: {
                    Label(actionRunning ? "Running…" : "Run \(section.title)", systemImage: "play.fill")
                        .font(HUD.mono(11))
                }
                .buttonStyle(HudChipStyle(tint: HUD.accent))
                .disabled(actionRunning || store.stopped)
                .padding(.leading, 18)
                .padding(.bottom, 5)
            } else {
                ForEach(section.items) { item in
                    VStack(alignment: .leading, spacing: 0) {
                        ItemRowView(item: item)
                        if item.kind == .rating {
                            RatingItemView(item: item)
                        }
                    }
                    .id(item.path)
                }
            }
        }
        .alert(
            "Run shortcut?",
            isPresented: Binding(
                get: { pendingShortcutName != nil },
                set: { if !$0 { pendingShortcutName = nil } }
            ),
            presenting: pendingShortcutName
        ) { name in
            Button("Run once") {
                pendingShortcutName = nil
                executeShortcut(name: name)
            }
            Button("Always allow this") {
                pendingShortcutName = nil
                session.shortcutPermissions.setDecision(.allow, for: name)
                executeShortcut(name: name)
            }
            Button("Don't allow", role: .destructive) {
                pendingShortcutName = nil
                session.shortcutPermissions.setDecision(.deny, for: name)
            }
            Button("Cancel", role: .cancel) {
                pendingShortcutName = nil
            }
        } message: { name in
            Text(
                "This meeting template wants to run the macOS Shortcut \"\(name)\". "
                    + "Shortcuts only run when you click them."
            )
        }
        .alert(
            "Shortcut blocked",
            isPresented: Binding(
                get: { deniedShortcutName != nil },
                set: { if !$0 { deniedShortcutName = nil } }
            ),
            presenting: deniedShortcutName
        ) { name in
            Button("Allow and run") {
                deniedShortcutName = nil
                session.shortcutPermissions.setDecision(.allow, for: name)
                executeShortcut(name: name)
            }
            Button("Reset to ask") {
                deniedShortcutName = nil
                session.shortcutPermissions.setDecision(.ask, for: name)
            }
            Button("OK", role: .cancel) { deniedShortcutName = nil }
        } message: { name in
            Text("\"\(name)\" is set to Don't allow on this Mac.")
        }
        .alert(
            "Could not run shortcut",
            isPresented: Binding(
                get: { actionError != nil }, set: { if !$0 { actionError = nil } }
            )
        ) {
            Button("OK") { actionError = nil }
        } message: {
            Text(actionError ?? "")
        }
        .opacity(isActive ? 1 : (isComplete ? 0.6 : 0.75))
        .overlay(alignment: .leading) {
            Rectangle().fill(edgeColor).frame(width: 2)
        }
    }

    private func run(_ action: MachineAction) {
        guard !actionRunning else { return }
        switch action {
        case .shortcut(let name):
            switch session.shortcutPermissions.decision(for: name) {
            case .allow:
                executeShortcut(name: name)
            case .ask:
                pendingShortcutName = name
            case .deny:
                deniedShortcutName = name
            }
        }
    }

    private func executeShortcut(name: String) {
        guard !actionRunning else { return }
        actionRunning = true
        Task {
            do {
                let process = Process()
                process.executableURL = URL(filePath: "/usr/bin/shortcuts")
                process.arguments = ["run", name]
                let status = try await withCheckedThrowingContinuation { continuation in
                    process.terminationHandler = { finished in
                        continuation.resume(returning: finished.terminationStatus)
                    }
                    do {
                        try process.run()
                    } catch {
                        continuation.resume(throwing: error)
                    }
                }
                if status != 0 { actionError = "Shortcuts exited with status \(status)." }
            } catch {
                actionError = error.localizedDescription
            }
            actionRunning = false
        }
    }

    private var edgeColor: Color {
        if isComplete { return allocation?.completedWithinPace == true ? HUD.success : HUD.danger }
        if isActive { return HUD.accent }
        return HUD.border
    }

    private var header: some View {
        HStack(spacing: 6) {
            Button {
                if let first = section.items.first?.path { store.setActivePath(first) }
            } label: {
                HStack(spacing: 6) {
                    // Pace status uses fairShareMs (the section's weight share of the
                    // meeting), not its current claim, so the thresholds stay
                    // meaningful as the meeting progresses.
                    Circle()
                        .fill(statusColor)
                        .frame(width: 5, height: 5)
                        .opacity(statusPulse ? 0.35 : 1)
                        .animation(
                            statusPulse ? .easeInOut(duration: 1).repeatForever(autoreverses: true) : .default,
                            value: statusPulse
                        )

                    Text(section.title.uppercased())
                        .font(HUD.mono(10, weight: .semibold))
                        .tracking(0.8)
                        .foregroundStyle(isComplete ? HUD.muted : (isActive ? HUD.accent : HUD.text))
                        .lineLimit(2)
                        .fixedSize(horizontal: false, vertical: true)

                    Spacer(minLength: 4)

                    if let allocation {
                        if isComplete {
                            Text("\(formatMinutes(allocation.elapsedMs)) ✓")
                                .font(HUD.mono(10))
                                .foregroundStyle(allocation.completedWithinPace == true ? HUD.success : HUD.danger)
                        } else {
                            // The section's claim — exactly the height of its band on
                            // the rail.
                            Text(formatMinutes(allocation.allocatedMs))
                                .font(HUD.mono(10))
                                .foregroundStyle(HUD.muted)
                        }
                    }
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel(section.title)

            Button {
                store.equalizeWeights()
            } label: {
                Text("×\(weightLabel)")
                    .font(HUD.mono(10))
                    .foregroundStyle(HUD.muted.opacity(0.5))
                    .padding(.horizontal, 3)
                    .overlay(Rectangle().stroke(HUD.border, lineWidth: 1))
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Equalise non-zero weights")
            .accessibilityValue("Section weight \(weightLabel)")
            .help("Weight: \(weightLabel) — click to equalise non-zero weights")
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 4)
        .background(isActive ? HUD.accent.opacity(0.05) : .clear)
    }

    private var weightLabel: String {
        Int(exactly: section.weight).map { String($0) } ?? String(section.weight)
    }

    private var paceStatus: PaceStatus {
        guard let allocation else { return .normal }
        return getPaceStatus(
            elapsedMs: allocation.elapsedMs,
            allocatedMs: allocation.fairShareMs,
            isActive: isActive
        )
    }

    private var statusPulse: Bool { !reduceMotion && paceStatus == .pulse }

    private var statusColor: Color {
        switch paceStatus {
        case .normal: HUD.muted
        case .amber: HUD.amber
        case .danger, .pulse: HUD.danger
        }
    }
}

private struct RatingItemView: View {
    @Environment(MeetingStore.self) private var store
    let item: MeetingItem

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            if let names = store.template?.participants {
                ForEach(names, id: \.self) { name in
                    HStack {
                        Text(name)
                            .font(HUD.mono(11))
                            .frame(maxWidth: .infinity, alignment: .leading)
                        Stepper(
                            value: Binding(
                                get: { store.ratings[item.path]?[name] ?? 1 },
                                set: { store.setRating(path: item.path, participant: name, score: $0) }
                            ), in: 1...10
                        ) {
                            TextField(
                                "–",
                                text: Binding(
                                    get: { store.ratings[item.path]?[name].map(String.init) ?? "" },
                                    set: { value in
                                        if value.isEmpty {
                                            store.setRating(path: item.path, participant: name, score: nil)
                                        } else if let score = Int(value), (1...10).contains(score) {
                                            store.setRating(path: item.path, participant: name, score: score)
                                        }
                                    }
                                )
                            )
                            .frame(width: 26)
                            .multilineTextAlignment(.trailing)
                            .accessibilityLabel("\(name) meeting rating, 1 to 10")
                        }
                        .disabled(store.stopped)
                        Text("/10")
                            .font(HUD.mono(10))
                            .foregroundStyle(HUD.muted)
                    }
                }
            }
        }
        .padding(.leading, 30)
        .padding(.trailing, 10)
        .padding(.bottom, 5)
    }
}

/// One leaf. Todos carry a checkbox; items carry a dash and only ever record
/// time.
private struct ItemRowView: View {
    @Environment(MeetingStore.self) private var store
    let item: MeetingItem

    // Deltas smaller than this are visual noise (a task finishing a few seconds
    // under, share rounding); suppress them in the ± annotations.
    private static let extraThresholdMs: Millis = 30_000

    @State private var isHovering = false

    private var allocation: TodoAllocation? { store.pacing?.todoAllocations[item.path] }
    private var isActive: Bool { store.activePath == item.path }
    private var isItem: Bool { !store.isCheckable(item.path) }
    private var isComplete: Bool { !isItem && (allocation?.isComplete ?? false) }

    var body: some View {
        HStack(spacing: 6) {
            if !isItem {
                Button(action: toggleCompletion) { checkbox }
                    .buttonStyle(.plain)
                    .accessibilityLabel(item.title)
                    .accessibilityValue(isComplete ? "Completed" : "Incomplete")
                    .accessibilityHint(isComplete ? "Mark incomplete" : "Mark complete")
                    .disabled(store.stopped)
            }

            Button {
                store.setActivePath(item.path)
            } label: {
                HStack(spacing: 6) {
                    if isItem {
                        Text("–")
                            .font(HUD.mono(10))
                            .foregroundStyle(HUD.muted.opacity(0.4))
                            .frame(width: 13, height: 13)
                            .accessibilityHidden(true)
                    }
                    Text(item.title)
                        .font(HUD.mono(11))
                        .foregroundStyle(isComplete || isItem ? HUD.muted : HUD.text)
                        .strikethrough(isComplete)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    timing
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .disabled(isComplete && !store.stopped)
            .accessibilityAddTraits(isActive ? .isSelected : [])
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 2)
        .background(isActive ? HUD.accent.opacity(0.1) : (isHovering ? HUD.surface.opacity(0.5) : .clear))
        .opacity(isComplete ? 0.5 : 1)
        .contentShape(Rectangle())
        .onHover { isHovering = $0 }
    }

    private func toggleCompletion() {
        if isActive {
            store.completeActiveAndAdvance()
        } else {
            store.toggleComplete(item.path)
        }
    }

    private var checkbox: some View {
        ZStack {
            Rectangle()
                .fill(isComplete ? HUD.success : .clear)
                .overlay(Rectangle().stroke(checkboxBorder, lineWidth: 1))
            if isComplete {
                Image(systemName: "checkmark")
                    .font(.system(size: 8, weight: .bold))
                    .foregroundStyle(HUD.bg)
            }
        }
        .frame(width: 13, height: 13)
        .contentShape(Rectangle())
    }

    private var checkboxBorder: Color {
        if isComplete { return HUD.success }
        return isActive ? HUD.accent : HUD.border
    }

    @ViewBuilder
    private var timing: some View {
        if let allocation {
            if isActive && !isComplete {
                Text(
                    isItem
                        ? formatDuration(allocation.elapsedMs)
                        : "\(formatDuration(allocation.elapsedMs))/\(formatDuration(allocation.originalAllocatedMs))"
                )
                .font(HUD.mono(10))
                .foregroundStyle(readoutColor(allocation))
            } else if !isItem && !isComplete && allocation.originalAllocatedMs > 0 && isHovering {
                let extra = allocation.allocatedMs - allocation.originalAllocatedMs
                Text(
                    "~\(formatDuration(allocation.originalAllocatedMs))"
                        + (abs(extra) >= Self.extraThresholdMs
                            ? " \(extra > 0 ? "+" : "−")\(formatDuration(abs(extra)))"
                            : "")
                )
                .font(HUD.mono(10))
                .foregroundStyle(HUD.muted)
            }
        }
    }

    /// The meeting-wide banked-time ledger stages this colour: muted while
    /// within the original allocation, amber once over it but still in credit,
    /// red once the bank is spent.
    private func readoutColor(_ allocation: TodoAllocation) -> Color {
        guard !isItem, allocation.elapsedMs > allocation.originalAllocatedMs else { return HUD.muted }
        return (store.pacing?.bankedMs ?? 0) > 0 ? HUD.amber : HUD.danger
    }
}

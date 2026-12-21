import MeetingHUDCore
import SwiftUI

/// Meeting identity on the first line, the clock on the second. Split in two
/// to keep the header predictable in a quarter-width column.
struct HudHeaderView: View {
    @Environment(MeetingStore.self) private var store
    @Environment(\.openWindow) private var openWindow
    @State private var showRollCall = false
    @State private var additionalName = ""
    @State private var invalidName = false
    var onToggleFloat: () -> Void
    var isFloating: Bool

    var body: some View {
        if let template = store.template, let run = store.run {
            VStack(alignment: .leading, spacing: 4) {
                identityRow(template: template, run: run)
                clockRow(template: template, run: run)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 6)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(HUD.surface)
        }
    }

    // ── Row 1 — which meeting, which run ──────────────────────────────────────

    @ViewBuilder
    private func identityRow(template: MeetingTemplate, run: MeetingRun) -> some View {
        HStack(spacing: 8) {
            Text(template.title).font(HUD.mono(12, weight: .semibold)).foregroundStyle(HUD.text)
            Text(run.startedAt, format: .dateTime.month().day()).font(HUD.mono(11)).foregroundStyle(HUD.muted)
            Spacer(minLength: 0)
            if !template.participants.isEmpty || store.rollCall != nil {
                Button("Roll call") { showRollCall.toggle() }
                    .buttonStyle(HudChipStyle(tint: HUD.accent))
                    .popover(isPresented: $showRollCall, arrowEdge: .bottom) {
                        rollCallPanel
                    }
            }
            Button {
                openWindow(id: "meetings")
            } label: {
                Image(systemName: "sidebar.left")
            }
            .buttonStyle(HudChipStyle(tint: HUD.muted))
            .accessibilityLabel("Show meetings")
            .help("Show meetings")

            Button {
                onToggleFloat()
            } label: {
                Image(systemName: isFloating ? "pin.fill" : "pin")
                    .font(.system(size: 10))
            }
            .buttonStyle(HudChipStyle(tint: isFloating ? HUD.accent : HUD.muted))
            .accessibilityLabel(isFloating ? "Stop floating" : "Float above other windows")
            .help(isFloating ? "Floating above other windows" : "Keep above other windows")
        }
    }

    private var rollCallPanel: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("ROLL CALL")
                .font(HUD.mono(11, weight: .semibold))
                .foregroundStyle(HUD.accent)
            let names =
                store.rollCall.map { attendance in
                    let original = attendance.original
                    return original + attendance.additional.filter { !original.contains($0) }
                } ?? store.template?.participants ?? []
            ForEach(names, id: \.self) { name in
                Toggle(
                    name,
                    isOn: Binding(
                        get: { store.rollCall?.present.contains(name) ?? true },
                        set: { store.setParticipantPresent(name, present: $0) }
                    )
                )
                .toggleStyle(.checkbox)
                .disabled(store.stopped)
            }
            if !store.stopped {
                HStack {
                    TextField("Add participant", text: $additionalName)
                        .onSubmit(addParticipant)
                    Button("Add", action: addParticipant)
                        .disabled(additionalName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
                if invalidName {
                    Text("Enter a distinct participant name.")
                        .font(HUD.mono(10))
                        .foregroundStyle(HUD.danger)
                }
            }
        }
        .padding(12)
        .frame(minWidth: 220)
    }

    private func addParticipant() {
        if store.addParticipant(additionalName) {
            additionalName = ""
            invalidName = false
        } else {
            invalidName = true
        }
    }

    // ── Row 2 — start, end, and the running totals ────────────────────────────

    @ViewBuilder
    private func clockRow(template: MeetingTemplate, run: MeetingRun) -> some View {
        let elapsed = store.pacing?.elapsedMs ?? 0
        let total = store.pacing?.totalMs ?? 0
        let remaining = store.pacing?.remainingMs ?? 0
        let isOvertime = total > 0 && elapsed > total
        let beforeStart = store.now < run.startedAt
        let afterEnd = store.now > run.endsAt
        let banked = store.pacing?.bankedMs ?? 0

        VStack(alignment: .leading, spacing: 3) {
            HStack(spacing: 6) {
                // Pre-start reads "Starting" for a scheduled meeting (there is
                // a known time to count down to) or "Ready" for ad-hoc.
                Text(beforeStart ? (store.isScheduled ? "Starting" : "Ready") : "Started")
                    .font(HUD.mono(11))
                    .foregroundStyle(HUD.muted)

                Text(run.startedAt, style: .time)
                Text("Ending").foregroundStyle(HUD.muted)
                Text(run.endsAt, style: .time).foregroundStyle(afterEnd ? HUD.danger : HUD.text)

                Spacer(minLength: 0)
            }

            HStack(spacing: 10) {
                if beforeStart && store.isScheduled {
                    Text("in \(formatDuration(run.startedAt.timeIntervalSince(store.now) * 1000))")
                        .font(HUD.mono(11))
                        .foregroundStyle(HUD.muted)
                }

                // Sub-30s deltas are noise (a task finishing seconds early).
                if abs(banked) >= 30_000 {
                    Text("\(formatDuration(abs(banked))) \(banked > 0 ? "banked" : "borrowed")")
                        .font(HUD.mono(11))
                        .foregroundStyle(banked > 0 ? HUD.success : HUD.amber)
                        .help(
                            "Time banked against the original plan: tasks finished early add to it; overruns spend it")
                }

                Text("elapsed ").font(HUD.mono(11)).foregroundStyle(HUD.muted)
                    + Text(formatDuration(elapsed)).font(HUD.mono(11, weight: .medium)).foregroundStyle(HUD.text)

                Spacer(minLength: 0)

                if isOvertime {
                    Text("time over +\(formatDuration(elapsed - total))")
                        .font(HUD.mono(11, weight: .semibold))
                        .foregroundStyle(HUD.danger)
                } else {
                    Text("\(formatDuration(remaining)) left")
                        .font(HUD.mono(11, weight: .medium))
                        .foregroundStyle(remainingColor(remaining: remaining, total: total))
                }
            }
        }
    }

    private func remainingColor(remaining: Millis, total: Millis) -> Color {
        guard total > 0 else { return HUD.muted }
        let fraction = remaining / total
        if fraction < 0.1 { return HUD.danger }
        if fraction < 0.25 { return HUD.amber }
        return HUD.muted
    }
}

struct HudChipStyle: ButtonStyle {
    var tint: Color

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(HUD.mono(11))
            .foregroundStyle(tint)
            .padding(.horizontal, 5)
            .padding(.vertical, 1)
            .background(HUD.surface)
            .overlay(Rectangle().stroke(configuration.isPressed ? HUD.accent : HUD.border, lineWidth: 1))
            .contentShape(Rectangle())
    }
}

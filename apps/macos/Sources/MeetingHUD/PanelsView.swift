import AppKit
import MeetingHUDCore
import SwiftUI

/// Focus targets the key handler needs to know about: while the caret is in
/// either of these, the single-letter shortcuts must not fire.
enum HudField: Hashable {
    case notes
    case spinOff
}

/// Direct binding to local SQLite: no delayed save can outlive a run switch.
struct NotesPanelView: View {
    @Environment(MeetingStore.self) private var store
    @FocusState.Binding var focus: HudField?

    private var noteText: String {
        store.activePath.flatMap { store.note(for: $0)?.body } ?? ""
    }

    private var noteBinding: Binding<String> {
        let path = store.activePath
        let runId = store.run?.id
        return Binding(
            get: { noteText },
            set: { value in
                guard let path, let runId else { return }
                store.upsertNote(path: path, body: value, runId: runId)
            })
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                Text("NOTES")
                    .font(HUD.mono(10))
                    .tracking(0.8)
                    .foregroundStyle(HUD.muted)
                if let label = store.activePath.flatMap({ store.title(for: $0) }) {
                    Text("·").foregroundStyle(HUD.border)
                    Text(label)
                        .font(HUD.mono(10))
                        .foregroundStyle(HUD.accent)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                Spacer(minLength: 0)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 3)
            .overlay(alignment: .bottom) { HairLine() }

            TextEditor(text: noteBinding)
                .focused($focus, equals: .notes)
                .accessibilityLabel("Agenda item notes")
                .font(HUD.mono(11))
                .foregroundStyle(HUD.text)
                .scrollContentBackground(.hidden)
                .background(HUD.surface)
                .padding(.horizontal, 6)
                .padding(.vertical, 4)
                .disabled(store.activePath == nil || store.stopped)
                .overlay(alignment: .topLeading) {
                    if noteText.isEmpty {
                        Text(
                            store.activePath == nil
                                ? "Select an agenda item to take notes"
                                : "Add notes for this item…"
                        )
                        .font(HUD.mono(11))
                        .foregroundStyle(HUD.muted.opacity(0.4))
                        .padding(.horizontal, 11)
                        .padding(.vertical, 8)
                        .allowsHitTesting(false)
                    }
                }
        }
        .frame(minHeight: 86, maxHeight: 150)
        .background(HUD.surface)
        .overlay(alignment: .top) { HairLine() }
    }
}

/// Things that come up and should not derail the meeting.
struct SpinOffPanelView: View {
    @Environment(MeetingStore.self) private var store
    @FocusState.Binding var focus: HudField?

    @State private var input = ""

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                Text("SPIN-OFFS")
                    .font(HUD.mono(10))
                    .tracking(0.8)
                    .foregroundStyle(HUD.muted)
                if !store.spinOffs.isEmpty {
                    Text("\(store.spinOffs.count)")
                        .font(HUD.mono(10))
                        .foregroundStyle(HUD.muted)
                        .padding(.horizontal, 3)
                        .background(HUD.border)
                }
                Spacer(minLength: 0)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 3)
            .overlay(alignment: .bottom) { HairLine() }

            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    if store.spinOffs.isEmpty {
                        Text("No spin-offs captured yet")
                            .font(HUD.mono(11))
                            .italic()
                            .foregroundStyle(HUD.muted.opacity(0.4))
                            .padding(.horizontal, 10)
                            .padding(.vertical, 5)
                    }
                    ForEach(store.spinOffs) { note in
                        HStack(alignment: .firstTextBaseline, spacing: 4) {
                            if let path = note.path {
                                Text("[\(path)]")
                                    .font(HUD.mono(10))
                                    .foregroundStyle(HUD.muted)
                            }
                            Text(note.body)
                                .font(HUD.mono(11))
                                .foregroundStyle(HUD.text)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, 10)
                        .padding(.vertical, 2)
                        .overlay(alignment: .bottom) { HairLine(color: HUD.border.opacity(0.3)) }
                    }
                }
            }
            .frame(maxHeight: .infinity)

            HStack(spacing: 0) {
                TextField(
                    store.activePath.map { "Capture spin-off [\($0)]…" } ?? "Capture spin-off… (p)",
                    text: $input
                )
                .textFieldStyle(.plain)
                .focused($focus, equals: .spinOff)
                .font(HUD.mono(11))
                .foregroundStyle(HUD.text)
                .padding(.horizontal, 10)
                .padding(.vertical, 5)
                .onSubmit(submit)
                .disabled(store.stopped)

                Button("↵", action: submit)
                    .buttonStyle(.plain)
                    .accessibilityLabel("Add spin-off")
                    .font(HUD.mono(11))
                    .foregroundStyle(input.trimmed.isEmpty ? HUD.muted.opacity(0.3) : HUD.accent)
                    .padding(.horizontal, 8)
                    .disabled(input.trimmed.isEmpty || store.stopped)
            }
            .overlay(alignment: .top) { HairLine() }
        }
        .frame(minHeight: 76, maxHeight: 140)
        .background(HUD.surface)
        .overlay(alignment: .top) { HairLine() }
    }

    private func submit() {
        let body = input.trimmed
        guard !body.isEmpty else { return }
        store.addSpinOff(body)
        input = ""
    }
}

/// Export the summary and close the run. Mirrors the todo rows' checkbox so it
/// reads as the meeting's own final item.
struct DoneButtonView: View {
    @Environment(MeetingStore.self) private var store
    @State private var copyError: String?
    let isFocused: Bool
    let onActivate: () -> Void

    private var isDone: Bool { store.run?.completedAt != nil }
    private var savedPath: String? { store.exportedPath }
    private var savedURL: URL? {
        guard let savedPath, let workspace = store.workspace else { return nil }
        return workspace.root.appending(path: savedPath)
    }

    var body: some View {
        HStack(spacing: 6) {
            Button(action: onActivate) {
                HStack(spacing: 6) {
                    ZStack {
                        Rectangle()
                            .fill(isDone ? HUD.success : .clear)
                            .overlay(
                                Rectangle().stroke(
                                    isDone ? HUD.success : (isFocused ? HUD.success : HUD.success.opacity(0.5)),
                                    lineWidth: 1
                                ))
                        if isDone {
                            Image(systemName: "checkmark")
                                .font(.system(size: 8, weight: .bold))
                                .foregroundStyle(HUD.bg)
                        }
                    }
                    .frame(width: 13, height: 13)

                    Text(isDone ? "Saved →" : "Done — export meeting summary")
                        .font(HUD.mono(11))
                        .foregroundStyle(isFocused || isDone ? HUD.success : HUD.success.opacity(0.7))
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .disabled(isDone)
            if let savedPath, let savedURL {
                Link(savedURL.lastPathComponent, destination: savedURL)
                    .font(HUD.mono(10))
                    .foregroundStyle(HUD.success)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .help("Open \(savedPath)")
                Button {
                    NSWorkspace.shared.activateFileViewerSelecting([savedURL])
                } label: {
                    Image(systemName: "folder")
                }
                .help("Reveal in Finder")
                .accessibilityLabel("Reveal meeting log in Finder")
                Button {
                    copyMarkdown(from: savedURL)
                } label: {
                    Image(systemName: "doc.on.doc")
                }
                .help("Copy meeting Markdown to clipboard")
                .accessibilityLabel("Copy meeting Markdown to clipboard")
            }
            Spacer(minLength: 0)
        }
        .buttonStyle(.plain)
        .padding(.horizontal, 10)
        .padding(.vertical, 5)
        .background(isDone ? HUD.success.opacity(0.05) : (isFocused ? HUD.surface.opacity(0.6) : .clear))
        .overlay(alignment: .top) { HairLine(color: HUD.border.opacity(0.6)) }
        .alert(
            "Could not copy meeting Markdown",
            isPresented: Binding(
                get: { copyError != nil }, set: { if !$0 { copyError = nil } }
            )
        ) {
            Button("OK") { copyError = nil }
        } message: {
            Text(copyError ?? "")
        }
    }

    private func copyMarkdown(from url: URL) {
        do {
            let markdown = try String(contentsOf: url, encoding: .utf8)
            let pasteboard = NSPasteboard.general
            pasteboard.clearContents()
            if !pasteboard.setString(markdown, forType: .string) {
                copyError = "The clipboard could not be updated."
            }
        } catch {
            copyError = error.localizedDescription
        }
    }
}

extension String {
    var trimmed: String { trimmingCharacters(in: .whitespacesAndNewlines) }
}

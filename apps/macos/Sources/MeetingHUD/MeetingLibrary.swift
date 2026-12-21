import AppKit
import MeetingHUDCore
import SwiftUI
import UniformTypeIdentifiers

struct MeetingLibrary: View {
    @Environment(MeetingStore.self) private var store
    @Environment(AppSessionController.self) private var session
    @Environment(\.openWindow) private var openWindow
    @Environment(\.dismissWindow) private var dismissWindow
    @State private var meeting: String?
    @State private var instanceID: String?
    @State private var titles: [String: String] = [:]
    @State private var transferMessage: String?
    @State private var transferError: String?

    private var meetingIDs: [String] {
        Set(store.availableTemplates + store.runs.map(\.templateId)).sorted()
    }

    var body: some View {
        Group {
            if store.status == .error {
                VStack(spacing: 12) {
                    ContentUnavailableView(
                        "Could not load meetings", systemImage: "exclamationmark.triangle",
                        description: Text(store.errorMessages.joined(separator: "\n")))
                    Button("Retry") { store.reloadFromRepository() }
                }.padding()
            } else {
                NavigationSplitView {
                    VStack(spacing: 0) {
                        List(selection: $meeting) {
                            Section("Meeting types") {
                                ForEach(meetingIDs, id: \.self) { id in
                                    Label(titles[id] ?? id, systemImage: "calendar").tag(id)
                                }
                            }
                        }
                        Divider()
                        HStack {
                            SyncStatusLabel(state: session.syncState)
                            Spacer()
                            Button("Sign out") { session.signOut() }
                                .buttonStyle(.plain)
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                        .padding(.horizontal, 12)
                        .padding(.vertical, 6)
                    }
                    .navigationSplitViewColumnWidth(min: 170, ideal: 215)
                } detail: {
                    if let meeting {
                        if let instance = store.runs.first(where: { $0.id == instanceID && $0.templateId == meeting }) {
                            InstanceView(
                                instance: instance, back: { instanceID = nil }, openHUD: { openWindow(id: "hud") }
                            )
                            .id(instance.id)
                        } else {
                            MeetingOverview(id: meeting, title: titles[meeting] ?? meeting) { instance in
                                select(instance)
                            }
                            .id(meeting)
                        }
                    } else {
                        ContentUnavailableView("Select a meeting type", systemImage: "calendar")
                    }
                }
            }
        }
        .frame(minWidth: 640, minHeight: 440)
        .toolbar {
            ToolbarItemGroup(placement: .primaryAction) {
                Button("Import folder…", action: importFolder)
                Button("Export meeting type…", action: exportMeetingType)
                    .disabled(meeting == nil || !store.availableTemplates.contains(meeting ?? ""))
            }
        }
        .alert(
            "Import complete",
            isPresented: Binding(get: { transferMessage != nil }, set: { if !$0 { transferMessage = nil } })
        ) {
            Button("OK") { transferMessage = nil }
        } message: {
            Text(transferMessage ?? "")
        }
        .alert(
            "Transfer failed",
            isPresented: Binding(get: { transferError != nil }, set: { if !$0 { transferError = nil } })
        ) {
            Button("OK") { transferError = nil }
        } message: {
            Text(transferError ?? "")
        }
        .task(id: store.availableTemplates) {
            refreshTitles()
        }
        .task(id: store.runs.count) {
            refreshTitles()
        }
        .onChange(of: store.run?.id) { old, _ in
            if old != nil { dismissWindow(id: "hud") }
        }
        .onChange(of: meeting) { _, new in
            if store.runs.first(where: { $0.id == instanceID })?.templateId != new { instanceID = nil }
        }
    }

    private func refreshTitles() {
        var next: [String: String] = [:]
        for id in meetingIDs { next[id] = try? store.definition(id).title }
        titles = next
        if meeting == nil || !meetingIDs.contains(meeting ?? "") {
            meeting = store.currentRun?.templateId ?? meetingIDs.first
            instanceID = nil
        }
    }

    private func importFolder() {
        guard let repository = store.repository else { return }
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.prompt = "Import"
        panel.message = "Choose a legacy meeting-hud folder containing meetings/ and optional meeting-hud.db."
        guard panel.runModal() == .OK, let url = panel.url else { return }
        do {
            let result = try WorkspaceImporter.importFolder(url, into: repository)
            store.reloadFromRepository()
            session.scheduleSync()
            transferMessage =
                "Imported \(result.importedTypes.count) type(s) and \(result.importedRuns.count) run(s) "
                + "(\(result.skippedRuns.count) already present)."
        } catch {
            transferError = String(describing: error)
        }
    }

    private func exportMeetingType() {
        guard let repository = store.repository, let id = meeting else { return }
        let panel = NSSavePanel()
        panel.nameFieldStringValue = "\(id).yaml"
        panel.allowedContentTypes = [UTType(filenameExtension: "yaml") ?? .plainText]
        panel.prompt = "Export"
        panel.message = "Choose where to save \(id).yaml."
        guard panel.runModal() == .OK, let url = panel.url else { return }
        do {
            try WorkspaceImporter.exportMeetingType(id: id, from: repository, to: url)
        } catch {
            transferError = String(describing: error)
        }
    }

    private func select(_ run: MeetingRun) {
        meeting = run.templateId
        instanceID = run.id
    }
}

private struct MeetingOverview: View {
    @Environment(MeetingStore.self) private var store
    let id: String
    let title: String
    let select: (MeetingRun) -> Void
    @State private var definition: MeetingTemplate?
    @State private var averages: [SectionAverage] = []
    @State private var deletion: MeetingRun?
    @State private var error: String?

    private var history: [MeetingRun] {
        store.runs.filter { $0.templateId == id }.sorted { $0.startedAt > $1.startedAt }
    }

    var body: some View {
        List {
            Section {
                if let current = store.currentRun {
                    Button(
                        current.templateId == id
                            ? "View current instance"
                            : "View current meeting · \(store.template?.title ?? current.templateId)"
                    ) {
                        select(current)
                    }
                } else if store.availableTemplates.contains(id) {
                    Button("Start meeting") {
                        store.startNewRun(templateId: id)
                        if let current = store.currentRun { select(current) }
                    }.buttonStyle(.borderedProminent)
                }
            }
            if let definition {
                DisclosureGroup("Agenda · \(definition.durationMinutes) min") {
                    ForEach(definition.sections) { section in Text(section.title) }
                }
            }
            Section("Instances") {
                if history.isEmpty { Text("No instances yet").foregroundStyle(.secondary) }
                ForEach(history) { instance in
                    Button {
                        select(instance)
                    } label: {
                        HStack {
                            Text(instance.startedAt.formatted(date: .abbreviated, time: .shortened))
                            Spacer()
                            Text(status(instance, current: store.currentRun)).foregroundStyle(.secondary)
                            Image(systemName: "chevron.right").foregroundStyle(.tertiary)
                        }.contentShape(Rectangle())
                    }.buttonStyle(.plain)
                        .swipeActions(edge: .trailing) {
                            Button("Delete", systemImage: "trash", role: .destructive) { deletion = instance }
                        }
                }
            }
            Section("Average section time · completed instances") {
                if let error {
                    Text(error)
                } else if averages.isEmpty {
                    Text("Available after a meeting is completed.").foregroundStyle(.secondary)
                }
                ForEach(averages) { section in
                    LabeledContent(section.title) {
                        Text(
                            "\(formatDuration(section.total / Double(section.count))) · \(section.count) \(section.count == 1 ? "run" : "runs")"
                        )
                    }
                }
            }
        }
        .listStyle(.inset)
        .modifier(DeleteInstanceConfirmation(target: $deletion))
        .navigationTitle(title)
        .task { definition = try? store.definition(id) }
        .task(id: history.filter { $0.completedAt != nil }.map(\.id)) {
            var totals: [String: SectionAverage] = [:]
            do {
                for run in history where run.completedAt != nil {
                    for section in try store.detail(for: run).sections {
                        var average = totals[section.slug] ?? SectionAverage(id: section.slug, title: section.title)
                        average.total += section.elapsedMs
                        average.count += 1
                        totals[section.slug] = average
                    }
                }
                averages = totals.values.sorted { $0.title < $1.title }
                error = nil
            } catch { self.error = error.localizedDescription }
        }
    }
}

private struct SectionAverage: Identifiable {
    let id: String
    let title: String
    var total = 0.0
    var count = 0
}

private func status(_ instance: MeetingRun, current: MeetingRun?) -> String {
    if instance.id == current?.id { return "Current" }
    return instance.completedAt == nil ? "Unfinished" : "Completed"
}

private struct InstanceView: View {
    @Environment(MeetingStore.self) private var store
    let instance: MeetingRun
    let back: () -> Void
    let openHUD: () -> Void
    @State private var detail: MeetingStore.InstanceDetail?
    @State private var deletion: MeetingRun?
    @State private var error: String?

    var body: some View {
        Form {
            Section(instance.startedAt.formatted(date: .complete, time: .omitted)) {
                LabeledContent("Status", value: status(instance, current: store.currentRun))
                if instance.id == store.currentRun?.id {
                    DatePicker(
                        "Start",
                        selection: Binding(
                            get: { instance.startedAt },
                            set: {
                                store.updateStartTime($0, keepEnd: store.isScheduled)
                            }))
                    Button("Set start to now") {
                        store.updateStartTime(MeetingStore.floorToMinute(Date()), keepEnd: store.isScheduled)
                    }
                    DatePicker(
                        "Planned end",
                        selection: Binding(get: { instance.endsAt }, set: { store.updateEndTime($0) }))
                    Button("Open HUD", action: openHUD).buttonStyle(.borderedProminent)
                } else {
                    LabeledContent("Started", value: instance.startedAt.formatted())
                    LabeledContent("Planned end", value: instance.endsAt.formatted())
                    if let end = instance.completedAt { LabeledContent("Finished", value: end.formatted()) }
                }
            }
            if let error { Text(error) }
            if let detail {
                Section("Agenda") {
                    ForEach(detail.template.sections) { section in
                        DisclosureGroup {
                            ForEach(section.items) { item in
                                HStack {
                                    if detail.completedPaths.contains(item.path) {
                                        Image(systemName: "checkmark").accessibilityLabel("Completed")
                                    }
                                    Text(item.title)
                                    Spacer()
                                    if item.kind == .rating {
                                        let scores = detail.template.participants.compactMap { name -> String? in
                                            guard let score = detail.ratings[item.path]?[name] else { return nil }
                                            return "\(name): \(score)/10"
                                        }
                                        Text(scores.joined(separator: ", "))
                                            .foregroundStyle(.secondary)
                                    }
                                    if let elapsed = detail.pacing?.todoAllocations[item.path]?.elapsedMs {
                                        Text(formatDuration(elapsed)).foregroundStyle(.secondary)
                                    }
                                }
                            }
                        } label: {
                            HStack {
                                Text(section.title)
                                Spacer()
                                if let timing = detail.sections.first(where: { $0.slug == section.slug }) {
                                    Text(formatDuration(timing.elapsedMs)).foregroundStyle(.secondary)
                                }
                            }
                        }
                    }
                }
                let notes = instance.id == store.run?.id ? store.notes : detail.notes
                if !notes.isEmpty {
                    Section("Notes and spin-offs") {
                        ForEach(notes) { note in
                            VStack(alignment: .leading) {
                                Text(
                                    note.path.flatMap { detail.template.item(at: $0)?.title } ?? note.path ?? "Meeting"
                                )
                                .font(.caption).foregroundStyle(.secondary)
                                Text(note.body)
                            }
                        }
                    }
                }
            }
            Section {
                Button("Delete Instance…", role: .destructive) { deletion = instance }
            }
        }
        .modifier(DeleteInstanceConfirmation(target: $deletion))
        .formStyle(.grouped)
        .navigationTitle(detail?.template.title ?? instance.templateId)
        .toolbar {
            ToolbarItem(placement: .navigation) {
                Button("Back to meeting", systemImage: "chevron.left", action: back)
            }
        }
        .task(id: instance) {
            do {
                detail = try store.detail(for: instance)
                error = nil
            } catch { self.error = error.localizedDescription }
        }
    }
}

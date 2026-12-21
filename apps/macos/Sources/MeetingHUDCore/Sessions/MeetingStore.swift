import Foundation
import Observation

public enum LoadStatus: Sendable, Equatable {
    case idle, loading, ready, error
}

/// Observable state and persistence coordination for one meeting session.
///
/// Everything time-related is derived: `pacing` is recomputed from
/// (events, now, startedAt) on every tick, never accumulated.
@MainActor
@Observable
public final class MeetingStore {
    public private(set) var status: LoadStatus = .idle
    public private(set) var errorMessages: [String] = []

    public private(set) var availableTemplates: [String] = []
    public private(set) var template: MeetingTemplate?
    public var templateId: String? { run?.templateId }
    public var templateHash: String? { run?.templateHash }

    public private(set) var run: MeetingRun? {
        didSet {
            if let run, let index = runs.firstIndex(where: { $0.id == run.id }), runs[index] != run {
                runs[index] = run
            }
        }
    }
    public private(set) var runs: [MeetingRun] = []
    public var currentRun: MeetingRun? { run?.completedAt == nil ? run : nil }
    public private(set) var events: [TimingEvent] = []
    public private(set) var notes: [RunNote] = []
    public private(set) var rollCall: RollCall?
    public private(set) var ratings: [String: [String: Int]] = [:]

    public private(set) var activePath: String?
    public private(set) var now = Date()
    public var stopped: Bool { run?.completedAt != nil }
    /// UI focus marker for the Done button — set when the last incomplete todo
    /// is completed so the user's next "space" lands on Done.
    public private(set) var doneActive = false

    public private(set) var pacing: PacingState?
    public var workspace: Workspace? { repository?.workspace }
    public var onLocalMutation: (() -> Void)?

    public private(set) var repository: Repository?

    private let clock: () -> Date
    private let calendar: Calendar

    public init(clock: @escaping () -> Date = { Date() }, calendar: Calendar = .current) {
        self.calendar = calendar
        self.clock = clock
        self.now = clock()
    }

    private func restoredTemplate(_ run: MeetingRun, repository: Repository) throws
        -> MeetingTemplate
    {
        let base: MeetingTemplate
        if let snapshot = try repository.templateSnapshot(hash: run.templateHash),
            case .success(let saved) = parseMeetingYaml(snapshot)
        {
            base = saved
        } else {
            // Some pre-YAML runs stored Markdown. Use the current definition,
            // never the previously selected run's materialized agenda.
            let raw = try repository.workspace.readTemplate(run.templateId)
            base = try parseMeetingYaml(resolveMeetingYaml(raw, on: run.startedAt, calendar: calendar)).get()
        }
        var display = applyingRollCall(base, attendance: try repository.rollCall(runId: run.id), runId: run.id)
        display.durationMinutes = run.durationMinutes
        return display
    }

    // ── Lifecycle ─────────────────────────────────────────────────────────────

    public func initialize(workspace: Workspace?) {
        status = .loading
        guard let workspace else {
            fail(["Could not open local meeting storage."])
            return
        }
        do {
            try workspace.ensureDirectories()
            let repository = try Repository(workspace: workspace)
            let ids = try repository.templateIds()
            let (history, loaded) = try repository.transaction {
                let history = try repository.allRuns()
                let latestID = try repository.latestRunID()
                let latest = history.first { $0.id == latestID }
                return (history, try latest.map { try readRun($0, history: history, repository: repository) })
            }
            if let loaded {
                present(loaded)
            } else {
                clearSession()
                runs = history
            }
            self.repository = repository
            availableTemplates = ids
            status = .ready
            errorMessages = []
        } catch {
            report(error)
        }
    }

    /// Refresh template list and run history from SQLite after background sync or import.
    public func reloadFromRepository() {
        guard let repository else { return }
        do {
            let ids = try repository.templateIds()
            let (history, loaded) = try repository.transaction {
                let history = try repository.allRuns()
                let latestID = try repository.latestRunID()
                let targetID = run?.id ?? latestID
                let target = history.first { $0.id == targetID }
                return (history, try target.map { try readRun($0, history: history, repository: repository) })
            }
            availableTemplates = ids
            if let loaded {
                present(loaded)
            } else {
                clearSession()
                runs = history
            }
        } catch {
            report(error)
        }
    }

    public func deleteInstance(id: String) throws {
        guard let repository else { throw CocoaError(.fileNoSuchFile) }
        try repository.deleteRun(id: id)
        if run?.id == id { clearSession() }
        runs.removeAll { $0.id == id }
        onLocalMutation?()
    }

    private func clearSession() {
        run = nil
        template = nil
        events = []
        notes = []
        rollCall = nil
        ratings = [:]
        activePath = nil
        pacing = nil
        doneActive = false
    }

    private func fail(_ messages: [String]) {
        status = .error
        errorMessages = messages
    }

    private struct LoadedRun {
        let run: MeetingRun
        let template: MeetingTemplate
        let history: [MeetingRun]
        let events: [TimingEvent]
        let notes: [RunNote]
        let rollCall: RollCall?
        let ratings: [String: [String: Int]]
    }

    /// A second app process opening the same workspace must see the newly
    /// seeded run before deciding whether to create another one.
    private func start(id: String, repository: Repository) throws {
        let now = clock()
        let loaded = try repository.transaction {
            var history = try repository.allRuns()
            let latestID = try repository.latestRunID()
            if let current = history.first(where: { $0.id == latestID }), current.completedAt == nil {
                return try readRun(current, history: history, repository: repository)
            }
            let raw = try repository.workspace.readTemplate(id)
            let definition = try parseMeetingYaml(raw).get()
            let anchor = Self.anchor(for: definition, now: now, calendar: calendar)
            let content = try resolveMeetingYaml(raw, on: anchor.startedAt, calendar: calendar)
            let parsed = try parseMeetingYaml(content).get()
            let source = try repository.saveTemplateSnapshot(id: id, content: content)
            var run = try repository.createRun(
                templateId: id,
                templateHash: source.hash,
                startedAt: anchor.startedAt,
                durationMinutes: anchor.durationMinutes
            )
            var display = applyingRollCall(parsed, attendance: nil, runId: run.id)
            display.durationMinutes = run.durationMinutes
            var events: [TimingEvent] = []
            if let first = display.sections.first?.items.first?.path {
                let initialEvent = try repository.addEvent(
                    runId: run.id,
                    path: first,
                    eventType: .activated,
                    timestamp: min(anchor.startedAt, now),
                    enqueueSync: false
                )
                events.append(initialEvent)
                try repository.updateRun(id: run.id, [.activePath(first)], enqueueSync: false)
                run.activePath = first
                try repository.enqueueCreateRun(
                    run: run,
                    resolvedTemplateYaml: content,
                    initialEvent: initialEvent
                )
            }
            history.insert(run, at: 0)
            return LoadedRun(
                run: run, template: display, history: history, events: events, notes: [],
                rollCall: nil, ratings: [:])
        }
        present(loaded)
        onLocalMutation?()
    }

    private func readRun(
        _ run: MeetingRun, history: [MeetingRun],
        repository: Repository
    ) throws -> LoadedRun {
        try LoadedRun(
            run: run,
            template: restoredTemplate(run, repository: repository),
            history: history,
            events: repository.events(runId: run.id),
            notes: repository.notes(runId: run.id),
            rollCall: repository.rollCall(runId: run.id),
            ratings: repository.ratings(runId: run.id)
        )
    }

    private func present(_ loaded: LoadedRun) {
        status = .ready
        template = loaded.template
        run = loaded.run
        runs = loaded.history
        events = loaded.events
        notes = loaded.notes
        rollCall = loaded.rollCall
        ratings = loaded.ratings
        activePath = loaded.run.activePath
        errorMessages = []
        doneActive = false
        recompute()
    }

    public func definition(_ id: String) throws -> MeetingTemplate {
        guard let repository else { throw CocoaError(.fileNoSuchFile) }
        return try parseMeetingYaml(repository.workspace.readTemplate(id)).get()
    }

    public struct InstanceDetail {
        public let template: MeetingTemplate
        public let notes: [RunNote]
        public let pacing: PacingState?
        public let completedPaths: Set<String>
        public let ratings: [String: [String: Int]]
        public var sections: [SectionAllocation] { pacing?.sections ?? [] }
    }

    public func detail(for instance: MeetingRun) throws -> InstanceDetail {
        guard let repository else { throw CocoaError(.fileNoSuchFile) }
        let template = try restoredTemplate(instance, repository: repository)
        let events = try repository.events(runId: instance.id)
        // Legacy unfinished history has no known stop time.
        let completedPaths = getCompletedPaths(events)
        let pacing =
            instance.completedAt.map { end in
                computePacing(
                    template: template, events: events, completedPaths: completedPaths,
                    now: end, startedAt: instance.startedAt
                )
            }
        return try InstanceDetail(
            template: template, notes: repository.notes(runId: instance.id), pacing: pacing,
            completedPaths: completedPaths,
            ratings: repository.ratings(runId: instance.id))
    }

    public func startNewRun(templateId: String) {
        guard let repository else { return }
        do {
            try start(id: templateId, repository: repository)
        } catch {
            report(error)
        }
    }

    private func report(_ error: any Error) {
        if let failure = error as? TemplateParseFailure {
            fail(failure.errors.map { "Line \($0.line): \($0.message)" })
        } else {
            fail([String(describing: error)])
        }
    }

    // ── Clock ─────────────────────────────────────────────────────────────────

    public func tick() {
        guard !stopped else { return }
        recompute()
    }

    private func recompute() {
        guard let template, let run else {
            pacing = nil
            return
        }
        now = run.completedAt ?? clock()
        pacing = computePacing(
            template: template,
            events: events,
            completedPaths: getCompletedPaths(events),
            now: now,
            startedAt: run.startedAt
        )
    }

    // ── Navigation and completion ─────────────────────────────────────────────

    public func setActivePath(_ path: String?) {
        guard let repository, let run else { return }
        guard let path, template?.item(at: path) != nil else { return }
        if stopped {
            activePath = path  // Browse historical notes without writing timing events.
            return
        }
        if applyTransition(repository: repository, run: run, destination: path) { doneActive = false }
    }

    /// Persist all events for one user gesture before publishing any changes.
    @discardableResult
    private func applyTransition(
        repository: Repository, run: MeetingRun,
        completion: (path: String, type: TimingEventType)? = nil, destination: String? = nil
    ) -> Bool {
        let timestamp = clock()
        do {
            let added = try repository.transaction {
                var added: [TimingEvent] = []
                if let completion {
                    added.append(
                        try repository.addEvent(
                            runId: run.id, path: completion.path, eventType: completion.type, timestamp: timestamp
                        ))
                }
                if let destination, destination != activePath {
                    if let previous = activePath {
                        added.append(
                            try repository.addEvent(
                                runId: run.id, path: previous, eventType: .deactivated, timestamp: timestamp
                            ))
                    }
                    added.append(
                        try repository.addEvent(
                            runId: run.id, path: destination, eventType: .activated, timestamp: timestamp
                        ))
                    try repository.updateRun(id: run.id, [.activePath(destination)])
                }
                return added
            }
            events.append(contentsOf: added)
            if let destination {
                activePath = destination
                self.run?.activePath = destination
            }
            tick()
            onLocalMutation?()
            return true
        } catch {
            fail([String(describing: error)])
            return false
        }
    }

    public func toggleComplete(_ path: String) {
        guard !stopped, isCheckable(path), let repository, let run else { return }
        let type: TimingEventType = completedPaths.contains(path) ? .uncompleted : .completed
        applyTransition(repository: repository, run: run, completion: (path, type))
    }

    /// Complete and advance together. The last leaf returns to the section
    /// overhead for wrap-up until the user explicitly presses Done.
    public func completeActiveAndAdvance() {
        guard !stopped, let template, let activePath, let repository, let run else { return }
        let completed = completedPaths
        if completed.contains(activePath) {
            toggleComplete(activePath)
            return
        }
        let paths = template.allPaths
        guard let index = paths.firstIndex(of: activePath) else { return }
        let next = paths.dropFirst(index + 1).first { !completed.contains($0) }
        let destination =
            next
            ?? template.sections.first { section in
                section.items.contains { $0.path == activePath }
            }?.items.first?.path
        if applyTransition(
            repository: repository, run: run,
            completion: isCheckable(activePath) ? (activePath, .completed) : nil,
            destination: destination)
        {
            doneActive = next == nil
        }
    }

    public func isCheckable(_ path: String) -> Bool {
        template?.sections.contains { $0.checkableItems.contains { $0.path == path } } ?? false
    }

    public func selectRelative(_ offset: Int) {
        guard let template else { return }
        let paths = template.allPaths
        guard !paths.isEmpty else { return }
        let currentIndex = activePath.flatMap { paths.firstIndex(of: $0) } ?? -1
        let target = currentIndex + offset
        let next =
            paths.indices.contains(target)
            ? paths[target]
            : (offset > 0 ? paths[0] : paths[paths.count - 1])
        doneActive = false
        setActivePath(next)
    }

    // ── Schedule edits ────────────────────────────────────────────────────────

    /// Set the meeting's start. With `keepEnd` (scheduled meetings) the duration
    /// is recomputed so the end stays fixed; otherwise the duration is preserved
    /// and the end follows the new start (ad-hoc).
    public func updateStartTime(_ startedAt: Date, keepEnd: Bool) {
        guard !stopped, let repository, let run else { return }
        var duration = run.durationMinutes
        if keepEnd {
            duration = Self.minutes(from: startedAt, to: run.endsAt)
        }
        do {
            try repository.updateRun(id: run.id, [.startedAt(startedAt), .durationMinutes(duration)])

            // Keep the event log immutable; pacing clips intervals to the new start.
            self.run?.startedAt = startedAt
            self.run?.durationMinutes = duration
            template?.durationMinutes = duration
            tick()
            onLocalMutation?()
        } catch {
            fail([String(describing: error)])
        }
    }

    /// Set the meeting's end by recomputing the duration from (end − start).
    /// This is how the user adds or removes time.
    public func updateEndTime(_ endsAt: Date) {
        guard let run else { return }
        let minutes = Self.minutes(from: run.startedAt, to: endsAt)
        updateDuration(minutes)
    }

    public func updateDuration(_ minutes: Int) {
        guard !stopped, minutes > 0, let repository, let run else { return }
        do {
            try repository.updateRun(id: run.id, [.durationMinutes(minutes)])
            self.run?.durationMinutes = minutes
            template?.durationMinutes = minutes
            tick()
            onLocalMutation?()
        } catch {
            fail([String(describing: error)])
        }
    }

    /// Equalize positive weights, preserving elapsed-only sections at zero.
    /// Lives in memory only; the template file is untouched.
    public func equalizeWeights() {
        guard !stopped, var template else { return }
        for index in template.sections.indices where template.sections[index].weight > 0 {
            template.sections[index].weight = 1
        }
        self.template = template
        tick()
    }

    // ── Roll call and ratings ─────────────────────────────────────────────────

    public func setParticipantPresent(_ name: String, present: Bool) {
        guard !stopped, let template else { return }
        var attendance = rollCall ?? RollCall(present: template.participants)
        let order = attendance.original + attendance.additional
        guard order.contains(name) else { return }
        if present {
            if !attendance.present.contains(name) { attendance.present.append(name) }
        } else {
            attendance.present.removeAll { $0 == name }
        }
        attendance.present = order.filter { attendance.present.contains($0) }
        _ = saveAttendance(attendance)
    }

    @discardableResult
    public func addParticipant(_ rawName: String) -> Bool {
        guard !stopped, let template else { return false }
        let name = rawName.trimmingCharacters(in: .whitespacesAndNewlines)
        let slug = slugify(name)
        guard !name.isEmpty, isValidSlug(slug), !slug.isEmpty,
            !template.participants.contains(where: { slugify($0) == slug }),
            !(rollCall?.original.contains(where: { slugify($0) == slug }) ?? false),
            !(rollCall?.additional.contains(where: { slugify($0) == slug }) ?? false),
            !template.sections.contains(where: { section in
                section.participantOrder != nil && section.items.contains { $0.slug == slug }
            })
        else { return false }
        var attendance = rollCall ?? RollCall(present: template.participants)
        attendance.additional.append(name)
        attendance.present.append(name)
        return saveAttendance(attendance)
    }

    @discardableResult
    private func saveAttendance(_ attendance: RollCall) -> Bool {
        guard let repository, let run, !stopped else { return false }
        do {
            let newTemplate = try repository.transaction {
                try repository.saveRollCall(runId: run.id, attendance: attendance)
                let rebuilt = try restoredTemplate(run, repository: repository)
                if let activePath, rebuilt.item(at: activePath) == nil {
                    let section = activePath.split(separator: "/").first.map(String.init) ?? ""
                    let destination = rebuilt.item(at: "\(section)/section")?.path
                    if let destination {
                        let timestamp = clock()
                        _ = try repository.addEvent(
                            runId: run.id, path: activePath, eventType: .deactivated, timestamp: timestamp)
                        _ = try repository.addEvent(
                            runId: run.id, path: destination, eventType: .activated, timestamp: timestamp)
                        try repository.updateRun(id: run.id, [.activePath(destination)])
                    }
                }
                return rebuilt
            }
            rollCall = attendance
            template = newTemplate
            if newTemplate.item(at: activePath ?? "") == nil {
                activePath = "\(activePath?.split(separator: "/").first ?? "")/section"
                self.run?.activePath = activePath
                events = try repository.events(runId: run.id)
            }
            recompute()
            onLocalMutation?()
            return true
        } catch {
            report(error)
            return false
        }
    }

    public func setRating(path: String, participant: String, score: Int?) {
        guard !stopped, let repository, let run, template?.item(at: path)?.kind == .rating,
            template?.participants.contains(participant) == true
        else { return }
        do {
            try repository.saveRating(runId: run.id, path: path, participant: participant, score: score)
            ratings[path, default: [:]][participant] = score
            onLocalMutation?()
        } catch {
            report(error)
        }
    }

    // ── Notes ─────────────────────────────────────────────────────────────────

    public func upsertNote(path: String, body: String, runId: String? = nil) {
        guard !stopped, let repository, let run, runId == nil || runId == run.id else { return }
        do {
            let updated = try repository.upsertNote(runId: run.id, path: path, body: body)
            if let index = notes.firstIndex(where: { $0.path == path && $0.kind == .item }) {
                notes[index] = updated
            } else {
                notes.append(updated)
            }
            onLocalMutation?()
        } catch {
            fail([String(describing: error)])
        }
    }

    public func note(for path: String) -> RunNote? {
        notes.first { $0.path == path && $0.kind == .item }
    }

    public func addSpinOff(_ body: String) {
        guard !stopped, let repository, let run else { return }
        do {
            notes.append(try repository.addSpinOff(runId: run.id, body: body, path: activePath))
            onLocalMutation?()
        } catch {
            fail([String(describing: error)])
        }
    }

    public var spinOffs: [RunNote] { notes.filter { $0.kind == .spinOff } }

    // ── Done ──────────────────────────────────────────────────────────────────

    /// Write the markdown summary and close the run. Returns the repo-relative
    /// path of the file written.
    public func finish() throws -> String {
        guard let repository, let run, let template, let workspace else { return "" }
        if run.completedAt != nil {
            return MarkdownExport.relativePath(for: run, in: workspace)
        }
        let finishedAt = clock()
        let result = try MarkdownExport.write(
            workspace: workspace,
            run: run,
            template: template,
            events: events,
            notes: notes,
            ratings: ratings,
            finishedAt: finishedAt
        )
        let summary = Self.finishSummary(
            run: run,
            template: template,
            events: events,
            finishedAt: finishedAt
        )
        try repository.transaction {
            try repository.updateRun(id: run.id, [.completedAt(finishedAt)], enqueueSync: false)
            try repository.enqueueFinishRun(runId: run.id, completedAt: finishedAt, summary: summary)
        }
        self.run?.completedAt = finishedAt
        doneActive = false
        recompute()
        onLocalMutation?()
        return result.relativePath
    }

    static func finishSummary(
        run: MeetingRun,
        template: MeetingTemplate,
        events: [TimingEvent],
        finishedAt: Date
    ) -> FinishSummaryDTO {
        let elapsedByPath = computeMeetingElapsedTimes(
            template: template,
            events: events,
            startedAt: run.startedAt,
            now: finishedAt
        )
        var sectionElapsed: [String: Int64] = [:]
        var leafElapsed: [String: Int64] = [:]
        for section in template.sections {
            let totalMs = section.items.reduce(0.0) { $0 + (elapsedByPath[$1.path] ?? 0) }
            sectionElapsed[section.slug] = max(0, Int64((totalMs / 1000).rounded()))
            for item in section.items {
                leafElapsed[item.path] = max(0, Int64(((elapsedByPath[item.path] ?? 0) / 1000).rounded()))
            }
        }
        let actualSeconds = max(0, Int64(finishedAt.timeIntervalSince(run.startedAt).rounded()))
        return FinishSummaryDTO(
            actualDurationSeconds: actualSeconds,
            sectionElapsedSeconds: sectionElapsed,
            leafElapsedSeconds: leafElapsed
        )
    }

    public var exportedPath: String? {
        guard let run, run.completedAt != nil, let workspace else { return nil }
        return MarkdownExport.relativePath(for: run, in: workspace)
    }

    // ── Derived helpers for the views ─────────────────────────────────────────

    public var completedPaths: Set<String> { getCompletedPaths(events) }

    public var todoProgress: (completed: Int, total: Int) {
        guard let template else { return (0, 0) }
        let done = completedPaths
        var completed = 0
        var total = 0
        for section in template.sections {
            for item in section.checkableItems {
                total += 1
                if done.contains(item.path) { completed += 1 }
            }
        }
        return (completed, total)
    }

    public var isScheduled: Bool { template.map(isScheduledTemplate) ?? false }

    public func title(for path: String) -> String? {
        guard let template else { return nil }
        for section in template.sections {
            if section.path == path { return section.title }
            if let item = section.items.first(where: { $0.path == path }) { return item.title }
        }
        return path
    }

    // ── Run anchoring ─────────────────────────────────────────────────────────

    /// Where a new run should be anchored. Scheduled templates snap to their
    /// next occurrence; ad-hoc templates start now, floored to the minute so the
    /// time pickers stay exact.
    static func anchor(for template: MeetingTemplate, now: Date, calendar: Calendar = .current)
        -> (startedAt: Date, durationMinutes: Int)
    {
        if let occurrence = nextOccurrence(template, now: now, calendar: calendar) {
            let minutes = Self.minutes(from: occurrence.start, to: occurrence.end)
            return (occurrence.start, minutes)
        }
        return (floorToMinute(now), template.durationMinutes)
    }

    /// Stored durations are Int64-sized on macOS. The floating-point
    /// representation of Int.max rounds up, so clamp before converting back.
    private static func minutes(from start: Date, to end: Date) -> Int {
        let rounded = (end.timeIntervalSince(start) / 60).rounded()
        guard rounded > 1 else { return 1 }
        guard rounded < Double(Int.max) else { return Int.max }
        return Int(rounded)
    }

    public static func floorToMinute(_ date: Date) -> Date {
        let calendar = Calendar.current
        let parts = calendar.dateComponents([.year, .month, .day, .hour, .minute], from: date)
        return calendar.date(from: parts) ?? date
    }
}

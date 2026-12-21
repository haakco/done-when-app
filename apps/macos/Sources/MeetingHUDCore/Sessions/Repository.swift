import CryptoKit
import Foundation

private struct InvalidRecord: Error, CustomStringConvertible {
    let description: String

    init(_ description: String) {
        self.description = description
    }

    init(_ table: String, row: Row) {
        description = "Invalid record in \(table) (id: \(row.string("id") ?? "missing"))"
    }
}

/// Local meeting persistence, retaining the established SQLite schema and IDs.
public final class Repository: @unchecked Sendable {
    public let workspace: Workspace
    private let db: Database

    public init(workspace: Workspace) throws {
        self.workspace = workspace
        self.db = try Database(path: workspace.databaseURL)
    }

    public func transaction<T>(_ operation: () throws -> T) throws -> T {
        try db.transaction(operation)
    }

    // ── Templates ─────────────────────────────────────────────────────────────

    public struct TemplateSource: Sendable {
        public let id: String
        public let content: String
        public let hash: String
    }

    public func templateIds() throws -> [String] {
        try workspace.templateIds()
    }

    /// Read a template off disk and record a snapshot under its content hash,
    /// so a historical run can always be re-rendered against the template it
    /// actually ran with.
    public func loadTemplate(id: String) throws -> TemplateSource {
        try saveTemplateSnapshot(id: id, content: workspace.readTemplate(id))
    }

    func saveTemplateSnapshot(id: String, content: String) throws -> TemplateSource {
        let hash = Self.contentHash(content)
        try db.run(
            "INSERT OR IGNORE INTO template_snapshots (hash, template_id, content) VALUES (?, ?, ?)",
            [.text(hash), .text(id), .text(content)]
        )
        return TemplateSource(id: id, content: content, hash: hash)
    }

    public func templateSnapshot(hash: String) throws -> String? {
        try db.query("SELECT content FROM template_snapshots WHERE hash = ?", [.text(hash)])
            .first?.string("content")
    }

    /// SHA-256 of the file, first 16 hex characters; stable for saved snapshots.
    public static func contentHash(_ content: String) -> String {
        let digest = SHA256.hash(data: Data(content.utf8))
        return digest.map { String(format: "%02x", $0) }.joined().prefix(16).description
    }

    // ── Runs ──────────────────────────────────────────────────────────────────

    /// Creation order is independent of editable or scheduled start times.
    public func allRuns() throws -> [MeetingRun] {
        try db.query("SELECT * FROM meeting_runs ORDER BY rowid DESC").map(Self.toRun)
    }

    public func latestRunID() throws -> String? {
        try db.query("SELECT latest_run_id FROM session_state WHERE singleton = 1").first?.string("latest_run_id")
    }

    public func setLatestRunID(_ id: String?) throws {
        try db.run(
            "UPDATE session_state SET latest_run_id = ? WHERE singleton = 1",
            [id.map { SQLValue.text($0) } ?? .null]
        )
    }

    public func deleteRun(id: String, enqueueSync: Bool = true) throws {
        try transaction {
            try db.run("DELETE FROM run_ratings WHERE run_id = ?", [.text(id)])
            try db.run("DELETE FROM run_roll_call WHERE run_id = ?", [.text(id)])
            try db.run("DELETE FROM run_notes WHERE run_id = ?", [.text(id)])
            try db.run("DELETE FROM timing_events WHERE run_id = ?", [.text(id)])
            let deleted = try db.run("DELETE FROM meeting_runs WHERE id = ?", [.text(id)])
            if enqueueSync && deleted > 0 {
                try enqueue(
                    operationType: .deleteRun,
                    runId: id,
                    payload: DeleteRunPayload(runId: id)
                )
            }
        }
    }

    public func rollCall(runId: String) throws -> RollCall? {
        guard
            let data = try db.query("SELECT data FROM run_roll_call WHERE run_id = ?", [.text(runId)])
                .first?.string("data")
        else { return nil }
        return try JSONDecoder().decode(RollCall.self, from: Data(data.utf8))
    }

    public func saveRollCall(runId: String, attendance: RollCall, enqueueSync: Bool = true) throws {
        let data = try JSONEncoder().encode(attendance)
        guard let json = String(data: data, encoding: .utf8) else { return }
        try transaction {
            try db.run(
                "INSERT INTO run_roll_call (run_id, data) VALUES (?, ?) ON CONFLICT(run_id) DO UPDATE SET data = excluded.data",
                [.text(runId), .text(json)])
            if enqueueSync {
                let revision = try nextRevision(scope: "roll_call", key: runId)
                try enqueue(
                    operationType: .upsertRollCall,
                    runId: runId,
                    payload: UpsertRollCallRequestDTO(data: RollCallDataDTO(attendance), revision: revision)
                )
            }
        }
    }

    public func ratings(runId: String) throws -> [String: [String: Int]] {
        var result: [String: [String: Int]] = [:]
        for row in try db.query("SELECT path, participant, score FROM run_ratings WHERE run_id = ?", [.text(runId)]) {
            guard let path = row.string("path"), let name = row.string("participant"),
                let score = row.int("score"), (1...10).contains(score)
            else { continue }
            result[path, default: [:]][name] = score
        }
        return result
    }

    public func saveRating(
        runId: String,
        path: String,
        participant: String,
        score: Int?,
        enqueueSync: Bool = true
    ) throws {
        try transaction {
            if let score {
                guard (1...10).contains(score) else { return }
                try db.run(
                    "INSERT INTO run_ratings (run_id, path, participant, score) VALUES (?, ?, ?, ?) "
                        + "ON CONFLICT(run_id, path, participant) DO UPDATE SET score = excluded.score",
                    [.text(runId), .text(path), .text(participant), .int(score)])
            } else {
                try db.run(
                    "DELETE FROM run_ratings WHERE run_id = ? AND path = ? AND participant = ?",
                    [.text(runId), .text(path), .text(participant)])
            }
            if enqueueSync {
                try enqueue(
                    operationType: .updateRatings,
                    runId: runId,
                    payload: UpdateRatingsRequestDTO(ratings: [
                        RatingUpdateDTO(path: path, participant: participant, score: score)
                    ])
                )
            }
        }
    }

    public func runs(templateId: String) throws -> [MeetingRun] {
        try db.query(
            "SELECT * FROM meeting_runs WHERE template_id = ? ORDER BY started_at DESC, rowid DESC",
            [.text(templateId)]
        ).map(Self.toRun)
    }

    public func run(id: String) throws -> MeetingRun? {
        try db.query("SELECT * FROM meeting_runs WHERE id = ?", [.text(id)]).map(Self.toRun).first
    }

    public func createRun(
        templateId: String,
        templateHash: String,
        startedAt: Date,
        durationMinutes: Int
    ) throws -> MeetingRun {
        let id = Self.newId()
        let now = ISO8601.string(from: Date())
        try db.run(
            """
            INSERT INTO meeting_runs (id, template_id, template_hash, started_at, duration_minutes, created_at, updated_at)
            VALUES (?, ?, ?, ?, ?, ?, ?)
            """,
            [
                .text(id), .text(templateId), .text(templateHash),
                .text(ISO8601.string(from: startedAt)), Self.storedDuration(durationMinutes), .text(now), .text(now),
            ]
        )
        return MeetingRun(
            id: id,
            templateId: templateId,
            templateHash: templateHash,
            startedAt: startedAt,
            durationMinutes: durationMinutes
        )
    }

    public enum RunUpdate: Sendable {
        case activePath(String?)
        case startedAt(Date)
        case durationMinutes(Int)
        case completedAt(Date?)
    }

    @discardableResult
    public func updateRun(id: String, _ updates: [RunUpdate], enqueueSync: Bool = true) throws -> MeetingRun? {
        try transaction {
            var assignments = ["updated_at = ?"]
            var values: [SQLValue] = [.text(ISO8601.string(from: Date()))]
            var boundsChanged = false
            for update in updates {
                switch update {
                case .activePath(let path):
                    assignments.append("active_path = ?")
                    values.append(path.map { SQLValue.text($0) } ?? .null)
                case .startedAt(let date):
                    assignments.append("started_at = ?")
                    values.append(.text(ISO8601.string(from: date)))
                    boundsChanged = true
                case .durationMinutes(let minutes):
                    assignments.append("duration_minutes = ?")
                    values.append(try Self.storedDuration(minutes))
                    boundsChanged = true
                case .completedAt(let date):
                    assignments.append("completed_at = ?")
                    values.append(date.map { SQLValue.text(ISO8601.string(from: $0)) } ?? .null)
                }
            }
            values.append(.text(id))
            try db.run("UPDATE meeting_runs SET \(assignments.joined(separator: ", ")) WHERE id = ?", values)
            let updated = try run(id: id)
            if enqueueSync, boundsChanged, let updated, updated.durationMinutes > 0 {
                try enqueue(
                    operationType: .updateBounds,
                    runId: id,
                    payload: UpdateBoundsRequestDTO(
                        startedAt: updated.startedAt,
                        durationMinutes: updated.durationMinutes
                    )
                )
            }
            return updated
        }
    }

    public func enqueueCreateRun(
        run: MeetingRun,
        resolvedTemplateYaml: String,
        initialEvent: TimingEvent
    ) throws {
        try enqueue(
            operationType: .createRun,
            runId: run.id,
            payload: CreateRunRequestDTO(
                id: run.id,
                templateId: run.templateId,
                templateHash: run.templateHash,
                resolvedTemplateYaml: resolvedTemplateYaml,
                startedAt: run.startedAt,
                durationMinutes: max(1, run.durationMinutes),
                initialEventId: initialEvent.id,
                initialPath: initialEvent.path,
                initialTimestamp: initialEvent.timestamp
            )
        )
    }

    public func enqueueMeetingType(id: String, title: String?, yamlContent: String) throws {
        try enqueue(
            operationType: .upsertMeetingType,
            runId: nil,
            payload: UpsertMeetingTypePayload(id: id, title: title, yamlContent: yamlContent)
        )
    }

    public func enqueueFinishRun(runId: String, completedAt: Date, summary: FinishSummaryDTO) throws {
        try enqueue(
            operationType: .finishRun,
            runId: runId,
            payload: FinishRunPayload(completedAt: completedAt, summary: summary)
        )
    }

    // ── Timing events ─────────────────────────────────────────────────────────

    public func events(runId: String) throws -> [TimingEvent] {
        try db.query(
            "SELECT * FROM timing_events WHERE run_id = ? ORDER BY rowid ASC",
            [.text(runId)]
        ).map(Self.toEvent)
    }

    @discardableResult
    public func addEvent(
        runId: String,
        path: String,
        eventType: TimingEventType,
        timestamp: Date = Date(),
        enqueueSync: Bool = true
    ) throws -> TimingEvent {
        let id = Self.newId()
        return try transaction {
            try db.run(
                """
                INSERT INTO timing_events (id, run_id, path, event_type, timestamp)
                VALUES (?, ?, ?, ?, ?)
                """,
                [
                    .text(id), .text(runId), .text(path), .text(eventType.rawValue),
                    .text(ISO8601.string(from: timestamp)),
                ]
            )
            let event = TimingEvent(id: id, runId: runId, path: path, eventType: eventType, timestamp: timestamp)
            if enqueueSync {
                try enqueue(
                    operationType: .appendEvents,
                    runId: runId,
                    payload: [AppendEventItemDTO(event)]
                )
            }
            return event
        }
    }

    /// Move an event in time. Used only to keep the auto-activation event pinned
    /// to the run's startedAt when the user adjusts the meeting start; general
    /// event mutation is unsupported by design (see docs/design/TEMPORAL_LOGIC.md).
    public func updateEventTimestamp(runId: String, eventId: String, timestamp: Date) throws {
        try db.run(
            "UPDATE timing_events SET timestamp = ? WHERE id = ? AND run_id = ?",
            [.text(ISO8601.string(from: timestamp)), .text(eventId), .text(runId)]
        )
    }

    // ── Notes ─────────────────────────────────────────────────────────────────

    public func notes(runId: String) throws -> [RunNote] {
        try db.query(
            "SELECT * FROM run_notes WHERE run_id = ? ORDER BY created_at ASC",
            [.text(runId)]
        ).map(Self.toNote)
    }

    @discardableResult
    public func upsertNote(
        runId: String,
        path: String,
        body: String,
        kind: NoteKind = .item,
        enqueueSync: Bool = true
    ) throws -> RunNote {
        try db.transaction {
            let existing = try db.query(
                "SELECT id FROM run_notes WHERE run_id = ? AND path = ? AND kind = ?",
                [.text(runId), .text(path), .text(kind.rawValue)]
            ).first?.string("id")
            let now = ISO8601.string(from: Date())
            let note: RunNote

            if let existing {
                try db.run(
                    "UPDATE run_notes SET body = ?, updated_at = ? WHERE id = ?",
                    [.text(body), .text(now), .text(existing)]
                )
                note = RunNote(id: existing, runId: runId, path: path, kind: kind, body: body)
            } else {
                let id = Self.newId()
                try db.run(
                    "INSERT INTO run_notes (id, run_id, path, kind, body, created_at, updated_at) VALUES (?,?,?,?,?,?,?)",
                    [.text(id), .text(runId), .text(path), .text(kind.rawValue), .text(body), .text(now), .text(now)]
                )
                note = RunNote(id: id, runId: runId, path: path, kind: kind, body: body)
            }

            if enqueueSync {
                let revision = try nextRevision(scope: "note", key: note.id)
                try enqueue(
                    operationType: .upsertNote,
                    runId: runId,
                    payload: UpsertNotePayload(
                        noteId: note.id,
                        path: note.path,
                        kind: note.kind.rawValue,
                        body: note.body,
                        revision: revision
                    )
                )
            }
            return note
        }
    }

    @discardableResult
    public func addSpinOff(runId: String, body: String, path: String?, enqueueSync: Bool = true) throws -> RunNote {
        let id = Self.newId()
        let now = ISO8601.string(from: Date())
        return try db.transaction {
            try db.run(
                "INSERT INTO run_notes (id, run_id, path, kind, body, created_at, updated_at) VALUES (?,?,?,?,?,?,?)",
                [
                    .text(id), .text(runId), path.map { SQLValue.text($0) } ?? .null,
                    .text(NoteKind.spinOff.rawValue), .text(body), .text(now), .text(now),
                ]
            )
            let note = RunNote(id: id, runId: runId, path: path, kind: .spinOff, body: body)
            if enqueueSync {
                let revision = try nextRevision(scope: "note", key: note.id)
                try enqueue(
                    operationType: .upsertNote,
                    runId: runId,
                    payload: UpsertNotePayload(
                        noteId: note.id,
                        path: note.path,
                        kind: note.kind.rawValue,
                        body: note.body,
                        revision: revision
                    )
                )
            }
            return note
        }
    }

    // ── Sync outbox, state, and remote apply ──────────────────────────────────

    public func enqueue<Payload: Encodable>(
        operationType: SyncOperationType,
        runId: String?,
        payload: Payload,
        createdAt: Date = Date()
    ) throws {
        let data = try APIDateCodec.makeEncoder().encode(payload)
        guard let json = String(data: data, encoding: .utf8) else {
            throw InvalidRecord("Could not encode sync outbox payload for \(operationType.rawValue)")
        }
        try transaction {
            let nextSeq =
                (try db.query("SELECT COALESCE(MAX(seq), 0) + 1 AS next_seq FROM sync_outbox").first?.int("next_seq"))
                ?? 1
            try db.run(
                """
                INSERT INTO sync_outbox (id, seq, run_id, operation_type, payload, created_at)
                VALUES (?, ?, ?, ?, ?, ?)
                """,
                [
                    .text(Self.newId()),
                    .int(nextSeq),
                    runId.map { SQLValue.text($0) } ?? .null,
                    .text(operationType.rawValue),
                    .text(json),
                    .text(ISO8601.string(from: createdAt)),
                ]
            )
        }
    }

    public func syncOutboxPending(limit: Int = 200) throws -> [SyncOutboxEntry] {
        try db.query(
            """
            SELECT * FROM sync_outbox
            WHERE synced_at IS NULL
            ORDER BY seq ASC
            LIMIT ?
            """,
            [.int(max(1, limit))]
        ).map(Self.toOutboxEntry)
    }

    public func syncOutboxPendingCount() throws -> Int {
        try db.query("SELECT COUNT(*) AS total FROM sync_outbox WHERE synced_at IS NULL").first?.int("total") ?? 0
    }

    public func pendingOutboxRunIds() throws -> Set<String> {
        let rows = try db.query("SELECT DISTINCT run_id FROM sync_outbox WHERE synced_at IS NULL AND run_id IS NOT NULL")
        return Set(rows.compactMap { $0.string("run_id") })
    }

    public func markOutboxSynced(ids: [String], at timestamp: Date = Date()) throws {
        guard !ids.isEmpty else { return }
        let stamp = ISO8601.string(from: timestamp)
        try transaction {
            for id in ids {
                try db.run(
                    "UPDATE sync_outbox SET synced_at = ?, last_error = NULL WHERE id = ?",
                    [.text(stamp), .text(id)]
                )
            }
        }
    }

    public func recordOutboxFailure(ids: [String], error: String) throws {
        guard !ids.isEmpty else { return }
        try transaction {
            for id in ids {
                try db.run(
                    "UPDATE sync_outbox SET attempts = attempts + 1, last_error = ? WHERE id = ?",
                    [.text(error), .text(id)]
                )
            }
        }
    }

    public func syncState(for key: String) throws -> String? {
        try db.query("SELECT value FROM sync_state WHERE key = ?", [.text(key)]).first?.string("value")
    }

    public func setSyncState(_ value: String, for key: String) throws {
        try db.run(
            "INSERT INTO sync_state (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
            [.text(key), .text(value)]
        )
    }

    public func nextRevision(scope: String, key: String) throws -> Int64 {
        try transaction {
            let current =
                try db.query(
                    "SELECT revision FROM sync_revisions WHERE scope = ? AND item_key = ?",
                    [.text(scope), .text(key)]
                ).first?.int("revision") ?? 0
            let next = Int64(current) + 1
            try db.run(
                """
                INSERT INTO sync_revisions (scope, item_key, revision) VALUES (?, ?, ?)
                ON CONFLICT(scope, item_key) DO UPDATE SET revision = excluded.revision
                """,
                [.text(scope), .text(key), .int(Int(next))]
            )
            return next
        }
    }

    public func setMinimumRevision(_ revision: Int64, scope: String, key: String) throws {
        try transaction {
            let current = Int64(
                try db.query(
                    "SELECT revision FROM sync_revisions WHERE scope = ? AND item_key = ?",
                    [.text(scope), .text(key)]
                ).first?.int("revision") ?? 0
            )
            if revision > current {
                try db.run(
                    """
                    INSERT INTO sync_revisions (scope, item_key, revision) VALUES (?, ?, ?)
                    ON CONFLICT(scope, item_key) DO UPDATE SET revision = excluded.revision
                    """,
                    [.text(scope), .text(key), .int(Int(revision))]
                )
            }
        }
    }

    @discardableResult
    public func applyRemoteTemplate(id: String, content: String, hash: String? = nil) throws -> TemplateSource {
        try workspace.writeTemplate(id: id, content: content)
        let localHash = Self.contentHash(content)
        try db.run(
            "INSERT OR IGNORE INTO template_snapshots (hash, template_id, content) VALUES (?, ?, ?)",
            [.text(localHash), .text(id), .text(content)]
        )
        if let hash, !hash.isEmpty, hash != localHash {
            try db.run(
                "INSERT OR IGNORE INTO template_snapshots (hash, template_id, content) VALUES (?, ?, ?)",
                [.text(hash), .text(id), .text(content)]
            )
        }
        return TemplateSource(id: id, content: content, hash: hash ?? localHash)
    }

    public func applyRemoteRunSnapshot(_ snapshot: RunSnapshotDTO) throws {
        let dto = snapshot.run
        try transaction {
            let previousLatest = try latestRunID()
            try db.run(
                "INSERT OR IGNORE INTO template_snapshots (hash, template_id, content) VALUES (?, ?, ?)",
                [.text(dto.templateHash), .text(dto.templateId), .text(dto.resolvedTemplateYaml)]
            )
            let localHash = Self.contentHash(dto.resolvedTemplateYaml)
            if localHash != dto.templateHash {
                try db.run(
                    "INSERT OR IGNORE INTO template_snapshots (hash, template_id, content) VALUES (?, ?, ?)",
                    [.text(localHash), .text(dto.templateId), .text(dto.resolvedTemplateYaml)]
                )
            }
            try db.run(
                """
                INSERT INTO meeting_runs (
                    id, template_id, template_hash, started_at, duration_minutes,
                    active_path, completed_at, created_at, updated_at
                ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(id) DO UPDATE SET
                    template_id = excluded.template_id,
                    template_hash = excluded.template_hash,
                    started_at = excluded.started_at,
                    duration_minutes = excluded.duration_minutes,
                    active_path = excluded.active_path,
                    completed_at = excluded.completed_at,
                    updated_at = excluded.updated_at
                """,
                [
                    .text(dto.id),
                    .text(dto.templateId),
                    .text(dto.templateHash),
                    .text(ISO8601.string(from: dto.startedAt)),
                    try Self.storedDuration(dto.durationMinutes),
                    dto.activePath.map { SQLValue.text($0) } ?? .null,
                    dto.completedAt.map { SQLValue.text(ISO8601.string(from: $0)) } ?? .null,
                    .text(ISO8601.string(from: dto.createdAt)),
                    .text(ISO8601.string(from: dto.updatedAt)),
                ]
            )
            // Restore previous latest_run_id unless the caller explicitly updates it.
            if let previousLatest {
                try db.run("UPDATE session_state SET latest_run_id = ? WHERE singleton = 1", [.text(previousLatest)])
            }
            try db.run("DELETE FROM timing_events WHERE run_id = ?", [.text(dto.id)])
            for ev in snapshot.events.sorted(by: { $0.seq < $1.seq }) {
                try db.run(
                    """
                    INSERT OR IGNORE INTO timing_events (id, run_id, path, event_type, timestamp, created_at)
                    VALUES (?, ?, ?, ?, ?, ?)
                    """,
                    [
                        .text(ev.id),
                        .text(ev.runId),
                        .text(ev.path),
                        .text(ev.eventType),
                        .text(ISO8601.string(from: ev.timestamp)),
                        .text(ISO8601.string(from: ev.createdAt)),
                    ]
                )
            }
            try db.run("DELETE FROM run_notes WHERE run_id = ?", [.text(dto.id)])
            for note in snapshot.notes {
                try db.run(
                    """
                    INSERT OR REPLACE INTO run_notes (id, run_id, path, kind, body, created_at, updated_at)
                    VALUES (?, ?, ?, ?, ?, ?, ?)
                    """,
                    [
                        .text(note.id),
                        .text(note.runId),
                        note.path.map { SQLValue.text($0) } ?? .null,
                        .text(note.kind),
                        .text(note.body),
                        .text(ISO8601.string(from: note.createdAt)),
                        .text(ISO8601.string(from: note.updatedAt)),
                    ]
                )
                try setMinimumRevision(note.revision, scope: "note", key: note.id)
            }
            if let rollCall = snapshot.rollCall {
                let model = RollCall(present: rollCall.data.present, additional: rollCall.data.additional)
                var normalized = model
                normalized.original = rollCall.data.original
                let json = try String(data: JSONEncoder().encode(normalized), encoding: .utf8) ?? "{}"
                try db.run(
                    "INSERT INTO run_roll_call (run_id, data) VALUES (?, ?) ON CONFLICT(run_id) DO UPDATE SET data = excluded.data",
                    [.text(dto.id), .text(json)]
                )
                try setMinimumRevision(rollCall.revision, scope: "roll_call", key: dto.id)
            }
            try db.run("DELETE FROM run_ratings WHERE run_id = ?", [.text(dto.id)])
            for rating in snapshot.ratings {
                guard (1...10).contains(rating.score) else { continue }
                try db.run(
                    "INSERT OR REPLACE INTO run_ratings (run_id, path, participant, score) VALUES (?, ?, ?, ?)",
                    [.text(rating.runId), .text(rating.path), .text(rating.participant), .int(rating.score)]
                )
            }
        }
    }

    // ── Legacy import helpers ─────────────────────────────────────────────────

    func importSnapshotRaw(hash: String, templateId: String, content: String) throws {
        try db.run(
            "INSERT OR IGNORE INTO template_snapshots (hash, template_id, content) VALUES (?, ?, ?)",
            [.text(hash), .text(templateId), .text(content)]
        )
    }

    func importRunRaw(
        id: String,
        templateId: String,
        templateHash: String,
        startedAt: Date,
        durationMinutes: Int,
        activePath: String?,
        completedAt: Date?,
        createdAt: String,
        updatedAt: String
    ) throws -> Bool {
        let previousLatest = try latestRunID()
        let inserted = try db.run(
            """
            INSERT OR IGNORE INTO meeting_runs (
                id, template_id, template_hash, started_at, duration_minutes,
                active_path, completed_at, created_at, updated_at
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
            """,
            [
                .text(id),
                .text(templateId),
                .text(templateHash),
                .text(ISO8601.string(from: startedAt)),
                try Self.storedDuration(durationMinutes),
                activePath.map { SQLValue.text($0) } ?? .null,
                completedAt.map { SQLValue.text(ISO8601.string(from: $0)) } ?? .null,
                .text(createdAt),
                .text(updatedAt),
            ]
        )
        if let previousLatest {
            try db.run("UPDATE session_state SET latest_run_id = ? WHERE singleton = 1", [.text(previousLatest)])
        }
        return inserted > 0
    }

    func importEventRaw(
        id: String,
        runId: String,
        path: String,
        eventType: String,
        timestamp: Date,
        createdAt: String
    ) throws {
        try db.run(
            """
            INSERT OR IGNORE INTO timing_events (id, run_id, path, event_type, timestamp, created_at)
            VALUES (?, ?, ?, ?, ?, ?)
            """,
            [
                .text(id),
                .text(runId),
                .text(path),
                .text(eventType),
                .text(ISO8601.string(from: timestamp)),
                .text(createdAt),
            ]
        )
    }

    func importNoteRaw(
        id: String,
        runId: String,
        path: String?,
        kind: String,
        body: String,
        createdAt: String,
        updatedAt: String
    ) throws {
        try db.run(
            """
            INSERT OR IGNORE INTO run_notes (id, run_id, path, kind, body, created_at, updated_at)
            VALUES (?, ?, ?, ?, ?, ?, ?)
            """,
            [
                .text(id),
                .text(runId),
                path.map { SQLValue.text($0) } ?? .null,
                .text(kind),
                .text(body),
                .text(createdAt),
                .text(updatedAt),
            ]
        )
    }

    func importRollCallRaw(runId: String, json: String) throws {
        try db.run(
            "INSERT OR IGNORE INTO run_roll_call (run_id, data) VALUES (?, ?)",
            [.text(runId), .text(json)]
        )
    }

    func importRatingRaw(runId: String, path: String, participant: String, score: Int) throws {
        try db.run(
            "INSERT OR IGNORE INTO run_ratings (run_id, path, participant, score) VALUES (?, ?, ?, ?)",
            [.text(runId), .text(path), .text(participant), .int(score)]
        )
    }

    // ── Row mapping ───────────────────────────────────────────────────────────

    /// Lowercase UUID, preserving the existing database identifier format.
    static func newId() -> String { UUID().uuidString.lowercased() }

    private static func storedDuration(_ minutes: Int) throws -> SQLValue {
        guard minutes >= 0 else { throw InvalidRecord("Meeting duration must be nonnegative") }
        return .int(minutes)
    }

    private static func toRun(_ row: Row) throws -> MeetingRun {
        guard let id = row.string("id"),
            let templateId = row.string("template_id"),
            let templateHash = row.string("template_hash"),
            let startedAt = row.date("started_at"),
            let duration = row.int("duration_minutes"), duration >= 0
        else {
            throw InvalidRecord("meeting_runs", row: row)
        }
        let completedAt = row.date("completed_at")
        if !row.isNull("completed_at"), completedAt == nil {
            throw InvalidRecord("meeting_runs", row: row)
        }
        return MeetingRun(
            id: id,
            templateId: templateId,
            templateHash: templateHash,
            startedAt: startedAt,
            durationMinutes: duration,
            activePath: row.string("active_path"),
            completedAt: completedAt
        )
    }

    private static func toEvent(_ row: Row) throws -> TimingEvent {
        guard let id = row.string("id"),
            let runID = row.string("run_id"),
            let path = row.string("path"),
            let type = row.string("event_type").flatMap(TimingEventType.init(rawValue:)),
            let timestamp = row.date("timestamp")
        else { throw InvalidRecord("timing_events", row: row) }
        return TimingEvent(
            id: id,
            runId: runID,
            path: path,
            eventType: type,
            timestamp: timestamp
        )
    }

    private static func toNote(_ row: Row) throws -> RunNote {
        guard let id = row.string("id"),
            let runID = row.string("run_id"),
            let body = row.string("body"),
            let kind = row.string("kind").flatMap(NoteKind.init(rawValue:))
        else {
            throw InvalidRecord("run_notes", row: row)
        }
        return RunNote(
            id: id,
            runId: runID,
            path: row.string("path"),
            kind: kind,
            body: body
        )
    }

    private static func toOutboxEntry(_ row: Row) throws -> SyncOutboxEntry {
        guard let id = row.string("id"),
            let seq = row.int("seq"),
            let opRaw = row.string("operation_type"),
            let op = SyncOperationType(rawValue: opRaw),
            let payload = row.string("payload"),
            let createdAt = row.date("created_at")
        else {
            throw InvalidRecord("sync_outbox", row: row)
        }
        return SyncOutboxEntry(
            id: id,
            seq: seq,
            runId: row.string("run_id"),
            operationType: op,
            payload: payload,
            createdAt: createdAt,
            attempts: row.int("attempts") ?? 0,
            lastError: row.string("last_error"),
            syncedAt: row.date("synced_at")
        )
    }
}

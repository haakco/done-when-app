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
public final class Repository {
    public let workspace: Workspace
    private let db: Database

    public init(workspace: Workspace) throws {
        self.workspace = workspace
        self.db = try Database(path: workspace.databaseURL)
    }

    func transaction<T>(_ operation: () throws -> T) throws -> T {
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
    func allRuns() throws -> [MeetingRun] {
        try db.query("SELECT * FROM meeting_runs ORDER BY rowid DESC").map(Self.toRun)
    }

    func latestRunID() throws -> String? {
        try db.query("SELECT latest_run_id FROM session_state WHERE singleton = 1").first?.string("latest_run_id")
    }

    func deleteRun(id: String) throws {
        try transaction {
            try db.run("DELETE FROM run_ratings WHERE run_id = ?", [.text(id)])
            try db.run("DELETE FROM run_roll_call WHERE run_id = ?", [.text(id)])
            try db.run("DELETE FROM run_notes WHERE run_id = ?", [.text(id)])
            try db.run("DELETE FROM timing_events WHERE run_id = ?", [.text(id)])
            try db.run("DELETE FROM meeting_runs WHERE id = ?", [.text(id)])
        }
    }

    public func rollCall(runId: String) throws -> RollCall? {
        guard
            let data = try db.query("SELECT data FROM run_roll_call WHERE run_id = ?", [.text(runId)])
                .first?.string("data")
        else { return nil }
        return try JSONDecoder().decode(RollCall.self, from: Data(data.utf8))
    }

    public func saveRollCall(runId: String, attendance: RollCall) throws {
        let data = try JSONEncoder().encode(attendance)
        guard let json = String(data: data, encoding: .utf8) else { return }
        try db.run(
            "INSERT INTO run_roll_call (run_id, data) VALUES (?, ?) ON CONFLICT(run_id) DO UPDATE SET data = excluded.data",
            [.text(runId), .text(json)])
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

    public func saveRating(runId: String, path: String, participant: String, score: Int?) throws {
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

    public enum RunUpdate {
        case activePath(String?)
        case startedAt(Date)
        case durationMinutes(Int)
        case completedAt(Date?)
    }

    @discardableResult
    public func updateRun(id: String, _ updates: [RunUpdate]) throws -> MeetingRun? {
        var assignments = ["updated_at = ?"]
        var values: [SQLValue] = [.text(ISO8601.string(from: Date()))]
        for update in updates {
            switch update {
            case .activePath(let path):
                assignments.append("active_path = ?")
                values.append(path.map { SQLValue.text($0) } ?? .null)
            case .startedAt(let date):
                assignments.append("started_at = ?")
                values.append(.text(ISO8601.string(from: date)))
            case .durationMinutes(let minutes):
                assignments.append("duration_minutes = ?")
                values.append(try Self.storedDuration(minutes))
            case .completedAt(let date):
                assignments.append("completed_at = ?")
                values.append(date.map { SQLValue.text(ISO8601.string(from: $0)) } ?? .null)
            }
        }
        values.append(.text(id))
        try db.run("UPDATE meeting_runs SET \(assignments.joined(separator: ", ")) WHERE id = ?", values)
        return try run(id: id)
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
        timestamp: Date = Date()
    ) throws -> TimingEvent {
        let id = Self.newId()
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
        return TimingEvent(id: id, runId: runId, path: path, eventType: eventType, timestamp: timestamp)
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
    public func upsertNote(runId: String, path: String, body: String, kind: NoteKind = .item) throws -> RunNote {
        try db.transaction {
            let existing = try db.query(
                "SELECT id FROM run_notes WHERE run_id = ? AND path = ? AND kind = ?",
                [.text(runId), .text(path), .text(kind.rawValue)]
            ).first?.string("id")
            let now = ISO8601.string(from: Date())

            if let existing {
                try db.run(
                    "UPDATE run_notes SET body = ?, updated_at = ? WHERE id = ?",
                    [.text(body), .text(now), .text(existing)]
                )
                return RunNote(id: existing, runId: runId, path: path, kind: kind, body: body)
            }

            let id = Self.newId()
            try db.run(
                "INSERT INTO run_notes (id, run_id, path, kind, body, created_at, updated_at) VALUES (?,?,?,?,?,?,?)",
                [.text(id), .text(runId), .text(path), .text(kind.rawValue), .text(body), .text(now), .text(now)]
            )
            return RunNote(id: id, runId: runId, path: path, kind: kind, body: body)
        }
    }

    @discardableResult
    public func addSpinOff(runId: String, body: String, path: String?) throws -> RunNote {
        let id = Self.newId()
        let now = ISO8601.string(from: Date())
        try db.run(
            "INSERT INTO run_notes (id, run_id, path, kind, body, created_at, updated_at) VALUES (?,?,?,?,?,?,?)",
            [
                .text(id), .text(runId), path.map { SQLValue.text($0) } ?? .null,
                .text(NoteKind.spinOff.rawValue), .text(body), .text(now), .text(now),
            ]
        )
        return RunNote(id: id, runId: runId, path: path, kind: .spinOff, body: body)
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
}

import Foundation

/// Ordered operation types persisted in `sync_outbox`.
public enum SyncOperationType: String, Codable, Sendable, Equatable {
    case upsertMeetingType = "upsert_meeting_type"
    case createRun = "create_run"
    case appendEvents = "append_events"
    case upsertNote = "upsert_note"
    case upsertRollCall = "upsert_roll_call"
    case updateRatings = "update_ratings"
    case updateBounds = "update_bounds"
    case finishRun = "finish_run"
    case deleteRun = "delete_run"
}

/// One pending or completed row from `sync_outbox`.
public struct SyncOutboxEntry: Sendable, Equatable, Identifiable {
    public let id: String
    public let seq: Int
    public let runId: String?
    public let operationType: SyncOperationType
    public let payload: String
    public let createdAt: Date
    public let attempts: Int
    public let lastError: String?
    public let syncedAt: Date?

    public init(
        id: String,
        seq: Int,
        runId: String?,
        operationType: SyncOperationType,
        payload: String,
        createdAt: Date,
        attempts: Int = 0,
        lastError: String? = nil,
        syncedAt: Date? = nil
    ) {
        self.id = id
        self.seq = seq
        self.runId = runId
        self.operationType = operationType
        self.payload = payload
        self.createdAt = createdAt
        self.attempts = attempts
        self.lastError = lastError
        self.syncedAt = syncedAt
    }
}

public struct UpsertMeetingTypePayload: Codable, Sendable, Equatable {
    public let id: String
    public let title: String?
    public let yamlContent: String

    public init(id: String, title: String? = nil, yamlContent: String) {
        self.id = id
        self.title = title
        self.yamlContent = yamlContent
    }
}

public struct UpsertNotePayload: Codable, Sendable, Equatable {
    public let noteId: String
    public let path: String?
    public let kind: String
    public let body: String
    public let revision: Int64

    public init(noteId: String, path: String? = nil, kind: String, body: String, revision: Int64) {
        self.noteId = noteId
        self.path = path
        self.kind = kind
        self.body = body
        self.revision = revision
    }
}

public struct FinishRunPayload: Codable, Sendable, Equatable {
    public let completedAt: Date
    public let summary: FinishSummaryDTO

    public init(completedAt: Date, summary: FinishSummaryDTO) {
        self.completedAt = completedAt
        self.summary = summary
    }
}

public struct DeleteRunPayload: Codable, Sendable, Equatable {
    public let runId: String

    public init(runId: String) {
        self.runId = runId
    }
}

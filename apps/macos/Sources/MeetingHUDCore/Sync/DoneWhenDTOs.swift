import Foundation

/// RFC 3339 / ISO 8601 JSON coding that handles both fractional seconds and
/// whole-second timestamps emitted by Go's `time.Time`.
public enum APIDateCodec {
    public static func makeDecoder() -> JSONDecoder {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .custom { decoder in
            let container = try decoder.singleValueContainer()
            let raw = try container.decode(String.self)
            guard let date = parseDate(raw) else {
                throw DecodingError.dataCorruptedError(
                    in: container,
                    debugDescription: "Invalid ISO 8601 date string: \(raw)"
                )
            }
            return date
        }
        return decoder
    }

    public static func makeEncoder() -> JSONEncoder {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .custom { date, encoder in
            var container = encoder.singleValueContainer()
            try container.encode(formatDate(date))
        }
        return encoder
    }

    public static func parseDate(_ raw: String) -> Date? {
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = fractional.date(from: raw) { return date }

        let standard = ISO8601DateFormatter()
        standard.formatOptions = [.withInternetDateTime]
        if let date = standard.date(from: raw) { return date }

        return ISO8601.date(from: raw)
    }

    public static func formatDate(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter.string(from: date)
    }
}

public struct APIErrorEnvelopeDTO: Codable, Sendable, Equatable {
    public let error: String
    public let message: String

    public init(error: String, message: String) {
        self.error = error
        self.message = message
    }
}

public struct MeetingTypeDTO: Codable, Sendable, Equatable {
    public let id: String
    public let title: String
    public let yamlContent: String
    public let contentHash: String
    public let version: Int
    public let createdAt: Date
    public let updatedAt: Date
    public let deletedAt: Date?

    public init(
        id: String,
        title: String,
        yamlContent: String,
        contentHash: String,
        version: Int,
        createdAt: Date,
        updatedAt: Date,
        deletedAt: Date? = nil
    ) {
        self.id = id
        self.title = title
        self.yamlContent = yamlContent
        self.contentHash = contentHash
        self.version = version
        self.createdAt = createdAt
        self.updatedAt = updatedAt
        self.deletedAt = deletedAt
    }
}

public struct MeetingTypeSummaryDTO: Codable, Sendable, Equatable {
    public let id: String
    public let title: String
    public let contentHash: String
    public let version: Int
    public let createdAt: Date
    public let updatedAt: Date

    public init(id: String, title: String, contentHash: String, version: Int, createdAt: Date, updatedAt: Date) {
        self.id = id
        self.title = title
        self.contentHash = contentHash
        self.version = version
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public struct MeetingTypeListResponseDTO: Codable, Sendable, Equatable {
    public let types: [MeetingTypeSummaryDTO]
    public let serverTime: Date

    public init(types: [MeetingTypeSummaryDTO], serverTime: Date) {
        self.types = types
        self.serverTime = serverTime
    }
}

public struct MeetingTypeResponseDTO: Codable, Sendable, Equatable {
    public let type: MeetingTypeDTO
    public let serverTime: Date

    public init(type: MeetingTypeDTO, serverTime: Date) {
        self.type = type
        self.serverTime = serverTime
    }
}

public struct SaveMeetingTypeRequestDTO: Codable, Sendable, Equatable {
    public let title: String?
    public let yamlContent: String

    public init(title: String? = nil, yamlContent: String) {
        self.title = title
        self.yamlContent = yamlContent
    }
}

public struct ImportMeetingTypeItemDTO: Codable, Sendable, Equatable {
    public let id: String
    public let title: String?
    public let yamlContent: String

    public init(id: String, title: String? = nil, yamlContent: String) {
        self.id = id
        self.title = title
        self.yamlContent = yamlContent
    }
}

public struct ImportMeetingTypesRequestDTO: Codable, Sendable, Equatable {
    public let items: [ImportMeetingTypeItemDTO]

    public init(items: [ImportMeetingTypeItemDTO]) {
        self.items = items
    }
}

public struct ImportMeetingTypesResponseDTO: Codable, Sendable, Equatable {
    public let types: [MeetingTypeDTO]
    public let serverTime: Date

    public init(types: [MeetingTypeDTO], serverTime: Date) {
        self.types = types
        self.serverTime = serverTime
    }
}

public struct FinishSummaryDTO: Codable, Sendable, Equatable {
    public let actualDurationSeconds: Int64
    public let sectionElapsedSeconds: [String: Int64]
    public let leafElapsedSeconds: [String: Int64]

    public init(
        actualDurationSeconds: Int64,
        sectionElapsedSeconds: [String: Int64],
        leafElapsedSeconds: [String: Int64]
    ) {
        self.actualDurationSeconds = actualDurationSeconds
        self.sectionElapsedSeconds = sectionElapsedSeconds
        self.leafElapsedSeconds = leafElapsedSeconds
    }
}

public struct MeetingRunDTO: Codable, Sendable, Equatable {
    public let id: String
    public let templateId: String
    public let templateHash: String
    public let resolvedTemplateYaml: String
    public let startedAt: Date
    public let durationMinutes: Int
    public let activePath: String?
    public let completedAt: Date?
    public let changeSeq: Int64
    public let finishSummary: FinishSummaryDTO?
    public let createdAt: Date
    public let updatedAt: Date

    public init(
        id: String,
        templateId: String,
        templateHash: String,
        resolvedTemplateYaml: String,
        startedAt: Date,
        durationMinutes: Int,
        activePath: String? = nil,
        completedAt: Date? = nil,
        changeSeq: Int64,
        finishSummary: FinishSummaryDTO? = nil,
        createdAt: Date,
        updatedAt: Date
    ) {
        self.id = id
        self.templateId = templateId
        self.templateHash = templateHash
        self.resolvedTemplateYaml = resolvedTemplateYaml
        self.startedAt = startedAt
        self.durationMinutes = durationMinutes
        self.activePath = activePath
        self.completedAt = completedAt
        self.changeSeq = changeSeq
        self.finishSummary = finishSummary
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public struct TimingEventDTO: Codable, Sendable, Equatable {
    public let id: String
    public let runId: String
    public let seq: Int64
    public let path: String
    public let eventType: String
    public let timestamp: Date
    public let createdAt: Date

    public init(
        id: String,
        runId: String,
        seq: Int64,
        path: String,
        eventType: String,
        timestamp: Date,
        createdAt: Date
    ) {
        self.id = id
        self.runId = runId
        self.seq = seq
        self.path = path
        self.eventType = eventType
        self.timestamp = timestamp
        self.createdAt = createdAt
    }
}

public struct RunNoteDTO: Codable, Sendable, Equatable {
    public let id: String
    public let runId: String
    public let path: String?
    public let kind: String
    public let body: String
    public let revision: Int64
    public let createdAt: Date
    public let updatedAt: Date

    public init(
        id: String,
        runId: String,
        path: String? = nil,
        kind: String,
        body: String,
        revision: Int64,
        createdAt: Date,
        updatedAt: Date
    ) {
        self.id = id
        self.runId = runId
        self.path = path
        self.kind = kind
        self.body = body
        self.revision = revision
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public struct RollCallDataDTO: Codable, Sendable, Equatable {
    public let original: [String]
    public let present: [String]
    public let additional: [String]

    public init(original: [String], present: [String], additional: [String]) {
        self.original = original
        self.present = present
        self.additional = additional
    }

    public init(_ rollCall: RollCall) {
        self.original = rollCall.original
        self.present = rollCall.present
        self.additional = rollCall.additional
    }
}

public struct RunRollCallDTO: Codable, Sendable, Equatable {
    public let runId: String
    public let data: RollCallDataDTO
    public let revision: Int64
    public let updatedAt: Date

    public init(runId: String, data: RollCallDataDTO, revision: Int64, updatedAt: Date) {
        self.runId = runId
        self.data = data
        self.revision = revision
        self.updatedAt = updatedAt
    }
}

public struct RunRatingDTO: Codable, Sendable, Equatable {
    public let runId: String
    public let path: String
    public let participant: String
    public let score: Int
    public let updatedAt: Date

    public init(runId: String, path: String, participant: String, score: Int, updatedAt: Date) {
        self.runId = runId
        self.path = path
        self.participant = participant
        self.score = score
        self.updatedAt = updatedAt
    }
}

/// Encodes `score: nil` as JSON `null` so the server clears the rating.
public struct RatingUpdateDTO: Codable, Sendable, Equatable {
    public let path: String
    public let participant: String
    public let score: Int?

    public init(path: String, participant: String, score: Int?) {
        self.path = path
        self.participant = participant
        self.score = score
    }

    enum CodingKeys: String, CodingKey {
        case path
        case participant
        case score
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(path, forKey: .path)
        try container.encode(participant, forKey: .participant)
        try container.encode(score, forKey: .score)
    }
}

public struct RunSnapshotDTO: Codable, Sendable, Equatable {
    public let run: MeetingRunDTO
    public let events: [TimingEventDTO]
    public let notes: [RunNoteDTO]
    public let rollCall: RunRollCallDTO?
    public let ratings: [RunRatingDTO]
    public let serverTime: Date

    public init(
        run: MeetingRunDTO,
        events: [TimingEventDTO],
        notes: [RunNoteDTO],
        rollCall: RunRollCallDTO? = nil,
        ratings: [RunRatingDTO],
        serverTime: Date
    ) {
        self.run = run
        self.events = events
        self.notes = notes
        self.rollCall = rollCall
        self.ratings = ratings
        self.serverTime = serverTime
    }
}

public struct CreateRunRequestDTO: Codable, Sendable, Equatable {
    public let id: String
    public let templateId: String
    public let templateHash: String?
    public let resolvedTemplateYaml: String
    public let startedAt: Date
    public let durationMinutes: Int
    public let initialEventId: String
    public let initialPath: String
    public let initialTimestamp: Date?

    public init(
        id: String,
        templateId: String,
        templateHash: String? = nil,
        resolvedTemplateYaml: String,
        startedAt: Date,
        durationMinutes: Int,
        initialEventId: String,
        initialPath: String,
        initialTimestamp: Date? = nil
    ) {
        self.id = id
        self.templateId = templateId
        self.templateHash = templateHash
        self.resolvedTemplateYaml = resolvedTemplateYaml
        self.startedAt = startedAt
        self.durationMinutes = durationMinutes
        self.initialEventId = initialEventId
        self.initialPath = initialPath
        self.initialTimestamp = initialTimestamp
    }
}

public struct CreateRunResponseDTO: Codable, Sendable, Equatable {
    public let run: MeetingRunDTO
    public let events: [TimingEventDTO]
    public let serverTime: Date

    public init(run: MeetingRunDTO, events: [TimingEventDTO], serverTime: Date) {
        self.run = run
        self.events = events
        self.serverTime = serverTime
    }
}

public struct UpdateBoundsRequestDTO: Codable, Sendable, Equatable {
    public let startedAt: Date
    public let durationMinutes: Int

    public init(startedAt: Date, durationMinutes: Int) {
        self.startedAt = startedAt
        self.durationMinutes = durationMinutes
    }
}

public struct RunResponseDTO: Codable, Sendable, Equatable {
    public let run: MeetingRunDTO
    public let serverTime: Date

    public init(run: MeetingRunDTO, serverTime: Date) {
        self.run = run
        self.serverTime = serverTime
    }
}

public struct AppendEventItemDTO: Codable, Sendable, Equatable {
    public let id: String
    public let path: String
    public let eventType: String
    public let timestamp: Date

    public init(id: String, path: String, eventType: String, timestamp: Date) {
        self.id = id
        self.path = path
        self.eventType = eventType
        self.timestamp = timestamp
    }

    public init(_ event: TimingEvent) {
        self.id = event.id
        self.path = event.path
        self.eventType = event.eventType.rawValue
        self.timestamp = event.timestamp
    }
}

public struct AppendEventsRequestDTO: Codable, Sendable, Equatable {
    public let events: [AppendEventItemDTO]

    public init(events: [AppendEventItemDTO]) {
        self.events = events
    }
}

public struct AppendEventsResponseDTO: Codable, Sendable, Equatable {
    public let events: [TimingEventDTO]
    public let changeSeq: Int64
    public let serverTime: Date

    public init(events: [TimingEventDTO], changeSeq: Int64, serverTime: Date) {
        self.events = events
        self.changeSeq = changeSeq
        self.serverTime = serverTime
    }
}

public struct UpsertNoteRequestDTO: Codable, Sendable, Equatable {
    public let path: String?
    public let kind: String
    public let body: String
    public let revision: Int64

    public init(path: String? = nil, kind: String, body: String, revision: Int64) {
        self.path = path
        self.kind = kind
        self.body = body
        self.revision = revision
    }
}

public struct NoteResponseDTO: Codable, Sendable, Equatable {
    public let note: RunNoteDTO
    public let changeSeq: Int64
    public let serverTime: Date

    public init(note: RunNoteDTO, changeSeq: Int64, serverTime: Date) {
        self.note = note
        self.changeSeq = changeSeq
        self.serverTime = serverTime
    }
}

public struct UpsertRollCallRequestDTO: Codable, Sendable, Equatable {
    public let data: RollCallDataDTO
    public let revision: Int64

    public init(data: RollCallDataDTO, revision: Int64) {
        self.data = data
        self.revision = revision
    }
}

public struct RollCallResponseDTO: Codable, Sendable, Equatable {
    public let rollCall: RunRollCallDTO
    public let changeSeq: Int64
    public let serverTime: Date

    public init(rollCall: RunRollCallDTO, changeSeq: Int64, serverTime: Date) {
        self.rollCall = rollCall
        self.changeSeq = changeSeq
        self.serverTime = serverTime
    }
}

public struct UpdateRatingsRequestDTO: Codable, Sendable, Equatable {
    public let ratings: [RatingUpdateDTO]

    public init(ratings: [RatingUpdateDTO]) {
        self.ratings = ratings
    }
}

public struct RatingsResponseDTO: Codable, Sendable, Equatable {
    public let ratings: [RunRatingDTO]
    public let changeSeq: Int64
    public let serverTime: Date

    public init(ratings: [RunRatingDTO], changeSeq: Int64, serverTime: Date) {
        self.ratings = ratings
        self.changeSeq = changeSeq
        self.serverTime = serverTime
    }
}

public struct FinishRunRequestDTO: Codable, Sendable, Equatable {
    public let completedAt: Date?
    public let summary: FinishSummaryDTO

    public init(completedAt: Date? = nil, summary: FinishSummaryDTO) {
        self.completedAt = completedAt
        self.summary = summary
    }
}

public struct FinishRunResponseDTO: Codable, Sendable, Equatable {
    public let run: MeetingRunDTO
    public let didComplete: Bool
    public let serverTime: Date

    public init(run: MeetingRunDTO, didComplete: Bool, serverTime: Date) {
        self.run = run
        self.didComplete = didComplete
        self.serverTime = serverTime
    }
}

public struct RunSummaryDTO: Codable, Sendable, Equatable {
    public let id: String
    public let templateId: String
    public let templateHash: String
    public let startedAt: Date
    public let durationMinutes: Int
    public let completedAt: Date?
    public let changeSeq: Int64
    public let finishSummary: FinishSummaryDTO?

    public init(
        id: String,
        templateId: String,
        templateHash: String,
        startedAt: Date,
        durationMinutes: Int,
        completedAt: Date? = nil,
        changeSeq: Int64,
        finishSummary: FinishSummaryDTO? = nil
    ) {
        self.id = id
        self.templateId = templateId
        self.templateHash = templateHash
        self.startedAt = startedAt
        self.durationMinutes = durationMinutes
        self.completedAt = completedAt
        self.changeSeq = changeSeq
        self.finishSummary = finishSummary
    }
}

public struct LibraryTypeSummaryDTO: Codable, Sendable, Equatable {
    public let id: String
    public let title: String
    public let version: Int
    public let contentHash: String
    public let deleted: Bool
    public let runCount: Int
    public let unfinishedCount: Int
    public let completedCount: Int
    public let averageActualDurationSeconds: Double?
    public let averageSectionElapsedSeconds: [String: Double]

    public init(
        id: String,
        title: String,
        version: Int,
        contentHash: String,
        deleted: Bool,
        runCount: Int,
        unfinishedCount: Int,
        completedCount: Int,
        averageActualDurationSeconds: Double? = nil,
        averageSectionElapsedSeconds: [String: Double]
    ) {
        self.id = id
        self.title = title
        self.version = version
        self.contentHash = contentHash
        self.deleted = deleted
        self.runCount = runCount
        self.unfinishedCount = unfinishedCount
        self.completedCount = completedCount
        self.averageActualDurationSeconds = averageActualDurationSeconds
        self.averageSectionElapsedSeconds = averageSectionElapsedSeconds
    }
}

public struct LibraryViewDTO: Codable, Sendable, Equatable {
    public let latestRunId: String?
    public let current: RunSummaryDTO?
    public let unfinished: [RunSummaryDTO]
    public let completed: [RunSummaryDTO]
    public let types: [LibraryTypeSummaryDTO]
    public let serverTime: Date

    public init(
        latestRunId: String? = nil,
        current: RunSummaryDTO? = nil,
        unfinished: [RunSummaryDTO],
        completed: [RunSummaryDTO],
        types: [LibraryTypeSummaryDTO],
        serverTime: Date
    ) {
        self.latestRunId = latestRunId
        self.current = current
        self.unfinished = unfinished
        self.completed = completed
        self.types = types
        self.serverTime = serverTime
    }
}

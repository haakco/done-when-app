import Foundation

/// High-level sync status for the library and HUD footer.
public enum SyncState: Sendable, Equatable {
    case idle
    case syncing
    case synced(Date)
    case offline(pendingCount: Int)
    case signedOut(pendingCount: Int)
    case failed(message: String, pendingCount: Int)

    public var summaryText: String {
        switch self {
        case .idle: "Local"
        case .syncing: "Syncing…"
        case .synced: "Synced"
        case .offline(let count):
            count > 0 ? "Offline · \(count) queued" : "Offline"
        case .signedOut(let count):
            count > 0 ? "Signed out · \(count) queued" : "Signed out"
        case .failed(_, let count):
            count > 0 ? "Sync paused · \(count) queued" : "Sync failed"
        }
    }
}

/// Coordinates background push of `sync_outbox` operations and pull of remote
/// meeting types and runs without blocking local SQLite reads or writes.
public actor SyncEngine {
    public static let serverTimeOffsetKey = "server_time_offset_seconds"
    public static let lastSyncedAtKey = "last_synced_at"

    private let repository: Repository
    private let apiClient: DoneWhenAPIClient
    private let clock: @Sendable () -> Date
    private let onStatusChange: (@Sendable (SyncState, TimeInterval) -> Void)?
    private let onRemoteChange: (@Sendable () -> Void)?

    private var isSyncing = false
    public private(set) var state: SyncState = .idle
    public private(set) var serverTimeOffset: TimeInterval = 0

    public init(
        repository: Repository,
        apiClient: DoneWhenAPIClient,
        clock: @escaping @Sendable () -> Date = { Date() },
        onStatusChange: (@Sendable (SyncState, TimeInterval) -> Void)? = nil,
        onRemoteChange: (@Sendable () -> Void)? = nil
    ) {
        self.repository = repository
        self.apiClient = apiClient
        self.clock = clock
        self.onStatusChange = onStatusChange
        self.onRemoteChange = onRemoteChange
        if let raw = try? repository.syncState(for: Self.serverTimeOffsetKey), let saved = Double(raw) {
            self.serverTimeOffset = saved
        }
    }

    @discardableResult
    public func syncNow() async -> SyncState {
        guard !isSyncing else { return state }
        isSyncing = true
        defer { isSyncing = false }

        updateState(.syncing)
        do {
            try await flushOutbox()
            let pulledChanges = try await pullRemoteState()
            let now = clock()
            serverTimeOffset = apiClient.serverTimeOffset
            try? repository.setSyncState(String(serverTimeOffset), for: Self.serverTimeOffsetKey)
            try? repository.setSyncState(ISO8601.string(from: now), for: Self.lastSyncedAtKey)
            if pulledChanges {
                onRemoteChange?()
            }
            updateState(.synced(now))
        } catch let error as APIError {
            let pending = (try? repository.syncOutboxPendingCount()) ?? 0
            if error.isUnauthorized {
                updateState(.signedOut(pendingCount: pending))
            } else if error.isTransport {
                updateState(.offline(pendingCount: pending))
            } else {
                updateState(.failed(message: error.description, pendingCount: pending))
            }
        } catch {
            let pending = (try? repository.syncOutboxPendingCount()) ?? 0
            updateState(.failed(message: error.localizedDescription, pendingCount: pending))
        }
        return state
    }

    /// Push only pending outbox items without pulling remote state.
    public func flushOutbox() async throws {
        let decoder = APIDateCodec.makeDecoder()
        let pending = try repository.syncOutboxPending(limit: 500)
        var index = 0

        while index < pending.count {
            let entry = pending[index]

            if entry.operationType == .appendEvents, let runId = entry.runId {
                var batchEntries: [SyncOutboxEntry] = [entry]
                var batchEvents: [AppendEventItemDTO] = []
                batchEvents.append(contentsOf: try decodeEventBatch(entry.payload, decoder: decoder))

                var lookahead = index + 1
                while lookahead < pending.count,
                    pending[lookahead].operationType == .appendEvents,
                    pending[lookahead].runId == runId
                {
                    let next = pending[lookahead]
                    batchEvents.append(contentsOf: try decodeEventBatch(next.payload, decoder: decoder))
                    batchEntries.append(next)
                    lookahead += 1
                }

                let ids = batchEntries.map(\.id)
                do {
                    if !batchEvents.isEmpty {
                        let response = try await apiClient.appendEvents(runId: runId, events: batchEvents)
                        try? repository.setSyncState(
                            String(response.changeSeq),
                            for: Self.runChangeSeqKey(runId)
                        )
                    }
                    try repository.markOutboxSynced(ids: ids, at: clock())
                } catch {
                    try? repository.recordOutboxFailure(ids: ids, error: String(describing: error))
                    throw error
                }
                index = lookahead
                continue
            }

            if entry.operationType == .upsertNote, let runId = entry.runId {
                let payload = try decoder.decode(UpsertNotePayload.self, from: Data(entry.payload.utf8))
                if hasLaterPendingNoteRevision(
                    noteId: payload.noteId,
                    runId: runId,
                    after: index,
                    in: pending,
                    decoder: decoder
                ) {
                    try repository.markOutboxSynced(ids: [entry.id], at: clock())
                    index += 1
                    continue
                }
            }

            do {
                try await pushSingle(entry, decoder: decoder)
                try repository.markOutboxSynced(ids: [entry.id], at: clock())
            } catch {
                try? repository.recordOutboxFailure(ids: [entry.id], error: String(describing: error))
                throw error
            }
            index += 1
        }
    }

    /// Pull remote meeting types and runs that are missing locally or newer than local `changeSeq`.
    @discardableResult
    public func pullRemoteState() async throws -> Bool {
        var didChange = false
        let pendingRunIds = try repository.pendingOutboxRunIds()

        let typeList = try await apiClient.listMeetingTypes()
        for summary in typeList.types {
            let existingSnapshot = try repository.templateSnapshot(hash: summary.contentHash)
            let localExists = (try? repository.workspace.readTemplate(summary.id)) != nil
            if existingSnapshot == nil || !localExists {
                let full = try await apiClient.getMeetingType(id: summary.id)
                try repository.applyRemoteTemplate(
                    id: full.type.id,
                    content: full.type.yamlContent,
                    hash: full.type.contentHash
                )
                didChange = true
            }
        }

        let library = try await apiClient.getLibrary()
        var summariesById: [String: RunSummaryDTO] = [:]
        if let current = library.current { summariesById[current.id] = current }
        for item in library.unfinished { summariesById[item.id] = item }
        for item in library.completed { summariesById[item.id] = item }

        for summary in summariesById.values.sorted(by: { $0.startedAt < $1.startedAt }) {
            if pendingRunIds.contains(summary.id) { continue }
            let localRun = try repository.run(id: summary.id)
            let localChangeSeq = (try repository.syncState(for: Self.runChangeSeqKey(summary.id))).flatMap(Int64.init) ?? -1
            if localRun == nil || summary.changeSeq > localChangeSeq {
                let snapshot = try await apiClient.getRun(id: summary.id)
                try repository.applyRemoteRunSnapshot(snapshot)
                try repository.setSyncState(
                    String(snapshot.run.changeSeq),
                    for: Self.runChangeSeqKey(summary.id)
                )
                didChange = true
            }
        }

        if let latestRunId = library.latestRunId, !pendingRunIds.contains(latestRunId),
            try repository.run(id: latestRunId) != nil
        {
            if try repository.latestRunID() != latestRunId {
                try repository.setLatestRunID(latestRunId)
                didChange = true
            }
        }

        return didChange
    }

    private func pushSingle(_ entry: SyncOutboxEntry, decoder: JSONDecoder) async throws {
        let data = Data(entry.payload.utf8)
        switch entry.operationType {
        case .upsertMeetingType:
            let payload = try decoder.decode(UpsertMeetingTypePayload.self, from: data)
            _ = try await apiClient.saveMeetingType(
                id: payload.id,
                title: payload.title,
                yamlContent: payload.yamlContent
            )

        case .createRun:
            let payload = try decoder.decode(CreateRunRequestDTO.self, from: data)
            do {
                let response = try await apiClient.createRun(payload)
                try? repository.setSyncState(
                    String(response.run.changeSeq),
                    for: Self.runChangeSeqKey(payload.id)
                )
            } catch APIError.conflict {
                // Run already exists on server; treat idempotently.
                return
            }

        case .appendEvents:
            guard let runId = entry.runId else { return }
            let events = try decodeEventBatch(entry.payload, decoder: decoder)
            guard !events.isEmpty else { return }
            let response = try await apiClient.appendEvents(runId: runId, events: events)
            try? repository.setSyncState(String(response.changeSeq), for: Self.runChangeSeqKey(runId))

        case .upsertNote:
            guard let runId = entry.runId else { return }
            let payload = try decoder.decode(UpsertNotePayload.self, from: data)
            let req = UpsertNoteRequestDTO(
                path: payload.path,
                kind: payload.kind,
                body: payload.body,
                revision: payload.revision
            )
            let response = try await apiClient.upsertNote(runId: runId, noteId: payload.noteId, request: req)
            try? repository.setSyncState(String(response.changeSeq), for: Self.runChangeSeqKey(runId))

        case .upsertRollCall:
            guard let runId = entry.runId else { return }
            let payload = try decoder.decode(UpsertRollCallRequestDTO.self, from: data)
            let response = try await apiClient.upsertRollCall(runId: runId, request: payload)
            try? repository.setSyncState(String(response.changeSeq), for: Self.runChangeSeqKey(runId))

        case .updateRatings:
            guard let runId = entry.runId else { return }
            let payload = try decoder.decode(UpdateRatingsRequestDTO.self, from: data)
            let response = try await apiClient.updateRatings(runId: runId, request: payload)
            try? repository.setSyncState(String(response.changeSeq), for: Self.runChangeSeqKey(runId))

        case .updateBounds:
            guard let runId = entry.runId else { return }
            let payload = try decoder.decode(UpdateBoundsRequestDTO.self, from: data)
            let response = try await apiClient.updateBounds(runId: runId, request: payload)
            try? repository.setSyncState(String(response.run.changeSeq), for: Self.runChangeSeqKey(runId))

        case .finishRun:
            guard let runId = entry.runId else { return }
            let payload = try decoder.decode(FinishRunPayload.self, from: data)
            let req = FinishRunRequestDTO(completedAt: payload.completedAt, summary: payload.summary)
            let response = try await apiClient.finishRun(runId: runId, request: req)
            try? repository.setSyncState(String(response.run.changeSeq), for: Self.runChangeSeqKey(runId))

        case .deleteRun:
            let payload = try decoder.decode(DeleteRunPayload.self, from: data)
            do {
                try await apiClient.deleteRun(id: payload.runId)
            } catch APIError.notFound {
                return
            }
        }
    }

    private func decodeEventBatch(_ raw: String, decoder: JSONDecoder) throws -> [AppendEventItemDTO] {
        let data = Data(raw.utf8)
        if let list = try? decoder.decode([AppendEventItemDTO].self, from: data) {
            return list
        }
        return [try decoder.decode(AppendEventItemDTO.self, from: data)]
    }

    private func hasLaterPendingNoteRevision(
        noteId: String,
        runId: String,
        after startIndex: Int,
        in entries: [SyncOutboxEntry],
        decoder: JSONDecoder
    ) -> Bool {
        for candidate in entries.dropFirst(startIndex + 1) where candidate.runId == runId {
            if candidate.operationType == .finishRun || candidate.operationType == .deleteRun {
                return false
            }
            if candidate.operationType == .upsertNote,
                let payload = try? decoder.decode(UpsertNotePayload.self, from: Data(candidate.payload.utf8)),
                payload.noteId == noteId
            {
                return true
            }
        }
        return false
    }

    private func updateState(_ next: SyncState) {
        state = next
        onStatusChange?(next, serverTimeOffset)
    }

    static func runChangeSeqKey(_ runId: String) -> String {
        "run_change_seq:\(runId)"
    }
}

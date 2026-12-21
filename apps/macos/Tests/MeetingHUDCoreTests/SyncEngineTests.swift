import Foundation
import Testing

@testable import MeetingHUDCore

private final class FakeSyncServer: @unchecked Sendable {
    private let lock = NSLock()
    var online = false
    var failNextEventBatchOnce = false
    var eventBatchesReceived: [[AppendEventItemDTO]] = []
    var persistedEventsById: [String: TimingEventDTO] = [:]
    var persistedEventOrder: [String] = []
    var createdRuns: [String: MeetingRunDTO] = [:]
    var notesById: [String: RunNoteDTO] = [:]
    var rollCallsByRun: [String: RunRollCallDTO] = [:]
    var ratingsByKey: [String: RunRatingDTO] = [:]
    var remoteTypes: [String: MeetingTypeDTO] = [:]
    var remoteRuns: [String: RunSnapshotDTO] = [:]
    var latestRunId: String?
    let serverTime: Date
    private var nextSeq: Int64 = 1

    init(serverTime: Date) {
        self.serverTime = serverTime
    }

    func handle(_ request: URLRequest, body: Data?) throws -> (HTTPURLResponse, Data) {
        let url = request.url!
        if !online {
            throw URLError(.notConnectedToInternet)
        }
        let path = url.path
        let method = request.httpMethod ?? "GET"
        let decoder = APIDateCodec.makeDecoder()
        let encoder = APIDateCodec.makeEncoder()

        lock.lock()
        defer { lock.unlock() }

        if method == "GET" && path == "/api/v1/meeting-types" {
            let summaries = remoteTypes.values.map {
                MeetingTypeSummaryDTO(
                    id: $0.id,
                    title: $0.title,
                    contentHash: $0.contentHash,
                    version: $0.version,
                    createdAt: $0.createdAt,
                    updatedAt: $0.updatedAt
                )
            }
            let data = try encoder.encode(MeetingTypeListResponseDTO(types: summaries, serverTime: serverTime))
            return (HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!, data)
        }

        if method == "GET" && path.hasPrefix("/api/v1/meeting-types/") {
            let id = String(path.dropFirst("/api/v1/meeting-types/".count))
            guard let mt = remoteTypes[id] else {
                return FakeServerURLProtocol.jsonResponse(
                    url: url, statusCode: 404, body: #"{"error":"not_found","message":"missing"}"#
                )
            }
            let data = try encoder.encode(MeetingTypeResponseDTO(type: mt, serverTime: serverTime))
            return (HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!, data)
        }

        if method == "GET" && path == "/api/v1/library" {
            let all = (Array(createdRuns.values) + remoteRuns.values.map(\.run))
            var deduped: [String: MeetingRunDTO] = [:]
            for run in all { deduped[run.id] = run }
            let summaries = deduped.values.map {
                RunSummaryDTO(
                    id: $0.id,
                    templateId: $0.templateId,
                    templateHash: $0.templateHash,
                    startedAt: $0.startedAt,
                    durationMinutes: $0.durationMinutes,
                    completedAt: $0.completedAt,
                    changeSeq: $0.changeSeq,
                    finishSummary: $0.finishSummary
                )
            }
            let view = LibraryViewDTO(
                latestRunId: latestRunId,
                current: summaries.first { $0.id == latestRunId && $0.completedAt == nil },
                unfinished: summaries.filter { $0.completedAt == nil },
                completed: summaries.filter { $0.completedAt != nil },
                types: [],
                serverTime: serverTime
            )
            let data = try encoder.encode(view)
            return (HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!, data)
        }

        if method == "POST" && path == "/api/v1/meeting-runs" {
            let req = try decoder.decode(CreateRunRequestDTO.self, from: body ?? Data())
            let run = MeetingRunDTO(
                id: req.id,
                templateId: req.templateId,
                templateHash: req.templateHash ?? Repository.contentHash(req.resolvedTemplateYaml),
                resolvedTemplateYaml: req.resolvedTemplateYaml,
                startedAt: req.startedAt,
                durationMinutes: req.durationMinutes,
                activePath: req.initialPath,
                completedAt: nil,
                changeSeq: 1,
                createdAt: serverTime,
                updatedAt: serverTime
            )
            createdRuns[req.id] = run
            latestRunId = req.id
            let ev = TimingEventDTO(
                id: req.initialEventId,
                runId: req.id,
                seq: nextSeq,
                path: req.initialPath,
                eventType: "activated",
                timestamp: req.initialTimestamp ?? req.startedAt,
                createdAt: serverTime
            )
            nextSeq += 1
            if persistedEventsById[ev.id] == nil {
                persistedEventsById[ev.id] = ev
                persistedEventOrder.append(ev.id)
            }
            let data = try encoder.encode(
                CreateRunResponseDTO(run: run, events: [ev], serverTime: serverTime)
            )
            return (HTTPURLResponse(url: url, statusCode: 201, httpVersion: nil, headerFields: nil)!, data)
        }

        if method == "POST" && path.hasSuffix("/events") {
            let trimmed = path.dropFirst("/api/v1/meeting-runs/".count).dropLast("/events".count)
            let runId = String(trimmed)
            let req = try decoder.decode(AppendEventsRequestDTO.self, from: body ?? Data())
            eventBatchesReceived.append(req.events)

            var out: [TimingEventDTO] = []
            for item in req.events {
                if let existing = persistedEventsById[item.id] {
                    out.append(existing)
                    continue
                }
                let ev = TimingEventDTO(
                    id: item.id,
                    runId: runId,
                    seq: nextSeq,
                    path: item.path,
                    eventType: item.eventType,
                    timestamp: item.timestamp,
                    createdAt: serverTime
                )
                nextSeq += 1
                persistedEventsById[item.id] = ev
                persistedEventOrder.append(item.id)
                out.append(ev)
            }

            if failNextEventBatchOnce {
                failNextEventBatchOnce = false
                return FakeServerURLProtocol.jsonResponse(
                    url: url, statusCode: 500, body: #"{"error":"transient","message":"retry me"}"#
                )
            }

            let data = try encoder.encode(
                AppendEventsResponseDTO(events: out, changeSeq: nextSeq, serverTime: serverTime)
            )
            return (HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!, data)
        }

        if method == "PUT" && path.contains("/notes/") {
            let remainder = path.dropFirst("/api/v1/meeting-runs/".count)
            let parts = remainder.split(separator: "/")
            let runId = String(parts[0])
            let noteId = String(parts[2])
            let req = try decoder.decode(UpsertNoteRequestDTO.self, from: body ?? Data())
            let note = RunNoteDTO(
                id: noteId,
                runId: runId,
                path: req.path,
                kind: req.kind,
                body: req.body,
                revision: req.revision,
                createdAt: serverTime,
                updatedAt: serverTime
            )
            notesById[noteId] = note
            let data = try encoder.encode(NoteResponseDTO(note: note, changeSeq: nextSeq, serverTime: serverTime))
            nextSeq += 1
            return (HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!, data)
        }

        if method == "POST" && path.hasSuffix("/finish") {
            let runId = String(path.dropFirst("/api/v1/meeting-runs/".count).dropLast("/finish".count))
            let req = try decoder.decode(FinishRunRequestDTO.self, from: body ?? Data())
            let base = createdRuns[runId]!
            let finished = MeetingRunDTO(
                id: base.id,
                templateId: base.templateId,
                templateHash: base.templateHash,
                resolvedTemplateYaml: base.resolvedTemplateYaml,
                startedAt: base.startedAt,
                durationMinutes: base.durationMinutes,
                activePath: base.activePath,
                completedAt: req.completedAt ?? serverTime,
                changeSeq: nextSeq,
                finishSummary: req.summary,
                createdAt: base.createdAt,
                updatedAt: serverTime
            )
            nextSeq += 1
            createdRuns[runId] = finished
            let data = try encoder.encode(
                FinishRunResponseDTO(run: finished, didComplete: true, serverTime: serverTime)
            )
            return (HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!, data)
        }

        if method == "GET" && path.hasPrefix("/api/v1/meeting-runs/") {
            let runId = String(path.dropFirst("/api/v1/meeting-runs/".count))
            if let snapshot = remoteRuns[runId] {
                let data = try encoder.encode(snapshot)
                return (HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!, data)
            }
            if let run = createdRuns[runId] {
                let events = persistedEventOrder.compactMap { persistedEventsById[$0] }.filter { $0.runId == runId }
                let notes = notesById.values.filter { $0.runId == runId }
                let snap = RunSnapshotDTO(
                    run: run,
                    events: events,
                    notes: Array(notes),
                    rollCall: rollCallsByRun[runId],
                    ratings: Array(ratingsByKey.values.filter { $0.runId == runId }),
                    serverTime: serverTime
                )
                let data = try encoder.encode(snap)
                return (HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!, data)
            }
        }

        return FakeServerURLProtocol.jsonResponse(
            url: url, statusCode: 404, body: #"{"error":"not_found","message":"unhandled route"}"#
        )
    }
}

@Suite("Sync engine and outbox")
@MainActor
struct SyncEngineTests {
    @Test func offlineRunUploadsAllEventsInExactOrderOnReconnect() async throws {
        let localNow = Date(timeIntervalSince1970: 1_800_000_000)
        let serverNow = localNow.addingTimeInterval(42)
        let server = FakeSyncServer(serverTime: serverNow)
        let host = "sync-offline-\(UUID().uuidString.lowercased()).donewhen.invalid"
        defer { FakeServerURLProtocol.removeHandler(host: host) }

        let session = FakeServerURLProtocol.makeSession(host: host) { request, body in
            try server.handle(request, body: body)
        }

        try await withAsyncFixture(now: localNow) { store, repository, _ in
            store.setActivePath("s/b")
            store.completeActiveAndAdvance()
            store.upsertNote(path: "s/a", body: "Draft 1")
            store.upsertNote(path: "s/a", body: "Draft 2")
            _ = try store.finish()
            let runId = try #require(store.run?.id)
            let localEventIds = try repository.events(runId: runId).map(\.id)

            let apiClient = DoneWhenAPIClient(
                baseURL: URL(string: "https://\(host)")!,
                session: session,
                tokenProvider: { "test-token" },
                clock: { localNow }
            )
            let engine = SyncEngine(repository: repository, apiClient: apiClient, clock: { localNow })

            // Offline sync leaves outbox intact.
            let offlineState = await engine.syncNow()
            if case .offline(let pending) = offlineState {
                #expect(pending > 0)
            } else {
                Issue.record("Expected offline state, got \(offlineState)")
            }

            // Reconnect uploads every event in exact order and tracks serverTime offset.
            server.online = true
            let syncedState = await engine.syncNow()
            if case .synced = syncedState {
                #expect(server.persistedEventOrder == localEventIds)
                #expect(try repository.syncOutboxPendingCount() == 0)
                #expect(server.createdRuns[runId]?.completedAt != nil)
                #expect(server.notesById.values.first?.body == "Draft 2")
                #expect(server.notesById.values.first?.revision == 2)
                let offset = await engine.serverTimeOffset
                #expect(abs(offset - 42) < 0.001)
            } else {
                Issue.record("Expected synced state, got \(syncedState)")
            }
        }
    }

    @Test func retriedEventBatchWritesOnceIdempotently() async throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let server = FakeSyncServer(serverTime: now)
        server.online = true
        server.failNextEventBatchOnce = true
        let host = "sync-retry-\(UUID().uuidString.lowercased()).donewhen.invalid"
        defer { FakeServerURLProtocol.removeHandler(host: host) }

        let session = FakeServerURLProtocol.makeSession(host: host) { request, body in
            try server.handle(request, body: body)
        }

        try await withAsyncFixture(now: now) { store, repository, _ in
            store.setActivePath("s/b")
            let runId = try #require(store.run?.id)
            let expectedIds = try repository.events(runId: runId).map(\.id)

            let apiClient = DoneWhenAPIClient(
                baseURL: URL(string: "https://\(host)")!,
                session: session,
                tokenProvider: { "test-token" },
                clock: { now }
            )
            let engine = SyncEngine(repository: repository, apiClient: apiClient, clock: { now })

            let first = await engine.syncNow()
            if case .failed = first {
                // First attempt returned 500 AFTER persisting events.
            } else {
                Issue.record("Expected failed state on simulated 500, got \(first)")
            }

            let second = await engine.syncNow()
            if case .synced = second {
                #expect(server.persistedEventOrder == expectedIds)
                #expect(server.eventBatchesReceived.count == 2)
                #expect(try repository.syncOutboxPendingCount() == 0)
            } else {
                Issue.record("Expected synced state on retry, got \(second)")
            }
        }
    }

    @Test func remoteRunAppearsLocallyAfterPull() async throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let server = FakeSyncServer(serverTime: now)
        server.online = true
        let host = "sync-pull-\(UUID().uuidString.lowercased()).donewhen.invalid"
        defer { FakeServerURLProtocol.removeHandler(host: host) }

        let remoteYaml = """
            title: Web Meeting
            durationMinutes: 25
            sections:
              - slug: intro
                title: Intro
                todos:
                  - slug: hello
                    title: Say hello
            """
        let remoteHash = Repository.contentHash(remoteYaml)
        server.remoteTypes["web-meeting"] = MeetingTypeDTO(
            id: "web-meeting",
            title: "Web Meeting",
            yamlContent: remoteYaml,
            contentHash: remoteHash,
            version: 1,
            createdAt: now,
            updatedAt: now
        )
        let remoteRunId = "remote-run-123"
        server.latestRunId = remoteRunId
        server.remoteRuns[remoteRunId] = RunSnapshotDTO(
            run: MeetingRunDTO(
                id: remoteRunId,
                templateId: "web-meeting",
                templateHash: remoteHash,
                resolvedTemplateYaml: remoteYaml,
                startedAt: now,
                durationMinutes: 25,
                activePath: "intro/hello",
                completedAt: nil,
                changeSeq: 3,
                createdAt: now,
                updatedAt: now
            ),
            events: [
                TimingEventDTO(
                    id: "remote-ev-1",
                    runId: remoteRunId,
                    seq: 1,
                    path: "intro/hello",
                    eventType: "activated",
                    timestamp: now,
                    createdAt: now
                )
            ],
            notes: [
                RunNoteDTO(
                    id: "remote-note-1",
                    runId: remoteRunId,
                    path: "intro/hello",
                    kind: "item",
                    body: "Created on web",
                    revision: 2,
                    createdAt: now,
                    updatedAt: now
                )
            ],
            rollCall: nil,
            ratings: [],
            serverTime: now
        )

        let session = FakeServerURLProtocol.makeSession(host: host) { request, body in
            try server.handle(request, body: body)
        }

        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let workspace = Workspace(root: root)
        let store = MeetingStore(clock: { now })
        store.initialize(workspace: workspace)
        let repository = try #require(store.repository)

        let apiClient = DoneWhenAPIClient(
            baseURL: URL(string: "https://\(host)")!,
            session: session,
            tokenProvider: { "test-token" },
            clock: { now }
        )
        let engine = SyncEngine(repository: repository, apiClient: apiClient, clock: { now })

        let state = await engine.syncNow()
        if case .synced = state {
            store.reloadFromRepository()
            #expect(store.availableTemplates.contains("web-meeting"))
            #expect(store.runs.contains { $0.id == remoteRunId })
            #expect(try repository.notes(runId: remoteRunId).first?.body == "Created on web")
        } else {
            Issue.record("Expected synced state, got \(state)")
        }
    }

    private func withAsyncFixture(
        now: Date,
        _ body: (MeetingStore, Repository, Workspace) async throws -> Void
    ) async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let workspace = Workspace(root: root)
        try workspace.ensureDirectories()
        try """
        title: Test
        durationMinutes: 60
        sections:
          - slug: s
            title: Discussion
            todos:
              - slug: a
                title: First
              - slug: b
                title: Second
        """.write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
        let store = MeetingStore(clock: { now })
        store.initialize(workspace: workspace)
        store.startNewRun(templateId: "test")
        try await body(store, try #require(store.repository), workspace)
    }
}

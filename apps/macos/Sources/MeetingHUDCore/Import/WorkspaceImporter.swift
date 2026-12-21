import Foundation

public enum WorkspaceImportError: Error, Sendable, Equatable, CustomStringConvertible {
    case folderNotFound(String)
    case unreadableDirectory(String)
    case templateNotFound(String)

    public var description: String {
        switch self {
        case .folderNotFound(let path): "Import folder not found: \(path)"
        case .unreadableDirectory(let reason): "Could not read import folder: \(reason)"
        case .templateNotFound(let id): "Meeting type not found for export: \(id)"
        }
    }
}

/// Summary of one folder import run.
public struct WorkspaceImportResult: Sendable, Equatable {
    public let importedTypes: [String]
    public let importedRuns: [String]
    public let skippedRuns: [String]

    public init(importedTypes: [String], importedRuns: [String], skippedRuns: [String]) {
        self.importedTypes = importedTypes
        self.importedRuns = importedRuns
        self.skippedRuns = skippedRuns
    }
}

/// Imports legacy `meetings/*.yaml` (`.yaml` wins over `.yml`) and
/// `meeting-hud.db` into the local repository and `sync_outbox` idempotently.
public enum WorkspaceImporter {
    public static func importFolder(_ folderURL: URL, into repository: Repository) throws -> WorkspaceImportResult {
        let fm = FileManager.default
        var isDir: ObjCBool = false
        guard fm.fileExists(atPath: folderURL.path(percentEncoded: false), isDirectory: &isDir), isDir.boolValue else {
            throw WorkspaceImportError.folderNotFound(folderURL.path(percentEncoded: false))
        }

        let (meetingsDir, databaseURL) = resolveLocations(from: folderURL, fileManager: fm)
        var importedTypes: [String] = []
        var templatesById: [String: String] = [:]

        if fm.fileExists(atPath: meetingsDir.path(percentEncoded: false), isDirectory: &isDir), isDir.boolValue {
            let discovered = try discoverTemplateFiles(in: meetingsDir, fileManager: fm)
            for (id, fileURL) in discovered {
                let yaml = try String(contentsOf: fileURL, encoding: .utf8)
                templatesById[id] = yaml
                let parsedTitle = (try? parseMeetingYaml(yaml).get())?.title
                let existing = try? repository.workspace.readTemplate(id)
                let hash = Repository.contentHash(yaml)
                let hasSnapshot = (try repository.templateSnapshot(hash: hash)) != nil

                if existing != yaml || !hasSnapshot {
                    try repository.applyRemoteTemplate(id: id, content: yaml, hash: hash)
                    try repository.enqueueMeetingType(id: id, title: parsedTitle, yamlContent: yaml)
                    importedTypes.append(id)
                }
            }
        }

        var importedRuns: [String] = []
        var skippedRuns: [String] = []

        if fm.fileExists(atPath: databaseURL.path(percentEncoded: false)) {
            let result = try importDatabase(
                at: databaseURL,
                templatesById: templatesById,
                into: repository
            )
            importedRuns = result.imported
            skippedRuns = result.skipped
        }

        return WorkspaceImportResult(
            importedTypes: importedTypes.sorted(),
            importedRuns: importedRuns,
            skippedRuns: skippedRuns
        )
    }

    /// Export one meeting type YAML file to the requested destination URL.
    public static func exportMeetingType(id: String, from repository: Repository, to destinationURL: URL) throws {
        guard let yaml = try? repository.workspace.readTemplate(id) else {
            throw WorkspaceImportError.templateNotFound(id)
        }
        try yaml.write(to: destinationURL, atomically: true, encoding: .utf8)
    }

    /// Resolve `(meetingsDir, databaseURL)` whether the user picked the workspace
    /// root or its `meetings/` subfolder directly.
    private static func resolveLocations(from folderURL: URL, fileManager: FileManager) -> (URL, URL) {
        let nestedMeetings = folderURL.appending(path: "meetings")
        var isDir: ObjCBool = false
        if fileManager.fileExists(atPath: nestedMeetings.path(percentEncoded: false), isDirectory: &isDir),
            isDir.boolValue
        {
            return (nestedMeetings, folderURL.appending(path: "meeting-hud.db"))
        }
        if folderURL.lastPathComponent == "meetings" {
            let parent = folderURL.deletingLastPathComponent()
            return (folderURL, parent.appending(path: "meeting-hud.db"))
        }
        return (folderURL, folderURL.appending(path: "meeting-hud.db"))
    }

    /// Discover `*.yaml` and `*.yml` files, giving `.yaml` precedence over `.yml`
    /// when both exist for the same filename stem.
    static func discoverTemplateFiles(in directory: URL, fileManager: FileManager = .default) throws -> [(String, URL)]
    {
        let contents: [URL]
        do {
            contents = try fileManager.contentsOfDirectory(
                at: directory,
                includingPropertiesForKeys: [.isRegularFileKey]
            )
        } catch {
            throw WorkspaceImportError.unreadableDirectory(error.localizedDescription)
        }

        var selected: [String: URL] = [:]
        for url in contents {
            let ext = url.pathExtension.lowercased()
            guard ext == "yaml" || ext == "yml" else { continue }
            guard (try? url.resourceValues(forKeys: [.isRegularFileKey]).isRegularFile) == true else { continue }
            let stem = url.deletingPathExtension().lastPathComponent
            if let current = selected[stem] {
                if current.pathExtension.lowercased() == "yml" && ext == "yaml" {
                    selected[stem] = url
                }
            } else {
                selected[stem] = url
            }
        }
        return selected.keys.sorted().compactMap { key in selected[key].map { (key, $0) } }
    }

    private static func importDatabase(
        at databaseURL: URL,
        templatesById: [String: String],
        into repository: Repository
    ) throws -> (imported: [String], skipped: [String]) {
        let source = try Database(readOnlyPath: databaseURL)
        let snapshots = try readSnapshots(from: source)

        var imported: [String] = []
        var skipped: [String] = []

        let runRows = try source.query("SELECT * FROM meeting_runs ORDER BY rowid ASC")
        for row in runRows {
            guard let id = row.string("id"),
                let templateId = row.string("template_id"),
                let templateHash = row.string("template_hash"),
                let startedAt = row.date("started_at"),
                let durationMinutes = row.int("duration_minutes"), durationMinutes >= 0
            else { continue }

            let activePath = row.string("active_path")
            let completedAt = row.date("completed_at")
            let createdAt = row.string("created_at") ?? ISO8601.string(from: startedAt)
            let updatedAt = row.string("updated_at") ?? createdAt

            let snapshotYaml = snapshots[templateHash] ?? templatesById[templateId] ?? ""

            let eventRows = try source.query(
                "SELECT * FROM timing_events WHERE run_id = ? ORDER BY rowid ASC",
                [.text(id)]
            )
            let noteRows = try source.query(
                "SELECT * FROM run_notes WHERE run_id = ? ORDER BY rowid ASC",
                [.text(id)]
            )
            let rollCallRow = try source.query(
                "SELECT data FROM run_roll_call WHERE run_id = ?",
                [.text(id)]
            ).first
            let ratingRows = try source.query(
                "SELECT path, participant, score FROM run_ratings WHERE run_id = ?",
                [.text(id)]
            )

            let didInsert = try repository.transaction {
                if !snapshotYaml.isEmpty {
                    try repository.importSnapshotRaw(hash: templateHash, templateId: templateId, content: snapshotYaml)
                }

                let inserted = try repository.importRunRaw(
                    id: id,
                    templateId: templateId,
                    templateHash: templateHash,
                    startedAt: startedAt,
                    durationMinutes: durationMinutes,
                    activePath: activePath,
                    completedAt: completedAt,
                    createdAt: createdAt,
                    updatedAt: updatedAt
                )
                guard inserted else { return false }

                var parsedEvents: [TimingEvent] = []
                for evRow in eventRows {
                    guard let evId = evRow.string("id"),
                        let path = evRow.string("path"),
                        let eventTypeRaw = evRow.string("event_type"),
                        let eventType = TimingEventType(rawValue: eventTypeRaw),
                        let timestamp = evRow.date("timestamp")
                    else { continue }
                    let evCreated = evRow.string("created_at") ?? ISO8601.string(from: timestamp)
                    try repository.importEventRaw(
                        id: evId,
                        runId: id,
                        path: path,
                        eventType: eventTypeRaw,
                        timestamp: timestamp,
                        createdAt: evCreated
                    )
                    parsedEvents.append(
                        TimingEvent(id: evId, runId: id, path: path, eventType: eventType, timestamp: timestamp)
                    )
                }

                var parsedNotes: [RunNote] = []
                for noteRow in noteRows {
                    guard let noteId = noteRow.string("id"),
                        let kindRaw = noteRow.string("kind"),
                        let kind = NoteKind(rawValue: kindRaw),
                        let body = noteRow.string("body")
                    else { continue }
                    let notePath = noteRow.string("path")
                    let noteCreated = noteRow.string("created_at") ?? createdAt
                    let noteUpdated = noteRow.string("updated_at") ?? noteCreated
                    try repository.importNoteRaw(
                        id: noteId,
                        runId: id,
                        path: notePath,
                        kind: kindRaw,
                        body: body,
                        createdAt: noteCreated,
                        updatedAt: noteUpdated
                    )
                    parsedNotes.append(RunNote(id: noteId, runId: id, path: notePath, kind: kind, body: body))
                }

                var parsedRollCall: RollCall?
                if let json = rollCallRow?.string("data") {
                    try repository.importRollCallRaw(runId: id, json: json)
                    parsedRollCall = try? JSONDecoder().decode(RollCall.self, from: Data(json.utf8))
                }

                var ratingUpdates: [RatingUpdateDTO] = []
                for rRow in ratingRows {
                    guard let path = rRow.string("path"),
                        let participant = rRow.string("participant"),
                        let score = rRow.int("score"), (1...10).contains(score)
                    else { continue }
                    try repository.importRatingRaw(runId: id, path: path, participant: participant, score: score)
                    ratingUpdates.append(RatingUpdateDTO(path: path, participant: participant, score: score))
                }

                // Queue idempotent upload for the imported run if it has an initial event and template YAML.
                if let firstEvent = parsedEvents.first, !snapshotYaml.isEmpty {
                    let runModel = MeetingRun(
                        id: id,
                        templateId: templateId,
                        templateHash: templateHash,
                        startedAt: startedAt,
                        durationMinutes: durationMinutes,
                        activePath: activePath,
                        completedAt: completedAt
                    )
                    try repository.enqueueCreateRun(
                        run: runModel,
                        resolvedTemplateYaml: snapshotYaml,
                        initialEvent: firstEvent
                    )
                    let remainingEvents = Array(parsedEvents.dropFirst()).map(AppendEventItemDTO.init)
                    if !remainingEvents.isEmpty {
                        try repository.enqueue(
                            operationType: .appendEvents,
                            runId: id,
                            payload: remainingEvents
                        )
                    }
                    for note in parsedNotes {
                        let rev = try repository.nextRevision(scope: "note", key: note.id)
                        try repository.enqueue(
                            operationType: .upsertNote,
                            runId: id,
                            payload: UpsertNotePayload(
                                noteId: note.id,
                                path: note.path,
                                kind: note.kind.rawValue,
                                body: note.body,
                                revision: rev
                            )
                        )
                    }
                    if let parsedRollCall {
                        let rev = try repository.nextRevision(scope: "roll_call", key: id)
                        try repository.enqueue(
                            operationType: .upsertRollCall,
                            runId: id,
                            payload: UpsertRollCallRequestDTO(data: RollCallDataDTO(parsedRollCall), revision: rev)
                        )
                    }
                    if !ratingUpdates.isEmpty {
                        try repository.enqueue(
                            operationType: .updateRatings,
                            runId: id,
                            payload: UpdateRatingsRequestDTO(ratings: ratingUpdates)
                        )
                    }
                    if let completedAt {
                        let actualSeconds = max(0, Int64(completedAt.timeIntervalSince(startedAt).rounded()))
                        try repository.enqueueFinishRun(
                            runId: id,
                            completedAt: completedAt,
                            summary: FinishSummaryDTO(
                                actualDurationSeconds: actualSeconds,
                                sectionElapsedSeconds: [:],
                                leafElapsedSeconds: [:]
                            )
                        )
                    }
                }
                return true
            }

            if didInsert {
                imported.append(id)
            } else {
                skipped.append(id)
            }
        }

        return (imported, skipped)
    }

    private static func readSnapshots(from database: Database) throws -> [String: String] {
        guard
            let rows = try? database.query("SELECT hash, content FROM template_snapshots")
        else { return [:] }
        var map: [String: String] = [:]
        for row in rows {
            if let hash = row.string("hash"), let content = row.string("content") {
                map[hash] = content
            }
        }
        return map
    }
}

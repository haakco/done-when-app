import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Workspace import and export")
@MainActor
struct WorkspaceImporterTests {
    @Test func importsYamlPrecedencePreservesOrderAndIsIdempotent() throws {
        let sourceRoot = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let targetRoot = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer {
            try? FileManager.default.removeItem(at: sourceRoot)
            try? FileManager.default.removeItem(at: targetRoot)
        }

        let sourceWorkspace = Workspace(root: sourceRoot)
        try sourceWorkspace.ensureDirectories()

        let standupYaml = """
            title: Daily Standup (YAML)
            participants: [Alice, Bob, Carol, Dave, Eve]
            durationMinutes: 15
            sections:
              - slug: round
                title: Go around
                todos:
                  - kind: participants
                    order: random
            """
        let standupYml = """
            title: Daily Standup (YML - should lose)
            durationMinutes: 15
            sections:
              - slug: round
                title: Old
                todos:
                  - slug: item
                    title: Old item
            """
        try standupYml.write(
            to: sourceWorkspace.meetingsDirectory.appending(path: "daily.yml"),
            atomically: true,
            encoding: .utf8
        )
        try standupYaml.write(
            to: sourceWorkspace.meetingsDirectory.appending(path: "daily.yaml"),
            atomically: true,
            encoding: .utf8
        )

        let sourceStore = MeetingStore(clock: { Date(timeIntervalSince1970: 1_800_000_000) })
        sourceStore.initialize(workspace: sourceWorkspace)
        sourceStore.startNewRun(templateId: "daily")
        let sourceRun = try #require(sourceStore.run)
        let expectedParticipantOrder = try #require(sourceStore.template?.sections.first?.items.map(\.slug))
        sourceStore.upsertNote(path: sourceRun.activePath ?? "round/alice", body: "Standup note")

        let targetWorkspace = Workspace(root: targetRoot)
        let targetStore = MeetingStore(clock: { Date(timeIntervalSince1970: 1_800_000_000) })
        targetStore.initialize(workspace: targetWorkspace)
        let targetRepository = try #require(targetStore.repository)

        let first = try WorkspaceImporter.importFolder(sourceRoot, into: targetRepository)
        #expect(first.importedTypes == ["daily"])
        #expect(first.importedRuns == [sourceRun.id])
        #expect(first.skippedRuns.isEmpty)
        #expect(try targetRepository.workspace.readTemplate("daily") == standupYaml)

        targetStore.reloadFromRepository()
        let importedRun = try #require(targetStore.runs.first { $0.id == sourceRun.id })
        let importedDetail = try targetStore.detail(for: importedRun)
        #expect(importedDetail.template.sections.first?.items.map(\.slug) == expectedParticipantOrder)
        #expect(importedDetail.notes.first?.body == "Standup note")

        let outboxCountAfterFirst = try targetRepository.syncOutboxPendingCount()
        #expect(outboxCountAfterFirst > 0)

        // Second import is completely idempotent.
        let second = try WorkspaceImporter.importFolder(sourceRoot, into: targetRepository)
        #expect(second.importedTypes.isEmpty)
        #expect(second.importedRuns.isEmpty)
        #expect(second.skippedRuns == [sourceRun.id])
        #expect(try targetRepository.syncOutboxPendingCount() == outboxCountAfterFirst)

        // Export meeting type round-trips cleanly.
        let exportURL = targetRoot.appending(path: "exported-daily.yaml")
        try WorkspaceImporter.exportMeetingType(id: "daily", from: targetRepository, to: exportURL)
        #expect(try String(contentsOf: exportURL, encoding: .utf8) == standupYaml)
    }
}

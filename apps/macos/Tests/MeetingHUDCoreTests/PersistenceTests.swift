import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("SQLite command boundaries")
@MainActor
struct PersistenceTests {
    @Test func deletingLatestDoesNotResumeOlderUnfinishedHistory() throws {
        try withMeetingFixture { store, repository, workspace, clock in
            let older = try #require(store.run)
            store.addSpinOff("Keep this")
            let current = try repository.createRun(
                templateId: older.templateId, templateHash: older.templateHash,
                startedAt: clock.now, durationMinutes: 30)
            // Reopen a workspace from before the latest-instance slot existed.
            let db = try Database(path: workspace.databaseURL)
            try db.execute("DROP TRIGGER remember_new_instance; DROP TABLE session_state")
            store.initialize(workspace: workspace)
            store.addSpinOff("Remove this")
            store.setActivePath("s/a")
            try store.deleteInstance(id: current.id)
            try store.deleteInstance(id: current.id)
            #expect(store.run == nil && store.pacing == nil)
            #expect(store.notes.isEmpty && store.events.isEmpty)
            #expect(try repository.notes(runId: current.id).isEmpty)
            #expect(try repository.events(runId: current.id).isEmpty)
            store.initialize(workspace: workspace)
            #expect(store.currentRun == nil)
            #expect(store.runs.map(\.id) == [older.id])
            #expect(try store.detail(for: older).notes.first?.body == "Keep this")
            store.startNewRun(templateId: older.templateId)
            let fresh = try #require(store.currentRun)
            #expect(fresh.id != older.id)
            try store.deleteInstance(id: older.id)
            #expect(store.currentRun == fresh)
            #expect(store.runs == [fresh])
        }
    }

    @Test func failedDeletionPreservesNotesEventsAndSession() throws {
        try withMeetingFixture { store, repository, workspace, _ in
            let run = try #require(store.run)
            store.addSpinOff("Keep this")
            let db = try Database(path: workspace.databaseURL)
            try db.execute(
                "CREATE TRIGGER reject_delete BEFORE DELETE ON meeting_runs BEGIN SELECT RAISE(ABORT, 'rejected'); END")
            #expect(throws: DatabaseError.self) { try store.deleteInstance(id: run.id) }
            #expect(store.currentRun == run)
            #expect(try repository.notes(runId: run.id) == store.notes)
            #expect(try repository.events(runId: run.id) == store.events)
        }
    }

    @Test func completionAndNavigationRollBackTogether() throws {
        try withMeetingFixture { store, repository, workspace, _ in
            let run = try #require(store.run)
            store.setActivePath("s/a")
            let before = store.events
            let db = try Database(path: workspace.databaseURL)
            try db.execute(
                """
                CREATE TRIGGER reject_selection BEFORE UPDATE OF active_path ON meeting_runs
                BEGIN SELECT RAISE(ABORT, 'failed selection'); END
                """)
            store.completeActiveAndAdvance()
            #expect(store.status == .error)
            #expect(store.activePath == "s/a")
            #expect(store.events == before)
            #expect(!store.doneActive)
            #expect(try repository.run(id: run.id)?.activePath == "s/a")
            #expect(try repository.events(runId: run.id) == before)

            try db.execute("DROP TRIGGER reject_selection")
            store.initialize(workspace: workspace)
            store.completeActiveAndAdvance()
            #expect(store.completedPaths == ["s/a"])
            #expect(store.activePath == "s/b")
        }
    }

    @Test func failedInitialActivationLeavesNoOrphanRun() throws {
        try withMeetingFixture { store, repository, workspace, _ in
            _ = try store.finish()
            let original = try #require(store.run)
            let db = try Database(path: workspace.databaseURL)
            try db.execute(
                """
                CREATE TRIGGER reject_activation BEFORE INSERT ON timing_events
                BEGIN SELECT RAISE(ABORT, 'failed activation'); END
                """)
            store.startNewRun(templateId: original.templateId)
            #expect(store.status == .error)
            #expect(store.run == original)
            #expect(try repository.runs(templateId: original.templateId).map(\.id) == [original.id])

            try db.execute("DROP TRIGGER reject_activation")
            store.startNewRun(templateId: original.templateId)
            #expect(store.status == .ready)
            let newID = try #require(store.run?.id)
            #expect(newID != original.id)
            // Two runs can share a minute-aligned start. Reopening picks the newer one.
            store.initialize(workspace: workspace)
            #expect(store.run?.id == newID)
        }
    }

    @Test func malformedRunCannotBeMistakenForMissingHistory() throws {
        try withMeetingFixture { store, repository, workspace, _ in
            let current = try #require(store.run)
            let db = try Database(path: workspace.databaseURL)
            try db.run("UPDATE meeting_runs SET started_at = 'broken' WHERE id = ?", [.text(current.id)])
            store.initialize(workspace: workspace)
            #expect(store.status == .error)
            #expect(store.run == current)
            #expect(throws: (any Error).self) { try repository.runs(templateId: current.templateId) }
            #expect(try db.query("SELECT count(*) AS total FROM meeting_runs").first?.int("total") == 1)
        }
    }

    @Test func zeroDurationCanBeRestoredAndExtended() throws {
        try withMeetingFixture { store, repository, workspace, clock in
            let current = try #require(store.run)
            #expect(throws: (any Error).self) { try repository.updateRun(id: current.id, [.durationMinutes(-1)]) }
            #expect(try repository.run(id: current.id)?.durationMinutes == current.durationMinutes)
            try repository.updateRun(id: current.id, [.durationMinutes(0)])
            let reopened = MeetingStore(clock: { clock.now })
            reopened.initialize(workspace: workspace)
            #expect(reopened.status == .ready)
            #expect(reopened.run?.durationMinutes == 0)
            reopened.updateDuration(20)
            #expect(try repository.run(id: current.id)?.durationMinutes == 20)
        }
    }

    @Test func invalidNonNullCompletionDateCannotReopenRun() throws {
        try withMeetingFixture { store, repository, workspace, _ in
            let current = try #require(store.run)
            let db = try Database(path: workspace.databaseURL)
            // SQLite text affinity normally converts integers to strings. Use a
            // variant schema to exercise an actual integer-valued completion.
            try db.execute("ALTER TABLE meeting_runs RENAME COLUMN completed_at TO old_completed_at")
            try db.execute("ALTER TABLE meeting_runs ADD COLUMN completed_at INTEGER")
            try db.run("UPDATE meeting_runs SET completed_at = 1 WHERE id = ?", [.text(current.id)])
            #expect(throws: (any Error).self) { try repository.run(id: current.id) }
            store.initialize(workspace: workspace)
            #expect(store.status == .error)
        }
    }

    @Test func largePersistedDurationSurvivesClockEdits() throws {
        try withMeetingFixture { store, _, _, _ in
            store.updateDuration(Int.max)
            let current = try #require(store.run)
            store.updateStartTime(current.startedAt, keepEnd: true)
            #expect(store.run?.durationMinutes == Int.max)
            store.updateEndTime(current.endsAt)
            #expect(store.run?.durationMinutes == Int.max)
        }
    }

    @Test func sqliteDistinguishesErrorsFromEndOfResults() throws {
        let path = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: path) }
        let db = try Database(path: path)
        #expect(throws: DatabaseError.self) { try db.query("SELECT 1 UNION ALL SELECT abs(-9223372036854775808)") }
        #expect(throws: DatabaseError.self) { try db.query("SELECT ?") }
        #expect(throws: DatabaseError.self) { try db.query("SELECT 1", [.int(2)]) }
        let note = "Before\0 café 🎹 after"
        #expect(try db.query("SELECT ? AS note", [.text(note)]).first?.string("note") == note)
    }
}

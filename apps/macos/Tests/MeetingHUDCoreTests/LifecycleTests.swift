import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Run lifecycle regressions")
@MainActor
struct LifecycleTests {
    func assertConservation(_ store: MeetingStore) throws {
        let pacing = try #require(store.pacing)
        let template = try #require(store.template)
        let rail = computeRailLayout(template: template, pacing: pacing, activePath: store.activePath)
        let fill = rail.blocks.reduce(0) { $0 + $1.fill.span + $1.overFill.span } * pacing.totalMs
        #expect(abs(fill - pacing.elapsedMs) < 1)
        if pacing.sections.contains(where: { !$0.isComplete && $0.weight > 0 }) && pacing.remainingMs > 0 {
            #expect(abs(pacing.sections.reduce(0) { $0 + $1.allocatedMs } - pacing.totalMs) < 1)
        }
        for section in rail.sections {
            let blocks = rail.blocks.filter { $0.path.hasPrefix(section.slug + "/") }
            #expect(abs((blocks.last?.bottom ?? section.top) - section.bottom) < 1e-9)
        }
    }

    @Test func zeroWeightCaptureReservesNoTimeAcrossNavigationAndRebalance() throws {
        try withMeetingFixture { store, _, workspace, clock in
            try """
            title: Zero-weight capture
            durationMinutes: 60
            sections:
              - slug: overhead
                title: Non-productive time
                weight: 0
                items:
                  - slug: deliveries
                    title: Deliveries
              - slug: work
                title: Work
                weight: 3
                todos:
                  - slug: a
                    title: First
              - slug: close
                title: Close
                weight: 5
                todos:
                  - slug: b
                    title: Last
            """.write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            _ = try store.finish()
            store.startNewRun(templateId: "test")
            #expect(store.pacing?.sections.first?.allocatedMs == 0)
            clock.now = clock.now.addingTimeInterval(35)
            store.setActivePath("work/a")
            clock.now = clock.now.addingTimeInterval(565)
            store.tick()

            @MainActor func checkFill() throws {
                let pacing = try #require(store.pacing)
                let template = try #require(store.template)
                #expect(pacing.sections.first?.isComplete == false)
                #expect(pacing.sections.first?.allocatedMs == Double(35_000))
                let rail = computeRailLayout(template: template, pacing: pacing, activePath: store.activePath)
                let last = try #require(rail.blocks.last { $0.fill.span > 0 || $0.overFill.span > 0 })
                #expect(abs(max(last.fill.bottom, last.overFill.bottom) - rail.nowLine) < 1e-9)
                try assertConservation(store)
            }
            try checkFill()
            store.equalizeWeights()
            #expect(store.template?.sections.map(\.weight) == [0, 1, 1])
            try checkFill()

            store.completeActiveAndAdvance()
            store.setActivePath("close/b")
            clock.now = clock.now.addingTimeInterval(60)
            store.completeActiveAndAdvance()
            try checkFill()
            // Only the zero-weight capture section remains incomplete. The
            // unspent clock stays neutral instead of being allocated to it.
            #expect(store.pacing?.sections.reduce(0) { $0 + $1.allocatedMs } == store.pacing?.elapsedMs)
        }
    }

    @Test func competingStartResumesCurrentAcrossTemplatesUntilFinished() throws {
        try withMeetingFixture { first, repository, workspace, clock in
            try workspace.readTemplate("test").write(
                to: workspace.templateURL("other"), atomically: true, encoding: .utf8)
            let original = try #require(first.run)
            clock.now = original.endsAt.addingTimeInterval(3600)
            let second = MeetingStore(clock: { clock.now })
            second.initialize(workspace: workspace)
            second.startNewRun(templateId: "other")
            #expect(second.currentRun?.id == original.id)
            #expect(try repository.runs(templateId: "other").isEmpty)
            _ = try first.finish()
            second.startNewRun(templateId: "other")
            #expect(second.currentRun?.templateId == "other")
            first.startNewRun(templateId: "test")
            #expect(first.currentRun?.id == second.currentRun?.id)
        }
    }

    @Test func olderUnfinishedInstancesStayInHistoryAfterCurrentFinishes() throws {
        try withMeetingFixture { store, repository, workspace, clock in
            let older = try #require(store.currentRun)
            store.upsertNote(path: "s/section", body: "Original discussion")
            let newest = try repository.createRun(
                templateId: older.templateId, templateHash: older.templateHash,
                startedAt: clock.now.addingTimeInterval(-600), durationMinutes: 60)
            store.initialize(workspace: workspace)
            #expect(store.currentRun?.id == newest.id)
            let archived = try store.detail(for: older)
            #expect(archived.notes.first?.body == "Original discussion")
            #expect(archived.sections.isEmpty)
            _ = try store.finish()
            store.initialize(workspace: workspace)
            #expect(store.currentRun == nil)
            #expect(try repository.run(id: older.id)?.completedAt == nil)
            let finished = try #require(store.runs.first)
            #expect(try store.detail(for: finished).sections.first?.elapsedMs == 600_000)
        }
    }

    @Test func restoreDurationAndClosedClock() throws {
        try withMeetingFixture { store, repository, workspace, clock in
            store.updateDuration(90)
            store.setActivePath("s/a")
            clock.now = clock.now.addingTimeInterval(1800)
            let exportedPath = try store.finish()
            #expect(store.exportedPath == exportedPath)
            let id = try #require(store.run?.id)
            let count = try repository.events(runId: id).count
            clock.now = clock.now.addingTimeInterval(3600)
            let reopened = MeetingStore(clock: { clock.now })
            reopened.initialize(workspace: workspace)
            #expect(reopened.exportedPath == exportedPath)
            #expect(reopened.pacing?.totalMs == Double(90 * 60_000))
            #expect(reopened.pacing?.elapsedMs == Double(30 * 60_000))
            reopened.setActivePath("s/b")
            reopened.toggleComplete("s/b")
            reopened.updateDuration(5)
            #expect(try repository.events(runId: id).count == count)
            #expect(reopened.run?.durationMinutes == 90)
            try assertConservation(reopened)
        }
    }

    @Test func machineActionRestoresFromStoredTemplateSnapshot() throws {
        try withMeetingFixture { store, _, workspace, clock in
            _ = try store.finish()
            let original = try workspace.readTemplate("test")
            try """
            title: Test
            durationMinutes: 60
            sections:
              - slug: setup
                title: Setup
                kind: machineAction
                shortcut: Weekly retro setup
                weight: 0
            """.write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            store.startNewRun(templateId: "test")
            try original.write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            let reopened = MeetingStore(clock: { clock.now })
            reopened.initialize(workspace: workspace)
            #expect(reopened.template?.sections.first?.machineAction == .shortcut(name: "Weekly retro setup"))
        }
    }

    @Test func startEditsAcrossTransitionsSurviveReload() throws {
        try withMeetingFixture { store, _, workspace, clock in
            let original = clock.now
            clock.now = original.addingTimeInterval(600)
            store.setActivePath("s/a")
            clock.now = original.addingTimeInterval(1200)
            let originalEvents = store.events
            store.updateStartTime(original.addingTimeInterval(900), keepEnd: false)
            #expect(store.events == originalEvents)
            #expect(store.pacing?.elapsedMs == Double(5 * 60_000))
            try assertConservation(store)
            let reopened = MeetingStore(clock: { clock.now })
            reopened.initialize(workspace: workspace)
            #expect(reopened.pacing == store.pacing)
            try assertConservation(reopened)
            reopened.updateStartTime(original.addingTimeInterval(-600), keepEnd: false)
            try assertConservation(reopened)
        }
    }

    @Test func preStartNavigationAndFinalCompletionKeepAccounting() throws {
        try withMeetingFixture { store, _, _, clock in
            let original = clock.now
            store.updateStartTime(original.addingTimeInterval(600), keepEnd: false)
            store.setActivePath("s/a")
            #expect(store.pacing?.elapsedMs == 0)
            clock.now = original.addingTimeInterval(900)
            store.completeActiveAndAdvance()
            clock.now = original.addingTimeInterval(1200)
            store.completeActiveAndAdvance()
            #expect(store.doneActive)
            clock.now = original.addingTimeInterval(1320)
            store.tick()
            #expect(store.pacing?.elapsedMs == Double(12 * 60_000))
            #expect(store.pacing?.todoAllocations["s/b"]?.elapsedMs == Double(5 * 60_000))
            try assertConservation(store)
            #expect(store.pacing?.sections.allSatisfy(\.isComplete) == true)
        }
    }

    @Test func notesCannotCrossRunBoundaryAndExportImmediately() throws {
        try withMeetingFixture { store, repository, workspace, _ in
            let first = try #require(store.run?.id)
            store.upsertNote(path: "s/section", body: "First run", runId: first)
            _ = try store.finish()
            store.startNewRun(templateId: "test")
            let second = try #require(store.run?.id)
            #expect(store.note(for: "s/section") == nil)
            store.upsertNote(path: "s/section", body: "Stale callback", runId: first)
            #expect(try repository.notes(runId: second).isEmpty)
            store.upsertNote(path: "s/section", body: "Second run", runId: second)
            let path = try store.finish()
            let summary = try String(contentsOf: workspace.root.appending(path: path), encoding: .utf8)
            #expect(summary.contains("**Notes:** Second run"))
            #expect(!summary.contains("First run"))
            #expect(try repository.notes(runId: first).first?.body == "First run")
        }
    }

    @Test func historyUsesSnapshotAndNewRunUsesCurrentFile() throws {
        try withMeetingFixture { store, _, workspace, _ in
            let oldID = try #require(store.run?.id)
            let source = try String(contentsOf: workspace.templateURL("test"), encoding: .utf8)
            try source.replacingOccurrences(of: "title: Test", with: "title: Revised")
                .write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            store.initialize(workspace: workspace)
            #expect(store.template?.title == "Test")
            _ = try store.finish()
            store.startNewRun(templateId: "test")
            #expect(store.template?.title == "Revised")
            let historic = try #require(store.runs.first { $0.id == oldID })
            #expect(try store.detail(for: historic).template.title == "Test")
        }
    }

    @Test func discussionOnlySectionReceivesBudgetAndCanComplete() throws {
        try withMeetingFixture { store, _, workspace, clock in
            try """
            title: Discussion
            durationMinutes: 60
            sections:
              - slug: discussion
                title: Discussion
            """.write(to: workspace.templateURL("discussion"), atomically: true, encoding: .utf8)
            _ = try store.finish()
            store.startNewRun(templateId: "discussion")
            #expect(store.isCheckable("discussion/section"))
            #expect(store.pacing?.sections.first?.isComplete == false)
            #expect(store.pacing?.todoAllocations["discussion/section"]?.allocatedMs == Double(60 * 60_000))
            clock.now = clock.now.addingTimeInterval(600)
            store.completeActiveAndAdvance()
            #expect(store.pacing?.sections.first?.isComplete == true)
            try assertConservation(store)
        }
    }
    @Test func legacyFutureActivationDoesNotOverridePreStartSelection() throws {
        try withMeetingFixture { store, repository, workspace, clock in
            let start = clock.now.addingTimeInterval(600)
            let run = try #require(store.run)
            try repository.updateRun(id: run.id, [.startedAt(start), .activePath("s/a")])
            try repository.updateEventTimestamp(runId: run.id, eventId: store.events[0].id, timestamp: start)
            try repository.addEvent(runId: run.id, path: "s/section", eventType: .deactivated, timestamp: clock.now)
            try repository.addEvent(runId: run.id, path: "s/a", eventType: .activated, timestamp: clock.now)
            clock.now = start.addingTimeInterval(300)
            let restored = MeetingStore(clock: { clock.now })
            restored.initialize(workspace: workspace)
            #expect(restored.pacing?.todoAllocations["s/a"]?.elapsedMs == Double(300_000))
            #expect(restored.pacing?.todoAllocations["s/section"]?.elapsedMs == Double(0))
            try assertConservation(restored)
        }
    }

    @Test func selectingAnItemMovesFocusAwayFromDone() throws {
        try withMeetingFixture { store, _, _, _ in
            store.setActivePath("s/a")
            store.completeActiveAndAdvance()
            store.completeActiveAndAdvance()
            #expect(store.doneActive)
            store.setActivePath("s/a")
            #expect(!store.doneActive)
            #expect(store.activePath == "s/a")
        }
    }
    @Test func preYAMLSnapshotFallsBackToCurrentTemplate() throws {
        try withMeetingFixture { store, _, workspace, _ in
            let historic = try #require(store.run)
            let db = try Database(path: workspace.databaseURL)
            try db.run(
                "UPDATE template_snapshots SET content = ? WHERE hash = ?",
                [.text("---\ntitle: Test\n---\n# |s| Discussion (1)"), .text(historic.templateHash)])
            let source = try workspace.readTemplate("test")
            try source.replacingOccurrences(of: "title: Test", with: "title: Current")
                .write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            store.initialize(workspace: workspace)
            #expect(store.status == .ready)
            #expect(store.template?.title == "Current")
            #expect(store.run?.id == historic.id)
        }
    }
}

import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Conditional agenda lifecycle")
@MainActor
struct ConditionalAgendaLifecycleTests {
    let dates = DateConditionTests()

    var yaml: String {
        """
        title: Conditional test
        durationMinutes: 30
        participants: [Alice, Bob]
        sections:
          - slug: s
            title: Discussion
            todos:
              - slug: regular
                title: Always shown
              - slug: monthly
                title: Monthly review
                when: FREQ=MONTHLY;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1
              - slug: planning
                title: Half-day reminder
                when: FREQ=MONTHLY;BYMONTHDAY=-14,-13,-12,-11,-10,-9,-8
              - kind: participants
                when: FREQ=MONTHLY;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1
        """
    }

    @Test func savedAgendaSurvivesClockStartSourceAndAttendanceChanges() throws {
        try withMeetingFixture { original, repository, workspace, clock in
            _ = try original.finish()
            try yaml.write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            clock.now = dates.date(2026, 11, 20)
            let store = MeetingStore(clock: { clock.now }, calendar: dates.calendar)
            store.initialize(workspace: workspace)
            store.startNewRun(templateId: "test")
            #expect(store.status == .ready)
            let run = try #require(store.run)
            let expected = ["s/section", "s/regular", "s/planning"]
            #expect(store.template?.allPaths == expected)
            #expect(store.pacing?.todoAllocations["s/monthly"] == nil)
            let snapshot = try #require(try repository.templateSnapshot(hash: run.templateHash))
            #expect(!snapshot.contains("when:"))
            #expect(!snapshot.contains("Monthly review"))
            #expect(try parseMeetingYaml(snapshot).get().allPaths == expected)
            store.setActivePath("s/regular")
            store.completeActiveAndAdvance()
            #expect(store.activePath == "s/planning")
            store.upsertNote(path: "s/planning", body: "Announced")

            clock.now = dates.date(2026, 11, 30)
            store.tick()
            store.updateStartTime(clock.now, keepEnd: false)
            store.setParticipantPresent("Bob", present: false)
            #expect(store.template?.allPaths == expected)
            try yaml.replacingOccurrences(of: "Half-day reminder", with: "Edited source").write(
                to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            var elsewhere = dates.calendar
            elsewhere.timeZone = TimeZone(identifier: "America/Los_Angeles")!
            let reopened = MeetingStore(clock: { clock.now }, calendar: elsewhere)
            reopened.initialize(workspace: workspace)
            #expect(reopened.status == .ready)
            #expect(reopened.template?.allPaths == expected)
            #expect(reopened.template?.item(at: "s/planning")?.title == "Half-day reminder")
            #expect(reopened.notes.first?.body == "Announced")
            #expect(reopened.completedPaths.contains("s/regular"))
            #expect(try reopened.detail(for: #require(reopened.run)).template.allPaths == expected)
            let exported = try reopened.finish()
            let markdown = try String(contentsOf: workspace.root.appending(path: exported), encoding: .utf8)
            #expect(markdown.contains("Half-day reminder"))
            #expect(!markdown.contains("Monthly review"))

            // A new run reevaluates the current source on its own initial date.
            reopened.startNewRun(templateId: "test")
            #expect(reopened.template?.item(at: "s/monthly") != nil)
            #expect(reopened.template?.item(at: "s/planning") == nil)
            #expect(reopened.template?.sections[0].items.filter(\.isParticipant).count == 2)
            #expect(reopened.run?.templateHash != run.templateHash)
        }
    }

    @Test func scheduledRunUsesFutureOccurrenceDate() throws {
        try withMeetingFixture { original, _, workspace, clock in
            _ = try original.finish()
            let scheduled = yaml.replacingOccurrences(
                of: "durationMinutes: 30", with: "startTime: '09:00'\nendTime: '10:00'\ndays: [Mon]")
            try scheduled.write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            clock.now = dates.date(2026, 11, 23)  // Monday after the meeting's end.
            let store = MeetingStore(clock: { clock.now }, calendar: dates.calendar)
            store.initialize(workspace: workspace)
            store.startNewRun(templateId: "test")
            let start = try #require(store.run?.startedAt)
            #expect(dates.calendar.component(.day, from: start) == 30)
            #expect(store.template?.item(at: "s/monthly") != nil)
            #expect(store.template?.item(at: "s/planning") == nil)
            #expect(store.run?.durationMinutes == 60)
        }
    }

    @Test func invalidRuleDoesNotCreateRunOrSnapshot() throws {
        try withMeetingFixture { original, repository, workspace, clock in
            _ = try original.finish()
            let invalid = yaml.replacingOccurrences(of: "FREQ=MONTHLY", with: "FREQ=MONTHLY;INTERVAL=2")
            try invalid.write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            let runsBefore = try repository.allRuns()
            let store = MeetingStore(clock: { clock.now })
            store.initialize(workspace: workspace)
            store.startNewRun(templateId: "test")
            #expect(store.status == .error)
            #expect(store.errorMessages.contains { $0.contains("INTERVAL") })
            #expect(try repository.allRuns() == runsBefore)
            #expect(try repository.templateSnapshot(hash: Repository.contentHash(invalid)) == nil)
        }
    }

    @Test func historicalUnconditionalSnapshotKeepsItsAgenda() throws {
        try withMeetingFixture { store, repository, workspace, clock in
            let run = try #require(store.run)
            let snapshot = try #require(try repository.templateSnapshot(hash: run.templateHash))
            let source = try workspace.readTemplate("test")
            #expect(snapshot == source)
            try yaml.write(to: workspace.templateURL("test"), atomically: true, encoding: .utf8)
            clock.now = dates.date(2026, 11, 30)
            let reopened = MeetingStore(clock: { clock.now }, calendar: dates.calendar)
            reopened.initialize(workspace: workspace)
            #expect(reopened.template?.allPaths == ["s/section", "s/a", "s/b"])
        }
    }
}

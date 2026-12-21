import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Roll call and ratings")
@MainActor
struct RollCallRatingTests {
    private let yaml = """
        title: Retro
        participants: [Carl, Chris]
        durationMinutes: 30
        sections:
          - slug: retro
            title: Retro
            todos:
              - kind: participants
                order: random
          - slug: close
            title: Close
            todos:
              - kind: rating
                slug: rate
                title: Rate this meeting
        """

    @Test func ratingRequiresRoster() throws {
        let invalid = yaml.replacingOccurrences(of: "participants: [Carl, Chris]\n", with: "")
        guard case .failure(let failure) = parseMeetingYaml(invalid) else {
            Issue.record("Rating without roster was accepted")
            return
        }
        #expect(failure.errors.contains { $0.message.contains("rating but no top-level") })
        let parsed = try parseMeetingYaml(yaml).get()
        #expect(parsed.item(at: "close/rate")?.kind == .rating)
    }

    @Test func attendanceAndScoresSurviveRestoreAndExport() throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let workspace = Workspace(root: root)
        try FileManager.default.createDirectory(at: workspace.meetingsDirectory, withIntermediateDirectories: true)
        try yaml.write(to: workspace.templateURL("retro"), atomically: true, encoding: .utf8)
        let clock = FixtureClock()
        let store = MeetingStore(clock: { clock.now })
        store.initialize(workspace: workspace)
        store.startNewRun(templateId: "retro")
        let run = try #require(store.run)
        #expect(store.rollCall == nil)
        #expect(store.template?.participants == ["Carl", "Chris"])
        store.setActivePath("retro/carl")
        store.setParticipantPresent("Carl", present: false)
        #expect(store.activePath == "retro/section")
        #expect(store.template?.item(at: "retro/carl") == nil)
        store.setParticipantPresent("Carl", present: true)
        #expect(store.template?.participants == ["Carl", "Chris"])
        store.setParticipantPresent("Carl", present: false)
        #expect(store.addParticipant("Dallas"))
        #expect(!store.addParticipant("Carl"))
        #expect(store.template?.participants == ["Chris", "Dallas"])
        store.setRating(path: "close/rate", participant: "Chris", score: 7)
        store.setRating(path: "close/rate", participant: "Dallas", score: 8)

        let reopened = MeetingStore(clock: { clock.now })
        reopened.initialize(workspace: workspace)
        #expect(reopened.run?.id == run.id)
        #expect(reopened.rollCall?.original == ["Carl", "Chris"])
        #expect(reopened.template?.participants == ["Chris", "Dallas"])
        #expect(reopened.ratings["close/rate"] == ["Chris": 7, "Dallas": 8])
        let output = try reopened.finish()
        let markdown = try String(contentsOf: root.appending(path: output), encoding: .utf8)
        #expect(markdown.contains("Chris: 7/10, Dallas: 8/10"))
        #expect(!markdown.contains("- [ ] Carl"))
        #expect(try reopened.detail(for: run).ratings["close/rate"] == ["Chris": 7, "Dallas": 8])
    }
}

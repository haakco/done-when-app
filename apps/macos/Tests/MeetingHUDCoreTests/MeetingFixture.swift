import Foundation
import Testing

@testable import MeetingHUDCore

final class FixtureClock {
    var now = Date(timeIntervalSince1970: 1_800_000_000)
}

@MainActor
func withMeetingFixture(_ body: (MeetingStore, Repository, Workspace, FixtureClock) throws -> Void) throws {
    let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
    defer { try? FileManager.default.removeItem(at: root) }
    let workspace = Workspace(root: root)
    try FileManager.default.createDirectory(at: workspace.meetingsDirectory, withIntermediateDirectories: true)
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
    let clock = FixtureClock()
    let store = MeetingStore(clock: { clock.now })
    store.initialize(workspace: workspace)
    #expect(store.run == nil)
    store.startNewRun(templateId: "test")
    #expect(store.status == .ready)
    try body(store, Repository(workspace: workspace), workspace, clock)
}

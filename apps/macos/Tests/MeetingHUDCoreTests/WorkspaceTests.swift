import Foundation
import MeetingHUDCore
import Testing

struct WorkspaceTests {
    @Test func templateDiscoveryAndReadingAgree() throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let workspace = Workspace(root: root)
        try FileManager.default.createDirectory(
            at: workspace.meetingsDirectory.appending(path: "directory.yaml"),
            withIntermediateDirectories: true
        )
        for name in ["retro.yml", "daily.yml", "daily.yaml"] {
            try name.write(to: workspace.meetingsDirectory.appending(path: name), atomically: true, encoding: .utf8)
        }

        #expect(try workspace.templateIds() == ["daily", "retro"])
        #expect(try workspace.readTemplate("retro") == "retro.yml")
        #expect(try workspace.readTemplate("daily") == "daily.yaml")
    }
}

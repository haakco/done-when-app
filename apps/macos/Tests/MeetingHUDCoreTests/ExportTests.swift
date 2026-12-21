import Foundation
import Testing

@testable import MeetingHUDCore

/// Native summaries preserve all attributed time and notes.
@Suite("Markdown export")
struct ExportTests {

    let start = ISO8601.date(from: "2026-10-30T09:08:00.000Z")!

    var template: MeetingTemplate {
        MeetingTemplate(
            title: "Weekly retro/planning",
            durationMinutes: 60,
            sections: [
                MeetingSection(
                    slug: "closeout", path: "closeout", title: "Close out", weight: 10,
                    paragraphs: ["Review current operational state."],
                    items: [
                        MeetingItem(slug: "section", path: "closeout/section", title: "Section", kind: .item),
                        MeetingItem(slug: "triage", path: "closeout/triage", title: "Empty triage", kind: .todo),
                        MeetingItem(slug: "prs", path: "closeout/prs", title: "Check PRs", kind: .todo),
                    ]
                ),
                MeetingSection(
                    slug: "idle", path: "idle", title: "Non-productive", weight: 1,
                    items: [MeetingItem(slug: "section", path: "idle/section", title: "Section", kind: .item)]
                ),
            ]
        )
    }

    func event(_ path: String, _ type: TimingEventType, _ minute: Double) -> TimingEvent {
        TimingEvent(
            id: UUID().uuidString, runId: "r", path: path, eventType: type,
            timestamp: start.addingTimeInterval(minute * 60)
        )
    }

    func render(notes: [RunNote] = []) -> String {
        MarkdownExport.render(
            run: MeetingRun(
                id: "r", templateId: "weekly-retro", templateHash: "h",
                startedAt: start, durationMinutes: 60
            ),
            template: template,
            events: [
                event("idle/section", .activated, 0),
                event("idle/section", .deactivated, 2),
                event("closeout/triage", .activated, 2),
                event("closeout/triage", .completed, 8),
                event("closeout/prs", .activated, 8),
            ],
            notes: notes,
            finishedAt: start.addingTimeInterval(10 * 60)
        )
    }

    @Test("Frontmatter carries the planned and actual durations")
    func frontmatter() {
        let lines = render().components(separatedBy: "\n")
        #expect(lines[0] == "---")
        #expect(lines.contains("title: Weekly retro/planning"))
        #expect(lines.contains("startedAt: 2026-10-30T09:08:00.000Z"))
        #expect(lines.contains("plannedDurationMinutes: 60"))
        #expect(lines.contains("actualDurationMinutes: 10"))
    }

    @Test("Sections carry their weight, elapsed time and completion tick")
    func sectionHeadings() {
        let markdown = render()
        // 6m in triage + 2m in PRs. No tick: one todo is still open.
        #expect(markdown.contains("# Close out (10) — 8m 0s\n"))
        #expect(markdown.contains("# Non-productive (1) — 2m 0s\n"))
    }

    @Test("Todos are checkboxes with the time they took")
    func todoLines() {
        let markdown = render()
        #expect(markdown.contains("- [x] Empty triage — 6m 0s"))
        #expect(markdown.contains("- [ ] Check PRs — 2m 0s"))
    }

    @Test("Notes are quoted under their item, spin-offs collected at the end")
    func notesAndSpinOffs() {
        let markdown = render(notes: [
            RunNote(id: "1", runId: "r", path: "closeout/triage", kind: .item, body: " needs a rota  "),
            RunNote(id: "2", runId: "r", path: "closeout/prs", kind: .spinOff, body: "split the deploy script"),
        ])
        #expect(markdown.contains("  > needs a rota"))
        #expect(markdown.contains("## Spin-offs"))
        #expect(markdown.contains("- [closeout/prs] split the deploy script"))
    }

    @Test("Synthetic section labels are represented by the section heading")
    func itemsOmitted() {
        #expect(!render().contains("Section\n"))
    }
    @Test("Discussion time, section notes and declared item notes survive export")
    func discussionExport() {
        var template = template
        template.sections[0].items.append(
            MeetingItem(slug: "context", path: "closeout/context", title: "Context", kind: .item))
        let output = MarkdownExport.render(
            run: MeetingRun(
                id: "r", templateId: "t", templateHash: "h", startedAt: start,
                durationMinutes: 60, completedAt: start.addingTimeInterval(600)),
            template: template,
            events: [event("closeout/section", .activated, 0), event("closeout/context", .activated, 3)],
            notes: [
                RunNote(id: "1", runId: "r", path: "closeout/section", kind: .item, body: "Section discussion"),
                RunNote(id: "2", runId: "r", path: "closeout/context", kind: .item, body: "Line one\nLine two"),
            ],
            finishedAt: start.addingTimeInterval(3600)
        )
        #expect(output.contains("actualDurationMinutes: 10"))
        #expect(output.contains("# Close out (10) — 10m 0s"))
        #expect(output.contains("**Notes:** Section discussion"))
        #expect(output.contains("- Context — 7m 0s\n  > Line one\n  > Line two"))
    }

    @Test func simultaneousStartsHaveSeparateArchives() throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let workspace = Workspace(root: root)
        func run(_ id: String) -> MeetingRun {
            MeetingRun(id: id, templateId: "retro", templateHash: "h", startedAt: start, durationMinutes: 60)
        }
        func write(_ id: String, minutes: Double) throws -> MarkdownExport.Result {
            try MarkdownExport.write(
                workspace: workspace, run: run(id), template: template, events: [], notes: [],
                finishedAt: start.addingTimeInterval(minutes * 60))
        }
        let first = try write("first", minutes: 1)
        let second = try write("second", minutes: 2)
        #expect(first.relativePath == "meetings/history/retro-20261030T090800.md")
        #expect(second.relativePath == "meetings/history/retro-20261030T090800-second.md")
        #expect(first.relativePath != second.relativePath)
        #expect(try String(contentsOf: root.appending(path: first.relativePath), encoding: .utf8) == first.markdown)
        for id in ["first", "second"] {
            var completed = run(id)
            completed.completedAt = start.addingTimeInterval(120)
            let expected = id == "first" ? first.relativePath : second.relativePath
            #expect(MarkdownExport.relativePath(for: completed, in: workspace) == expected)
        }
    }

    @Test func existingRunIDArchiveRemainsDiscoverable() throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let workspace = Workspace(root: root)
        try FileManager.default.createDirectory(at: workspace.historyDirectory, withIntermediateDirectories: true)
        let path = "meetings/history/retro-20261030T090800-older.md"
        try "Existing export".write(to: root.appending(path: path), atomically: true, encoding: .utf8)
        let run = MeetingRun(
            id: "older", templateId: "retro", templateHash: "h", startedAt: start,
            durationMinutes: 60, completedAt: start.addingTimeInterval(600))
        #expect(MarkdownExport.relativePath(for: run, in: workspace) == path)
    }
}

import Foundation

/// Markdown summary written to `meetings/history/` when the meeting is done.
///
/// Includes all discussion leaves and notes; existing archived files are untouched.
public enum MarkdownExport {

    public struct Result: Sendable {
        public let relativePath: String
        public let markdown: String
    }

    /// Use the start time alone unless another run already occupies that filename.
    /// Keep exports from versions that always appended the run ID discoverable.
    static func relativePath(for run: MeetingRun, in workspace: Workspace) -> String {
        let stem = "meetings/history/\(run.templateId)-\(ISO8601.compact(run.startedAt))"
        let path = archivePath(for: run)
        if FileManager.default.fileExists(atPath: workspace.root.appending(path: path).path) {
            return path
        }
        if run.completedAt != nil
            || !FileManager.default.fileExists(atPath: workspace.root.appending(path: "\(stem).md").path)
        {
            return "\(stem).md"
        }
        return path
    }

    private static func archivePath(for run: MeetingRun) -> String {
        "meetings/history/\(run.templateId)-\(ISO8601.compact(run.startedAt))-\(run.id).md"
    }

    /// Render and write the summary, returning the repo-relative path.
    @discardableResult
    public static func write(
        workspace: Workspace,
        run: MeetingRun,
        template: MeetingTemplate,
        events: [TimingEvent],
        notes: [RunNote],
        ratings: [String: [String: Int]] = [:],
        finishedAt: Date = Date()
    ) throws -> Result {
        let markdown = render(
            run: run,
            template: template,
            events: events,
            notes: notes,
            ratings: ratings,
            finishedAt: finishedAt
        )
        try FileManager.default.createDirectory(
            at: workspace.historyDirectory,
            withIntermediateDirectories: true
        )
        let path = relativePath(for: run, in: workspace)
        let url = workspace.root.appending(path: path)
        try markdown.write(to: url, atomically: true, encoding: .utf8)
        return Result(relativePath: path, markdown: markdown)
    }

    public static func render(
        run: MeetingRun,
        template: MeetingTemplate,
        events: [TimingEvent],
        notes: [RunNote],
        ratings: [String: [String: Int]] = [:],
        finishedAt: Date
    ) -> String {
        let startedAt = run.startedAt
        let finishedAt = run.completedAt ?? finishedAt
        let actualMinutes = max(0, Int(((finishedAt.millis - startedAt.millis) / 60000).rounded()))
        let completedPaths = getCompletedPaths(events)
        let spinOffs = notes.filter { $0.kind == .spinOff }
        let elapsedByPath = computeMeetingElapsedTimes(
            template: template, events: events, startedAt: startedAt, now: finishedAt)

        var lines: [String] = []

        lines.append("---")
        lines.append("title: \(template.title)")
        lines.append("startedAt: \(ISO8601.string(from: startedAt))")
        lines.append("finishedAt: \(ISO8601.string(from: finishedAt))")
        lines.append("plannedDurationMinutes: \(run.durationMinutes)")
        lines.append("actualDurationMinutes: \(actualMinutes)")
        lines.append("---")
        lines.append("")

        lines.append("**\(template.title)**  ")
        lines.append(
            "Started: \(wallClock(startedAt)) · Finished: \(wallClock(finishedAt)) "
                + "· Planned: \(run.durationMinutes)m · Actual: \(actualMinutes)m"
        )
        lines.append("")
        lines.append("---")
        lines.append("")

        for section in template.sections {
            let sectionElapsedMs = section.items.map(\.path)
                .reduce(0.0) { $0 + (elapsedByPath[$1] ?? 0) }
            let isComplete = section.checkableItems.allSatisfy { completedPaths.contains($0.path) }
            let durationStr = sectionElapsedMs > 0 ? " — \(fmtMs(sectionElapsedMs))" : ""
            let checkStr = isComplete ? " ✓" : ""

            lines.append("# \(section.title) (\(formatWeight(section.weight)))\(durationStr)\(checkStr)")
            lines.append("")

            for paragraph in section.paragraphs {
                lines.append(paragraph)
                lines.append("")
            }

            for sectionNote in notes
            where
                (sectionNote.path == section.path || sectionNote.path == "\(section.slug)/section")
                && sectionNote.kind == .item && !sectionNote.body.trimmed.isEmpty
            {
                lines.append("**Notes:** \(sectionNote.body.trimmed)")
                lines.append("")
            }

            for todo in section.items where todo.slug != "section" {
                let done = completedPaths.contains(todo.path)
                let todoElapsedMs = elapsedByPath[todo.path] ?? 0
                let todoDuration = todoElapsedMs > 5000 ? " — \(fmtMs(todoElapsedMs))" : ""
                let marker = todo.kind != .item ? "- [\(done ? "x" : " ")]" : "-"
                lines.append("\(marker) \(todo.title)\(todoDuration)")
                if todo.kind == .rating {
                    let scores = template.participants.compactMap { name -> String? in
                        guard let value = ratings[todo.path]?[name] else { return nil }
                        return "\(name): \(value)/10"
                    }
                    if !scores.isEmpty { lines.append("  > \(scores.joined(separator: ", "))") }
                }
                if let note = notes.first(where: {
                    $0.path == todo.path && $0.kind == .item && !$0.body.trimmed.isEmpty
                }) {
                    lines.append(
                        note.body.trimmed.components(separatedBy: "\n").map { "  > " + $0 }.joined(separator: "\n"))
                }
            }

            lines.append("")
        }

        if !spinOffs.isEmpty {
            lines.append("---")
            lines.append("")
            lines.append("## Spin-offs")
            lines.append("")
            for spinOff in spinOffs {
                let prefix = spinOff.path.map { "[\($0)] " } ?? ""
                lines.append("- \(prefix)\(spinOff.body)")
            }
            lines.append("")
        }

        return lines.joined(separator: "\n")
    }

    // ── Format helpers ────────────────────────────────────────────────────────

    static func fmtMs(_ ms: Millis) -> String {
        let s = Int((ms / 1000).rounded(.down))
        let m = s / 60
        let sec = s % 60
        return m > 0 ? "\(m)m \(sec)s" : "\(sec)s"
    }

    /// Local wall-clock "HH:MM", matching JS `toTimeString().slice(0, 5)`.
    static func wallClock(_ date: Date) -> String {
        let parts = Calendar.current.dateComponents([.hour, .minute], from: date)
        return String(format: "%02d:%02d", parts.hour ?? 0, parts.minute ?? 0)
    }

    /// Weights are whole numbers in practice; render them without a decimal
    /// point so the heading reads `(10)`.
    static func formatWeight(_ weight: Double) -> String {
        Int(exactly: weight).map(String.init) ?? String(weight)
    }
}

extension String {
    var trimmed: String { trimmingCharacters(in: .whitespacesAndNewlines) }
}

import Foundation

/// Saved attendance override for one run. With no override, the template roster
/// is present in full. Additional names exist only in this run.
public struct RollCall: Codable, Sendable, Equatable {
    public var original: [String]
    public var present: [String]
    public var additional: [String]

    public init(present: [String], additional: [String] = []) {
        self.original = present
        self.present = present
        self.additional = additional
    }
}

/// Rebuild roster-derived items from the saved template, keeping stable paths
/// and the run's seeded order for all remaining participants.
public func applyingRollCall(_ source: MeetingTemplate, attendance: RollCall?, runId: String) -> MeetingTemplate {
    let names = attendance?.present ?? source.participants
    let sections = source.sections.map { section -> MeetingSection in
        guard section.participantOrder != nil else { return section }
        var updated = section
        let old = section.items
        let insertion = old.firstIndex(where: \.isParticipant) ?? old.count
        var items = old.filter { !$0.isParticipant }
        let generated = names.map { name in
            MeetingItem(
                slug: slugify(name), path: "\(section.slug)/\(slugify(name))",
                title: name, kind: .todo, isParticipant: true)
        }
        items.insert(contentsOf: generated, at: insertion)
        updated.items = items
        return updated
    }
    let template = MeetingTemplate(
        title: source.title, participants: names, durationMinutes: source.durationMinutes,
        schedule: source.schedule, days: source.days, sections: sections)
    return materializeParticipants(template, runId: runId)
}

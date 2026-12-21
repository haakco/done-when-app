import Foundation

/// A leaf in the meeting tree. `.item` leaves record time but are never
/// checked off; `.todo` leaves are checkable and receive time allocations.
public enum ItemKind: String, Sendable, Codable {
    case todo
    case item
    case rating
}

public struct MeetingItem: Sendable, Equatable, Identifiable {
    public let slug: String
    public let path: String
    public let title: String
    public let kind: ItemKind
    /// True when this item was generated from the template's participants roster
    /// (a "go around the room" entry). Used to reorder per run.
    public let isParticipant: Bool

    public var id: String { path }

    public init(slug: String, path: String, title: String, kind: ItemKind, isParticipant: Bool = false) {
        self.slug = slug
        self.path = path
        self.title = title
        self.kind = kind
        self.isParticipant = isParticipant
    }
}

public enum ParticipantOrder: String, Sendable {
    case random
    case sequential
}

public enum MachineAction: Sendable, Equatable {
    case shortcut(name: String)
}

public struct MeetingSection: Sendable, Equatable, Identifiable {
    public let slug: String
    public let path: String
    public let title: String
    public internal(set) var weight: Double
    public let paragraphs: [String]
    public internal(set) var items: [MeetingItem]
    /// Present when the section expands the participants roster.
    public let participantOrder: ParticipantOrder?
    public let machineAction: MachineAction?

    /// Discussion-only sections use their synthetic leaf as the completion control.
    public var checkableItems: [MeetingItem] {
        if machineAction != nil { return [] }
        let todos = items.filter { $0.kind == .todo || $0.kind == .rating }
        return todos.isEmpty ? Array(items.prefix(1)) : todos
    }

    public var id: String { slug }

    public init(
        slug: String,
        path: String,
        title: String,
        weight: Double,
        paragraphs: [String] = [],
        items: [MeetingItem] = [],
        participantOrder: ParticipantOrder? = nil,
        machineAction: MachineAction? = nil
    ) {
        self.slug = slug
        self.path = path
        self.title = title
        self.weight = weight
        self.paragraphs = paragraphs
        self.items = items
        self.participantOrder = participantOrder
        self.machineAction = machineAction
    }
}

public struct MeetingTemplate: Sendable, Equatable {
    public let title: String
    /// Meeting participants ("go around the room"). Sections opt in via a
    /// `{ kind: participants }` todo entry.
    public let participants: [String]
    public internal(set) var durationMinutes: Int
    public let schedule: DailyMeetingWindow?
    /// Weekdays on which this template recurs.
    /// Empty ⇒ any day.
    public let days: [Weekday]
    public internal(set) var sections: [MeetingSection]

    public init(
        title: String,
        participants: [String] = [],
        durationMinutes: Int,
        schedule: DailyMeetingWindow? = nil,
        days: [Weekday] = [],
        sections: [MeetingSection]
    ) {
        self.title = title
        self.participants = participants
        self.durationMinutes = durationMinutes
        self.schedule = schedule
        self.days = days
        self.sections = sections
    }

    /// Every leaf path, in template order.
    public var allPaths: [String] {
        sections.flatMap { $0.items.map(\.path) }
    }

    public func item(at path: String) -> MeetingItem? {
        for section in sections {
            if let hit = section.items.first(where: { $0.path == path }) { return hit }
        }
        return nil
    }
}

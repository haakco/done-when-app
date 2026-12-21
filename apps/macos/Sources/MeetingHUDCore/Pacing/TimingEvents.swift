import Foundation

public enum TimingEventType: String, Sendable {
    case activated
    case deactivated
    case completed
    case uncompleted
}

public struct TimingEvent: Sendable, Equatable, Identifiable {
    public let id: String
    public let runId: String
    public let path: String
    public let eventType: TimingEventType
    public let timestamp: Date

    public init(id: String, runId: String, path: String, eventType: TimingEventType, timestamp: Date) {
        self.id = id
        self.runId = runId
        self.path = path
        self.eventType = eventType
        self.timestamp = timestamp
    }
}

public func getLastActivated(_ events: [TimingEvent], path: String) -> Date? {
    events.last { $0.path == path && $0.eventType == .activated }?.timestamp
}

public func isCurrentlyActive(_ events: [TimingEvent], path: String) -> Bool {
    events.last { $0.path == path }?.eventType == .activated
}

public func getCompletedPaths(_ events: [TimingEvent]) -> Set<String> {
    var completed = Set<String>()
    for event in events {
        if event.eventType == .completed { completed.insert(event.path) }
        if event.eventType == .uncompleted { completed.remove(event.path) }
    }
    return completed
}

import Foundation

/// Raw values follow Foundation's Gregorian weekday component.
public enum Weekday: Int, Sendable {
    case sunday = 1
    case monday, tuesday, wednesday, thursday, friday, saturday

    init?(templateName: String) {
        switch templateName.lowercased() {
        case "sun", "sunday": self = .sunday
        case "mon", "monday": self = .monday
        case "tue", "tuesday": self = .tuesday
        case "wed", "wednesday": self = .wednesday
        case "thu", "thursday": self = .thursday
        case "fri", "friday": self = .friday
        case "sat", "saturday": self = .saturday
        default: return nil
        }
    }
}

/// A same-day wall-clock window. A template without a window is ad hoc.
public struct DailyMeetingWindow: Sendable, Equatable {
    public let startMinutes: Int
    public let endMinutes: Int

    public init?(startTime: String, endTime: String) {
        guard let start = timeToMinutes(startTime), let end = timeToMinutes(endTime), end > start else {
            return nil
        }
        startMinutes = start
        endMinutes = end
    }

    public var durationMinutes: Int { endMinutes - startMinutes }
}

public func isScheduledTemplate(_ template: MeetingTemplate) -> Bool {
    template.schedule != nil
}

/// "HH:MM" (24h) → minutes since midnight, or nil if malformed. Accepts one or
/// two digits for the hour.
public func timeToMinutes(_ t: String) -> Int? {
    let parts = t.split(separator: ":", omittingEmptySubsequences: false)
    guard parts.count == 2,
        (1...2).contains(parts[0].count), parts[1].count == 2,
        parts.allSatisfy({ $0.allSatisfy(\.isNumber) }),
        let hour = Int(parts[0]), let minute = Int(parts[1]),
        (0...23).contains(hour), (0...59).contains(minute)
    else { return nil }
    return hour * 60 + minute
}

/// A missing wall-clock time (for example during a spring-forward gap) skips
/// that occurrence. Repeated times use their first occurrence on the local day.
private func localTime(on day: Date, minutes: Int, calendar: Calendar) -> Date? {
    guard
        let date = calendar.date(
            bySettingHour: minutes / 60, minute: minutes % 60, second: 0, of: day,
            matchingPolicy: .strict, repeatedTimePolicy: .first
        ), calendar.isDate(date, inSameDayAs: day)
    else { return nil }
    return date
}

public struct Occurrence: Sendable, Equatable {
    public let start: Date
    public let end: Date
    public init(start: Date, end: Date) {
        self.start = start
        self.end = end
    }
}

/// The next occurrence of a scheduled template at or after `now`.
///
/// Scans forward day by day for the soonest date whose weekday is in `days`
/// (empty ⇒ any day) on which the occurrence's END is still in the future.
/// Using the end (not the start) means a meeting already in progress *today* is
/// picked rather than being pushed a week out.
///
/// Same-day only: meetings that cross midnight are not supported.
public func nextOccurrence(_ t: MeetingTemplate, now: Date, calendar: Calendar = .current) -> Occurrence? {
    guard let window = t.schedule else { return nil }

    // Two weeks is enough to hit any weekday set; the daily case resolves on
    // the first or second iteration.
    for offset in 0..<14 {
        guard let day = calendar.date(byAdding: .day, value: offset, to: now) else { continue }
        let weekday = calendar.component(.weekday, from: day)
        guard t.days.isEmpty || t.days.contains(where: { $0.rawValue == weekday }) else { continue }
        guard let start = localTime(on: day, minutes: window.startMinutes, calendar: calendar),
            let end = localTime(on: day, minutes: window.endMinutes, calendar: calendar)
        else { continue }
        if end > now { return Occurrence(start: start, end: end) }
    }
    return nil
}

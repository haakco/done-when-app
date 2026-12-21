import Foundation

/// A date predicate using an intentionally bounded subset of iCalendar RRULE.
/// There is no DTSTART: omitted selectors leave that date component unrestricted.
public struct DateCondition: Sendable, Equatable {
    private enum Frequency: String, Sendable {
        case daily = "DAILY"
        case weekly = "WEEKLY"
        case monthly = "MONTHLY"
        case yearly = "YEARLY"
    }

    private struct Day: Sendable, Equatable {
        let weekday: Int
        let ordinal: Int?
    }

    public struct InvalidRule: Error, Sendable, CustomStringConvertible {
        public let description: String
    }

    private let frequency: Frequency
    private let months: [Int]
    private let monthDays: [Int]
    private let days: [Day]
    private let positions: [Int]

    public init(_ rule: String) throws {
        let body = rule.hasPrefix("RRULE:") ? String(rule.dropFirst(6)) : rule
        var parts: [String: String] = [:]
        let supported: Set<String> = ["FREQ", "BYMONTH", "BYMONTHDAY", "BYDAY", "BYSETPOS"]
        for part in body.split(separator: ";", omittingEmptySubsequences: false) {
            let pair = part.split(separator: "=", omittingEmptySubsequences: false)
            guard pair.count == 2, !pair[1].isEmpty else {
                throw InvalidRule(description: "Expected KEY=VALUE parts separated by semicolons")
            }
            let key = String(pair[0])
            guard supported.contains(key) else { throw InvalidRule(description: "Unsupported RRULE part: \(key)") }
            guard parts.updateValue(String(pair[1]), forKey: key) == nil else {
                throw InvalidRule(description: "Duplicate RRULE part: \(key)")
            }
        }
        guard let frequency = parts["FREQ"].flatMap(Frequency.init(rawValue:)) else {
            throw InvalidRule(description: "FREQ must be DAILY, WEEKLY, MONTHLY or YEARLY")
        }
        self.frequency = frequency
        months = try Self.integers(parts["BYMONTH"], key: "BYMONTH", limit: 12, signed: false)
        monthDays = try Self.integers(parts["BYMONTHDAY"], key: "BYMONTHDAY", limit: 31)
        positions = try Self.integers(parts["BYSETPOS"], key: "BYSETPOS", limit: 366)
        let weekdays = ["SU": 1, "MO": 2, "TU": 3, "WE": 4, "TH": 5, "FR": 6, "SA": 7]
        days = try (parts["BYDAY"]?.components(separatedBy: ",") ?? []).map { value in
            guard let weekday = weekdays[String(value.suffix(2))] else {
                throw InvalidRule(description: "BYDAY needs weekday codes MO, TU, WE, TH, FR, SA or SU")
            }
            let prefix = String(value.dropLast(2))
            let ordinal = try prefix.isEmpty ? nil : Self.integers(prefix, key: "BYDAY ordinal", limit: 53).first
            return Day(weekday: weekday, ordinal: ordinal)
        }
        if frequency == .weekly && !monthDays.isEmpty {
            throw InvalidRule(description: "BYMONTHDAY cannot be used with WEEKLY")
        }
        if days.contains(where: { $0.ordinal != nil }) && frequency != .monthly && frequency != .yearly {
            throw InvalidRule(description: "Ordinal BYDAY needs MONTHLY or YEARLY")
        }
        if !positions.isEmpty {
            guard frequency == .monthly || frequency == .yearly else {
                throw InvalidRule(description: "BYSETPOS is supported only with MONTHLY or YEARLY")
            }
            guard !months.isEmpty || !monthDays.isEmpty || !days.isEmpty else {
                throw InvalidRule(description: "BYSETPOS needs another BY selector")
            }
        }
    }

    private static func integers(_ raw: String?, key: String, limit: Int, signed: Bool = true) throws -> [Int] {
        guard let raw else { return [] }
        return try raw.components(separatedBy: ",").map { token in
            let digits = token.first == "-" || token.first == "+" ? token.dropFirst() : token[...]
            guard !digits.isEmpty, digits.allSatisfy({ $0.isASCII && $0.isNumber }),
                let value = Int(token), value != 0, value >= (signed ? -limit : 1), value <= limit,
                signed || token.first != "-"
            else {
                throw InvalidRule(description: "\(key) expects nonzero integers in \(signed ? -limit : 1)...\(limit)")
            }
            return value
        }
    }

    /// Uses Gregorian dates in the supplied calendar's time zone, ignoring time of day.
    public func matches(_ date: Date, calendar: Calendar = .current) -> Bool {
        var gregorian = Calendar(identifier: .gregorian)
        gregorian.timeZone = calendar.timeZone
        guard matchesSelectors(date, calendar: gregorian) else { return false }
        guard !positions.isEmpty else { return true }
        let component: Calendar.Component = frequency == .yearly ? .year : .month
        guard let interval = gregorian.dateInterval(of: component, for: date) else { return false }
        var candidates: [Date] = []
        var day = interval.start
        while day < interval.end {
            if matchesSelectors(day, calendar: gregorian) { candidates.append(day) }
            guard let next = gregorian.date(byAdding: .day, value: 1, to: day) else { return false }
            day = next
        }
        return positions.contains { position in
            let index = position > 0 ? position - 1 : candidates.count + position
            return candidates.indices.contains(index) && gregorian.isDate(candidates[index], inSameDayAs: date)
        }
    }

    private func matchesSelectors(_ date: Date, calendar: Calendar) -> Bool {
        let month = calendar.component(.month, from: date)
        if !months.isEmpty && !months.contains(month) { return false }
        let day = calendar.component(.day, from: date)
        guard let monthLength = calendar.range(of: .day, in: .month, for: date)?.count else { return false }
        if !monthDays.isEmpty && !monthDays.contains(where: { ($0 > 0 ? $0 : monthLength + $0 + 1) == day }) {
            return false
        }
        if days.isEmpty { return true }
        let weekday = calendar.component(.weekday, from: date)
        return days.contains { selector in
            guard selector.weekday == weekday else { return false }
            guard let ordinal = selector.ordinal else { return true }
            let scope: Calendar.Component = frequency == .yearly && months.isEmpty ? .year : .month
            guard let index = calendar.ordinality(of: .day, in: scope, for: date),
                let count = calendar.range(of: .day, in: scope, for: date)?.count
            else { return false }
            return ordinal > 0 ? (index - 1) / 7 + 1 == ordinal : -((count - index) / 7 + 1) == ordinal
        }
    }
}

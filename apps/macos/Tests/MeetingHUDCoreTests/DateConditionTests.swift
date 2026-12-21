import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Date conditions")
struct DateConditionTests {
    var calendar: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "Africa/Johannesburg")!
        return calendar
    }

    func date(_ year: Int, _ month: Int, _ day: Int) -> Date {
        calendar.date(from: DateComponents(year: year, month: month, day: day, hour: 12))!
    }

    @Test(arguments: [(2026, 2, 28), (2028, 2, 29), (2026, 4, 30), (2026, 12, 31)])
    func trailingWeeks(year: Int, month: Int, length: Int) throws {
        let last = try DateCondition("FREQ=MONTHLY;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1")
        let secondLast = try DateCondition("RRULE:FREQ=MONTHLY;BYMONTHDAY=-14,-13,-12,-11,-10,-9,-8")
        for day in 1...length {
            #expect(last.matches(date(year, month, day), calendar: calendar) == (day > length - 7))
            #expect(
                secondLast.matches(date(year, month, day), calendar: calendar)
                    == (day > length - 14 && day <= length - 7))
        }
    }

    @Test func quarterEndAndImpossibleDates() throws {
        let quarter = try DateCondition("FREQ=MONTHLY;BYMONTH=3,6,9,12;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1")
        for month in 1...12 {
            #expect(quarter.matches(date(2026, month, 28), calendar: calendar) == (month % 3 == 0))
            #expect(!quarter.matches(date(2026, month, 20), calendar: calendar))
        }
        let leapDay = try DateCondition("FREQ=YEARLY;BYMONTH=2;BYMONTHDAY=29")
        #expect(leapDay.matches(date(2028, 2, 29), calendar: calendar))
        #expect(!leapDay.matches(date(2026, 2, 28), calendar: calendar))
        #expect(!leapDay.matches(date(2026, 3, 1), calendar: calendar))
        #expect(try !DateCondition("FREQ=MONTHLY;BYMONTHDAY=31").matches(date(2026, 4, 30), calendar: calendar))
    }

    @Test func weekdaysOrdinalsAndPositions() throws {
        let lastFriday = try DateCondition("FREQ=MONTHLY;BYDAY=-1FR")
        let secondFriday = try DateCondition("FREQ=MONTHLY;BYDAY=-2FR")
        let lastWeekday = try DateCondition("FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1")
        for day in 1...30 {
            #expect(lastFriday.matches(date(2026, 11, day), calendar: calendar) == (day == 27))
            #expect(secondFriday.matches(date(2026, 11, day), calendar: calendar) == (day == 20))
            #expect(lastWeekday.matches(date(2026, 11, day), calendar: calendar) == (day == 30))
        }
        let weekly = try DateCondition("BYDAY=MO,TH;FREQ=WEEKLY")
        #expect(weekly.matches(date(2026, 11, 16), calendar: calendar))
        #expect(weekly.matches(date(2026, 11, 19), calendar: calendar))
        #expect(!weekly.matches(date(2026, 11, 20), calendar: calendar))
        let annualLast = try DateCondition("FREQ=YEARLY;BYDAY=-1FR")
        #expect(annualLast.matches(date(2026, 12, 25), calendar: calendar))
        #expect(!annualLast.matches(date(2026, 11, 27), calendar: calendar))
        let annualMonths = try DateCondition("FREQ=YEARLY;BYMONTH=6,12;BYDAY=1MO")
        #expect(annualMonths.matches(date(2026, 6, 1), calendar: calendar))
        #expect(annualMonths.matches(date(2026, 12, 7), calendar: calendar))
        let annualPosition = try DateCondition("FREQ=YEARLY;BYMONTH=6,12;BYDAY=MO;BYSETPOS=1,-1")
        #expect(annualPosition.matches(date(2026, 6, 1), calendar: calendar))
        #expect(annualPosition.matches(date(2026, 12, 28), calendar: calendar))
        #expect(!annualPosition.matches(date(2026, 12, 7), calendar: calendar))
    }

    @Test func timezoneAndDST() throws {
        let first = try DateCondition("FREQ=MONTHLY;BYMONTHDAY=1")
        let instant = ISO8601DateFormatter().date(from: "2026-10-31T22:30:00Z")!
        #expect(first.matches(instant, calendar: calendar))
        var utc = calendar
        utc.timeZone = TimeZone(secondsFromGMT: 0)!
        #expect(!first.matches(instant, calendar: utc))
        var newYork = calendar
        newYork.timeZone = TimeZone(identifier: "America/New_York")!
        let lastSunday = try DateCondition("FREQ=MONTHLY;BYDAY=SU;BYSETPOS=-1")
        let dstMonthEnd = newYork.date(from: DateComponents(year: 2026, month: 3, day: 29, hour: 12))!
        #expect(lastSunday.matches(dstMonthEnd, calendar: newYork))
    }

    @Test(arguments: [
        "", "BYDAY=FR", "FREQ=HOURLY", "FREQ=monthly", "FREQ=MONTHLY;", "FREQ=MONTHLY;;BYDAY=FR",
        "FREQ=MONTHLY;FREQ=YEARLY", "FREQ=MONTHLY;BYDAY=FR;BYDAY=MO", "FREQ=MONTHLY;INTERVAL=2",
        "FREQ=MONTHLY;COUNT=2", "FREQ=MONTHLY;UNTIL=20261231", "FREQ=MONTHLY;BYMONTH=0",
        "FREQ=MONTHLY;BYMONTH=13", "FREQ=MONTHLY;BYMONTHDAY=0", "FREQ=MONTHLY;BYMONTHDAY=-32",
        "FREQ=MONTHLY;BYMONTHDAY=1,", "FREQ=MONTHLY;BYDAY=0FR", "FREQ=MONTHLY;BYDAY=54MO",
        "FREQ=MONTHLY;BYDAY=Friday", "FREQ=MONTHLY;BYDAY=", "FREQ=MONTHLY;BYDAY= FR",
        "FREQ=DAILY;BYDAY=1MO", "FREQ=WEEKLY;BYMONTHDAY=1", "FREQ=MONTHLY;BYSETPOS=1",
        "FREQ=WEEKLY;BYDAY=MO;BYSETPOS=1", "FREQ=MONTHLY;BYDAY=MO;BYSETPOS=367",
        "FREQ=MONTHLY;BYMONTHDAY=99999999999999999999999999",
    ])
    func invalidRules(rule: String) {
        #expect(throws: DateCondition.InvalidRule.self) { try DateCondition(rule) }
    }

    @Test(arguments: ["true", "[]", "{}", "null", "'FREQ=MONTHLY;BYDAY=0FR'"])
    func invalidTemplateConditions(value: String) {
        let yaml = """
            title: Test
            durationMinutes: 30
            sections:
              - slug: s
                title: Discussion
                todos:
                  - slug: a
                    title: A
                    when: \(value)
            """
        guard case .failure(let failure) = parseMeetingYaml(yaml) else {
            Issue.record("Expected an invalid condition to fail")
            return
        }
        #expect(failure.errors.contains { $0.message.contains("when") && $0.message.contains("s/a") })
    }

    @Test func allEntryKindsAndEmptySections() throws {
        let yaml = """
            title: Test
            durationMinutes: 30
            participants: [Alice, Bob]
            sections:
              - slug: s
                title: Discussion
                todos:
                  - kind: participants
                    when: FREQ=MONTHLY;BYMONTHDAY=1
                  - kind: rating
                    slug: rate
                    title: Rate
                    when: FREQ=MONTHLY;BYMONTHDAY=1
                items:
                  - slug: prompt
                    title: Prompt
                    when: FREQ=MONTHLY;BYMONTHDAY=1
            """
        let excluded = try parseMeetingYaml(resolveMeetingYaml(yaml, on: date(2026, 11, 2), calendar: calendar)).get()
        #expect(excluded.allPaths == ["s/section"])
        #expect(excluded.sections[0].checkableItems.map(\.path) == ["s/section"])
        #expect(
            applyingRollCall(excluded, attendance: RollCall(present: ["Alice"]), runId: "r").allPaths == ["s/section"])
        let included = try parseMeetingYaml(resolveMeetingYaml(yaml, on: date(2026, 11, 1), calendar: calendar)).get()
        #expect(included.allPaths == ["s/section", "s/alice", "s/bob", "s/rate", "s/prompt"])
        #expect(included.sections[0].items.last?.kind == .item)
    }
}

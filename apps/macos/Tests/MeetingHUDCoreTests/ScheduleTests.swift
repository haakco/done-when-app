import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Scheduling")
struct ScheduleTests {

    func date(_ iso: String) -> Date {
        ISO8601.date(from: iso)!
    }

    @Test("A meeting already under way today is the next occurrence")
    func inProgressToday() throws {
        // 2026-10-29 is a Thursday.
        let window = try #require(DailyMeetingWindow(startTime: "13:30", endTime: "14:30"))
        let template = MeetingTemplate(
            title: "T",
            durationMinutes: 60, schedule: window,
            days: [.thursday],
            sections: []
        )
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .current
        let now = calendar.date(from: DateComponents(year: 2026, month: 10, day: 29, hour: 13, minute: 45))!
        let occurrence = try #require(nextOccurrence(template, now: now, calendar: calendar))
        #expect(calendar.component(.day, from: occurrence.start) == 29)
        #expect(calendar.component(.hour, from: occurrence.start) == 13)
    }

    @Test("Past today's end, it rolls to the next matching weekday")
    func rollsForward() throws {
        let window = try #require(DailyMeetingWindow(startTime: "13:30", endTime: "14:30"))
        let template = MeetingTemplate(
            title: "T",
            durationMinutes: 60, schedule: window,
            days: [.thursday],
            sections: []
        )
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .current
        let now = calendar.date(from: DateComponents(year: 2026, month: 10, day: 29, hour: 15, minute: 0))!
        let occurrence = try #require(nextOccurrence(template, now: now, calendar: calendar))
        #expect(calendar.component(.day, from: occurrence.start) == 5)  // 5 Nov
        #expect(calendar.component(.month, from: occurrence.start) == 11)
    }

    @Test(
        "Afternoon occurrences retain local clock time on both DST transitions",
        arguments: [
            (3, 8), (11, 1),
        ])
    func daylightSavingTime(month: Int, day: Int) throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = try #require(TimeZone(identifier: "America/New_York"))
        let now = try #require(calendar.date(from: DateComponents(year: 2026, month: month, day: day)))
        let window = try #require(DailyMeetingWindow(startTime: "13:30", endTime: "14:30"))
        let template = MeetingTemplate(title: "T", durationMinutes: 60, schedule: window, sections: [])
        let occurrence = try #require(nextOccurrence(template, now: now, calendar: calendar))
        #expect(calendar.isDate(occurrence.start, inSameDayAs: now))
        #expect(calendar.component(.hour, from: occurrence.start) == 13)
        #expect(calendar.component(.minute, from: occurrence.start) == 30)
        #expect(calendar.component(.hour, from: occurrence.end) == 14)
    }

    @Test("A missing local time skips the spring-forward day")
    func missingTime() throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = try #require(TimeZone(identifier: "America/New_York"))
        let now = try #require(calendar.date(from: DateComponents(year: 2026, month: 3, day: 8)))
        let window = try #require(DailyMeetingWindow(startTime: "02:15", endTime: "03:15"))
        let template = MeetingTemplate(title: "T", durationMinutes: 60, schedule: window, sections: [])
        let occurrence = try #require(nextOccurrence(template, now: now, calendar: calendar))
        #expect(calendar.component(.day, from: occurrence.start) == 9)
        #expect(calendar.component(.hour, from: occurrence.start) == 2)
    }

    @MainActor
    @Test("An ad-hoc template has no occurrence and anchors at now")
    func adHoc() {
        let template = MeetingTemplate(title: "T", durationMinutes: 45, sections: [])
        #expect(nextOccurrence(template, now: Date()) == nil)
        let anchor = MeetingStore.anchor(for: template, now: date("2026-10-29T10:17:42.000Z"))
        #expect(anchor.durationMinutes == 45)
        // Floored to the minute so the time pickers stay exact.
        #expect(Calendar.current.component(.second, from: anchor.startedAt) == 0)
    }
}

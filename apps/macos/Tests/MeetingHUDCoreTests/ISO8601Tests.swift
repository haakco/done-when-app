import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Timestamps")
struct ISO8601Tests {

    @Test("Round-trips stored UTC timestamps with milliseconds")
    func roundTrip() {
        let text = "2026-10-30T09:08:00.000Z"
        let date = ISO8601.date(from: text)
        #expect(date != nil)
        #expect(ISO8601.string(from: date!) == text)
    }

    @Test("Compact stamps match the history filename format")
    func compact() {
        #expect(ISO8601.compact(ISO8601.date(from: "2026-10-30T09:08:00.000Z")!) == "20261030T090800")
    }
}

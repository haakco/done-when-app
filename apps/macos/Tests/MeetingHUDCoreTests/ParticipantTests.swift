import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Participant ordering")
struct ParticipantTests {

    /// Fixed hash values preserve participant ordering in saved runs.
    @Test(
        "FNV-1a preserves established hash values",
        arguments: [
            ("", UInt32(2_166_136_261)),
            ("a", UInt32(3_826_002_220)),
            ("run-1 retro carl", UInt32(2_092_160_234)),
        ])
    func hashParity(input: String, expected: UInt32) {
        #expect(hashStr(input) == expected)
    }

    @Test("Random order is stable per run and differs between runs")
    func stablePerRun() {
        let section = MeetingSection(
            slug: "retro", path: "retro", title: "Retro", weight: 1,
            items: [MeetingItem(slug: "section", path: "retro/section", title: "Section", kind: .item)]
                + ["carl", "chris", "dallas", "heidi"].map {
                    MeetingItem(slug: $0, path: "retro/\($0)", title: $0, kind: .todo, isParticipant: true)
                },
            participantOrder: .random
        )
        let template = MeetingTemplate(title: "T", durationMinutes: 30, sections: [section])

        let a = materializeParticipants(template, runId: "run-a").sections[0].items.map(\.slug)
        let b = materializeParticipants(template, runId: "run-b").sections[0].items.map(\.slug)

        #expect(a == materializeParticipants(template, runId: "run-a").sections[0].items.map(\.slug))
        #expect(a != b)
        // The synthetic item keeps its place; only the roster block is shuffled.
        #expect(a.first == "section")
        #expect(Set(a) == Set(b))
    }

    @Test("Sequential order is left alone")
    func sequentialUntouched() {
        let section = MeetingSection(
            slug: "s", path: "s", title: "S", weight: 1,
            items: ["a", "b"].map {
                MeetingItem(slug: $0, path: "s/\($0)", title: $0, kind: .todo, isParticipant: true)
            },
            participantOrder: .sequential
        )
        let template = MeetingTemplate(title: "T", durationMinutes: 10, sections: [section])
        #expect(materializeParticipants(template, runId: "x").sections[0].items.map(\.slug) == ["a", "b"])
    }
}

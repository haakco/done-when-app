import Foundation
import Testing

@testable import MeetingHUDCore

/// The rail's invariants, as stated in `docs/design/RAIL.md`.
@Suite("Rail layout invariants")
struct RailInvariantTests {

    let start = Date(timeIntervalSince1970: 1_700_000_000)

    func template(duration: Int = 60) -> MeetingTemplate {
        func section(_ slug: String, weight: Double, todos: [String]) -> MeetingSection {
            MeetingSection(
                slug: slug,
                path: slug,
                title: slug.capitalized,
                weight: weight,
                items: [MeetingItem(slug: "section", path: "\(slug)/section", title: "Section", kind: .item)]
                    + todos.map {
                        MeetingItem(slug: $0, path: "\(slug)/\($0)", title: $0, kind: .todo)
                    }
            )
        }
        return MeetingTemplate(
            title: "T",
            durationMinutes: duration,
            sections: [
                section("intro", weight: 1, todos: ["hello", "agenda"]),
                section("body", weight: 3, todos: ["one", "two", "three"]),
                section("close", weight: 1, todos: ["wrap"]),
            ]
        )
    }

    @Test func largeWeightsStillShareTheWholeMeeting() {
        var template = template()
        for index in template.sections.indices { template.sections[index].weight = .greatestFiniteMagnitude }
        let pacing = computePacing(template: template, events: [], completedPaths: [], now: start, startedAt: start)
        #expect(pacing.sections.map(\.allocatedMs) == Array(repeating: pacing.totalMs / 3, count: 3))
    }

    /// Walk the meeting forward, recording the events the UI would record.
    func layout(
        at minutesIn: Double,
        events: [(path: String, type: TimingEventType, minute: Double)],
        duration: Int = 60,
        activePath: String? = nil
    ) -> (RailLayout, PacingState) {
        let template = template(duration: duration)
        let log = events.map {
            TimingEvent(
                id: UUID().uuidString,
                runId: "run",
                path: $0.path,
                eventType: $0.type,
                timestamp: start.addingTimeInterval($0.minute * 60)
            )
        }
        let now = start.addingTimeInterval(minutesIn * 60)
        let pacing = computePacing(
            template: template,
            events: log,
            completedPaths: getCompletedPaths(log),
            now: now,
            startedAt: start
        )
        return (computeRailLayout(template: template, pacing: pacing, activePath: activePath), pacing)
    }

    @Test("I1 — sections tile the rail")
    func sectionsTile() {
        let (rail, _) = layout(at: 20, events: [("intro/section", .activated, 0)])
        #expect(abs(rail.sections.first!.top) < 1e-9)
        for (a, b) in zip(rail.sections, rail.sections.dropFirst()) {
            #expect(abs(a.bottom - b.top) < 1e-9)
        }
        #expect(abs(rail.sections.last!.bottom - 1) < 1e-9)
    }

    @Test("I2 — leaves tile their section")
    func leavesTile() {
        let (rail, _) = layout(
            at: 25,
            events: [
                ("intro/section", .activated, 0),
                ("intro/section", .deactivated, 4),
                ("intro/hello", .activated, 4),
                ("intro/hello", .completed, 9),
                ("body/one", .activated, 9),
            ],
            activePath: "body/one"
        )
        for section in rail.sections {
            let blocks = rail.blocks.filter { $0.path.hasPrefix("\(section.slug)/") }
            #expect(abs(blocks.first!.top - section.top) < 1e-9)
            #expect(abs(blocks.last!.bottom - section.bottom) < 1e-9)
            for (a, b) in zip(blocks, blocks.dropFirst()) {
                #expect(abs(a.bottom - b.top) < 1e-9)
            }
        }
    }

    @Test("I3 — filled pixels equal elapsed time")
    func fillEqualsElapsed() {
        let (rail, pacing) = layout(
            at: 31,
            events: [
                ("intro/section", .activated, 0),
                ("intro/section", .deactivated, 3),
                ("intro/hello", .activated, 3),
                ("intro/hello", .completed, 12),
                ("body/one", .activated, 12),
                ("body/one", .deactivated, 20),
                ("body/two", .activated, 20),
            ],
            activePath: "body/two"
        )
        let filled = rail.blocks.reduce(0.0) { $0 + $1.fill.span + $1.overFill.span }
        #expect(abs(filled * pacing.totalMs - pacing.elapsedMs) < 1)
    }

    @Test("I4 — in linear flow the last fill meets the now-line")
    func fillMeetsNow() {
        let (rail, _) = layout(
            at: 18,
            events: [
                ("intro/section", .activated, 0),
                ("intro/section", .deactivated, 5),
                ("intro/hello", .activated, 5),
                ("intro/hello", .completed, 11),
                ("intro/agenda", .activated, 11),
            ],
            activePath: "intro/agenda"
        )
        let lastFilled = rail.blocks.last { $0.fill.span > 0 || $0.overFill.span > 0 }!
        let bottom = max(lastFilled.fill.bottom, lastFilled.overFill.bottom)
        #expect(abs(bottom - rail.nowLine) < 1e-9)
    }

    @Test("Fill never escapes its block")
    func fillFitsInsideBlock() {
        let (rail, _) = layout(
            at: 48,
            events: [
                ("intro/section", .activated, 0),
                ("intro/section", .deactivated, 2),
                ("body/one", .activated, 2),
            ],
            activePath: "body/one"
        )
        for block in rail.blocks {
            #expect(block.fill.top >= block.top - 1e-9)
            #expect(block.overFill.bottom <= block.bottom + 1e-9)
        }
    }

    @Test("All-zero weights record elapsed time and leave future time neutral")
    func allZeroWeights() {
        var template = template()
        for index in template.sections.indices { template.sections[index].weight = 0 }
        let events = [
            TimingEvent(
                id: "1", runId: "run", path: "intro/section", eventType: .activated, timestamp: start
            )
        ]
        let pacing = computePacing(
            template: template, events: events, completedPaths: [],
            now: start.addingTimeInterval(600), startedAt: start
        )
        let rail = computeRailLayout(template: template, pacing: pacing, activePath: "intro/section")
        #expect(pacing.sections.allSatisfy { $0.allocatedMs == $0.elapsedMs })
        #expect(pacing.todoAllocations.values.allSatisfy { $0.allocatedMs == $0.elapsedMs })
        #expect(abs(rail.sections.last!.bottom - rail.nowLine) < 1e-9)
        let fillMs = rail.blocks.reduce(0) { $0 + $1.fill.span + $1.overFill.span } * pacing.totalMs
        #expect(abs(fillMs - 600_000) < 1)
    }

    @Test("Overtime pushes the now-line past the end and sections past 1")
    func overtime() {
        let (rail, pacing) = layout(
            at: 72,
            events: [("intro/section", .activated, 0)],
            activePath: "intro/section"
        )
        #expect(rail.nowLine > 1)
        #expect(pacing.remainingMs == 0)
        #expect(rail.sections.last!.bottom > 1)
    }
}

@Suite("Water-filling")
struct WaterFillTests {

    @Test("An untouched pool splits evenly")
    func evenSplit() {
        #expect(waterFillLevel([0, 0, 0], pool: 300) == 100)
    }

    @Test("A todo over the waterline keeps its elapsed and compresses the rest")
    func overrunCompresses() {
        // 200 already spent by one todo, 300 in the pool: the overrun keeps its
        // 200 and the other two share the remaining 100.
        let level = waterFillLevel([200, 0, 0], pool: 300)
        #expect(level == 50)
        #expect(max(200, level) + max(0, level) + max(0, level) == 300)
    }

    @Test("When the pool is exactly the elapsed already spent, claims collapse onto it")
    func overtimeCollapse() {
        // Overtime: no future share left, so the pool is just what has been
        // spent and every claim lands on its own elapsed time.
        let elapsed: [Millis] = [120, 60]
        let level = waterFillLevel(elapsed, pool: 180)
        #expect(elapsed.reduce(0) { $0 + max($1, level) } == 180)
        #expect(waterFillLevel([120, 0], pool: 120) == 0)
    }

    @Test("An in-progress todo's claim holds steady while it is under the line")
    func claimHoldsSteady() {
        // One section, one incomplete todo among three: as the clock advances,
        // the todo's claim should not grow until it passes the waterline.
        let template = MeetingTemplate(
            title: "T",
            durationMinutes: 30,
            sections: [
                MeetingSection(
                    slug: "s", path: "s", title: "S", weight: 1,
                    items: [
                        MeetingItem(slug: "section", path: "s/section", title: "Section", kind: .item),
                        MeetingItem(slug: "a", path: "s/a", title: "A", kind: .todo),
                        MeetingItem(slug: "b", path: "s/b", title: "B", kind: .todo),
                        MeetingItem(slug: "c", path: "s/c", title: "C", kind: .todo),
                    ]
                )
            ]
        )
        let start = Date(timeIntervalSince1970: 1_700_000_000)
        let events = [
            TimingEvent(
                id: "1", runId: "r", path: "s/a", eventType: .activated, timestamp: start
            )
        ]
        func claim(afterMinutes: Double) -> Millis {
            computePacing(
                template: template, events: events, completedPaths: [],
                now: start.addingTimeInterval(afterMinutes * 60), startedAt: start
            ).todoAllocations["s/a"]!.allocatedMs
        }
        // 30m across three todos ⇒ ~10m each; at 2m and 5m in, A is still under.
        #expect(abs(claim(afterMinutes: 2) - claim(afterMinutes: 5)) < 1000)
        // Past the waterline the claim tracks the clock.
        #expect(claim(afterMinutes: 20) > claim(afterMinutes: 5))
    }
}

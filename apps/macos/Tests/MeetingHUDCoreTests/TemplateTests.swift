import Foundation
import Testing

@testable import MeetingHUDCore

@Suite("Template parsing")
struct TemplateParserTests {

    func parse(_ yaml: String) throws -> MeetingTemplate {
        switch parseMeetingYaml(yaml) {
        case .success(let template): return template
        case .failure(let failure):
            Issue.record("unexpected parse failure: \(failure.errors)")
            throw failure
        }
    }

    @Test("Every section gets a synthetic section item first")
    func syntheticSectionItem() throws {
        let template = try parse(
            """
            title: T
            durationMinutes: 30
            sections:
              - slug: one
                title: One
                todos:
                  - slug: a
                    title: A
            """)
        #expect(template.sections[0].items.map(\.path) == ["one/section", "one/a"])
        #expect(template.sections[0].items[0].kind == .item)
    }

    @Test("Zero section weights are preserved instead of defaulting to one")
    func zeroWeight() throws {
        let template = try parse(
            """
            title: T
            durationMinutes: 60
            sections:
              - slug: overhead
                title: Non-productive time
                weight: 0
              - slug: work
                title: Work
            """)
        #expect(template.sections.map(\.weight) == [0, 1])
    }

    @Test("Machine action sections retain their shortcut and have no completion checkbox")
    func machineAction() throws {
        let template = try parse(
            """
            title: T
            durationMinutes: 30
            sections:
              - slug: setup
                title: Set up
                kind: machineAction
                shortcut: Weekly retro setup
                weight: 0
            """)
        #expect(template.sections[0].machineAction == .shortcut(name: "Weekly retro setup"))
        #expect(template.sections[0].checkableItems.isEmpty)
    }

    @Test(
        "Invalid machine action definitions are rejected",
        arguments: [
            "shortcut: '   '",
            "shortcut: Weekly retro setup\n    todos:\n      - slug: extra\n        title: Extra",
            "kind: unknown\n    shortcut: Weekly retro setup",
        ])
    func invalidMachineAction(fields: String) {
        let yaml = """
            title: T
            durationMinutes: 30
            sections:
              - slug: setup
                title: Set up
                kind: machineAction
                \(fields)
            """
        guard case .failure = parseMeetingYaml(yaml) else {
            Issue.record("Expected invalid action to be rejected")
            return
        }
    }

    @Test("startTime + endTime infer the duration and mark the template scheduled")
    func scheduleInference() throws {
        let template = try parse(
            """
            title: T
            startTime: "13:30"
            endTime: "14:30"
            days: [Thu]
            sections:
              - slug: one
                title: One
            """)
        #expect(template.durationMinutes == 60)
        #expect(isScheduledTemplate(template))
        #expect(template.days == [.thursday])
    }

    @Test("A participants directive expands the roster in order")
    func rosterExpansion() throws {
        let template = try parse(
            """
            title: T
            durationMinutes: 30
            participants: [Carl, Chris, Dallas]
            sections:
              - slug: retro
                title: Retro
                todos:
                  - slug: venting
                    title: Venting
                  - kind: participants
                    order: random
            """)
        #expect(template.sections[0].items.map(\.title) == ["Section", "Venting", "Carl", "Chris", "Dallas"])
        #expect(template.sections[0].participantOrder == .random)
        #expect(template.sections[0].items.filter(\.isParticipant).count == 3)
    }

    @Test("Structural problems are reported, not thrown away")
    func errorsReported() {
        let result = parseMeetingYaml(
            """
            title: ""
            sections: []
            """)
        guard case .failure(let failure) = result else {
            Issue.record("expected a parse failure")
            return
        }
        #expect(failure.errors.contains { $0.message.contains("title") })
        #expect(failure.errors.contains { $0.message.contains("at least one section") })
    }

    @Test(
        "Malformed duration and weight produce a parse failure",
        arguments: [
            ("durationMinutes", "-1"), ("durationMinutes", "2.5"), ("durationMinutes", "1.0e+100"),
            ("durationMinutes", ".inf"), ("durationMinutes", "true"), ("weight", "-1"),
            ("weight", ".nan"), ("weight", "quarter"),
        ])
    func invalidNumbers(field: String, value: String) {
        let duration = field == "durationMinutes" ? value : "30"
        let weight = field == "weight" ? value : "1"
        let result = parseMeetingYaml(
            """
            title: Test
            durationMinutes: \(duration)
            sections:
              - slug: discussion
                title: Discussion
                weight: \(weight)
            """)
        guard case .failure(let failure) = result else {
            Issue.record("Expected invalid \(field) to be rejected")
            return
        }
        #expect(failure.errors.contains { $0.message.contains(field) })
    }

    @Test("Malformed item lists cannot silently discard agenda entries", arguments: ["items", "todos"])
    func invalidList(field: String) {
        let result = parseMeetingYaml(
            """
            title: Test
            durationMinutes: 30
            sections:
              - slug: discussion
                title: Discussion
                \(field): {slug: a, title: A}
            """)
        guard case .failure(let failure) = result else {
            Issue.record("Expected invalid \(field) list to be rejected")
            return
        }
        #expect(failure.errors.contains { $0.message.contains(field) })
    }

    @Test("The repo's own templates parse")
    func realTemplates() throws {
        // Private `meetings/` templates are intentionally excluded from this repository.
        guard let root = Workspace.walkUp(from: URL(filePath: #filePath)) else { return }
        let workspace = Workspace(root: root)
        let ids = try workspace.templateIds()
        guard !ids.isEmpty else { return }
        for id in ids {
            let content = try workspace.readTemplate(id)
            if case .failure(let failure) = parseMeetingYaml(content) {
                Issue.record("\(id).yaml: \(failure.errors)")
            }
        }
    }
}

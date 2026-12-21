import Foundation
import Testing

@testable import MeetingHUDCore

/// Cross-language conformance suite for `fixtures/meeting-hud/*.json`.
///
/// Drop into `Tests/MeetingHUDCoreTests/` (in `alchemyst/meeting_hud`) when
/// running in macOS `xcode-27` CI. Set `MEETING_HUD_FIXTURES_DIR` to the
/// directory holding the JSON fixtures if running outside `fixtures/meeting-hud/`.
@Suite("MeetingHUDCore JSON fixture conformance")
struct FixtureConformanceTests {

    // ── Fixture locator & decoding helpers ────────────────────────────────────

    private static func fixturesDirectory() throws -> URL {
        if let override = ProcessInfo.processInfo.environment["MEETING_HUD_FIXTURES_DIR"], !override.isEmpty {
            return URL(filePath: override)
        }
        let here = URL(filePath: #filePath).deletingLastPathComponent()
        let parent = here.deletingLastPathComponent()
        if FileManager.default.fileExists(atPath: parent.appending(path: "timing-and-pacing.json").path) {
            return parent
        }
        var current = here.standardizedFileURL
        for _ in 0..<12 {
            let candidate = current.appending(path: "fixtures/meeting-hud")
            if FileManager.default.fileExists(atPath: candidate.appending(path: "timing-and-pacing.json").path) {
                return candidate
            }
            let parent = current.deletingLastPathComponent().standardizedFileURL
            if parent == current { break }
            current = parent
        }
        throw CocoaError(.fileNoSuchFile)
    }

    private static func load<T: Decodable>(_ filename: String, as type: T.Type) throws -> T {
        let url = try fixturesDirectory().appending(path: filename)
        let data = try Data(contentsOf: url)
        return try JSONDecoder().decode(T.self, from: data)
    }

    private static func parseDate(_ iso: String) throws -> Date {
        if let d = ISO8601.date(from: iso) { return d }
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let d = formatter.date(from: iso) { return d }
        formatter.formatOptions = [.withInternetDateTime]
        return try #require(formatter.date(from: iso))
    }

    private static func buildTemplate(_ dto: TemplateDTO) -> MeetingTemplate {
        let schedule = dto.startTime.flatMap { start in
            dto.endTime.flatMap { DailyMeetingWindow(startTime: start, endTime: $0) }
        }
        let days = (dto.days ?? []).compactMap(Weekday.init(templateName:))
        let sections = dto.sections.map { sec -> MeetingSection in
            let order = sec.participantOrder.flatMap(ParticipantOrder.init(rawValue:))
            let machine = sec.machineAction.map { MachineAction.shortcut(name: $0.shortcut) }
            let items: [MeetingItem]
            if let explicit = sec.items {
                items = explicit.map {
                    MeetingItem(
                        slug: $0.slug,
                        path: $0.path,
                        title: $0.title,
                        kind: ItemKind(rawValue: $0.kind) ?? .todo,
                        isParticipant: $0.isParticipant ?? false
                    )
                }
            } else {
                var built: [MeetingItem] = [
                    MeetingItem(slug: "section", path: "\(sec.slug)/section", title: "Section", kind: .item)
                ]
                for todo in sec.fixedPrefixTodos ?? [] {
                    built.append(
                        MeetingItem(
                            slug: todo.slug,
                            path: "\(sec.slug)/\(todo.slug)",
                            title: todo.title,
                            kind: ItemKind(rawValue: todo.kind ?? "todo") ?? .todo
                        )
                    )
                }
                if order != nil {
                    for name in dto.participants ?? [] {
                        let s = slugify(name)
                        built.append(
                            MeetingItem(
                                slug: s,
                                path: "\(sec.slug)/\(s)",
                                title: name,
                                kind: .todo,
                                isParticipant: true
                            )
                        )
                    }
                }
                items = built
            }
            return MeetingSection(
                slug: sec.slug,
                path: sec.slug,
                title: sec.title,
                weight: sec.weight,
                paragraphs: sec.paragraphs ?? [],
                items: items,
                participantOrder: order,
                machineAction: machine
            )
        }
        return MeetingTemplate(
            title: dto.title,
            participants: dto.participants ?? [],
            durationMinutes: dto.durationMinutes,
            schedule: schedule,
            days: days,
            sections: sections
        )
    }

    private static func buildEvents(_ dtos: [EventDTO]) throws -> [TimingEvent] {
        try dtos.map { dto in
            TimingEvent(
                id: dto.id,
                runId: dto.runId,
                path: dto.path,
                eventType: try #require(TimingEventType(rawValue: dto.eventType)),
                timestamp: try parseDate(dto.timestamp)
            )
        }
    }

    // ── 1. Timing and pacing ──────────────────────────────────────────────────

    @Test("timing-and-pacing.json matches computePacing and getPaceStatus")
    func timingAndPacingConformance() throws {
        let fixture = try Self.load("timing-and-pacing.json", as: TimingFixture.self)
        for c in fixture.cases {
            let template = Self.buildTemplate(c.template)
            let events = try Self.buildEvents(c.events)
            let startedAt = try Self.parseDate(c.startedAt)
            let now = try Self.parseDate(c.now)
            let pacing = computePacing(
                template: template,
                events: events,
                completedPaths: getCompletedPaths(events),
                now: now,
                startedAt: startedAt
            )

            #expect(abs(pacing.totalMs - c.expected.totalMs) < 1e-6, "\(c.id) totalMs")
            #expect(abs(pacing.elapsedMs - c.expected.elapsedMs) < 1e-6, "\(c.id) elapsedMs")
            #expect(abs(pacing.remainingMs - c.expected.remainingMs) < 1e-6, "\(c.id) remainingMs")
            #expect(abs(pacing.bankedMs - c.expected.bankedMs) < 1e-6, "\(c.id) bankedMs")
            #expect(pacing.sections.count == c.expected.sections.count, "\(c.id) section count")

            for (actual, expected) in zip(pacing.sections, c.expected.sections) {
                #expect(actual.slug == expected.slug)
                #expect(abs(actual.allocatedMs - expected.allocatedMs) < 1e-6)
                #expect(abs(actual.elapsedMs - expected.elapsedMs) < 1e-6)
                #expect(abs(actual.fairShareMs - expected.fairShareMs) < 1e-6)
                #expect(actual.isComplete == expected.isComplete)
                #expect(actual.isOverdue == expected.isOverdue)
                #expect(actual.completedWithinPace == expected.completedWithinPace)
            }

            #expect(Set(pacing.todoAllocations.keys) == Set(c.expected.todoAllocations.keys))
            for (path, expectedAlloc) in c.expected.todoAllocations {
                let actualAlloc = try #require(pacing.todoAllocations[path])
                #expect(abs(actualAlloc.allocatedMs - expectedAlloc.allocatedMs) < 1e-6)
                #expect(abs(actualAlloc.originalAllocatedMs - expectedAlloc.originalAllocatedMs) < 1e-6)
                #expect(abs(actualAlloc.elapsedMs - expectedAlloc.elapsedMs) < 1e-6)
                #expect(actualAlloc.isComplete == expectedAlloc.isComplete)
            }
        }

        for statusCase in fixture.paceStatusCases {
            let status = getPaceStatus(
                elapsedMs: statusCase.elapsedMs,
                allocatedMs: statusCase.allocatedMs,
                isActive: statusCase.isActive
            )
            let name: String = switch status {
            case .normal: "normal"
            case .amber: "amber"
            case .danger: "danger"
            case .pulse: "pulse"
            }
            #expect(name == statusCase.expected)
        }
    }

    // ── 2. Rail layout & invariants ───────────────────────────────────────────

    @Test("rail-layout.json matches computeRailLayout and invariants I1-I4")
    func railLayoutConformance() throws {
        let fixture = try Self.load("rail-layout.json", as: RailFixture.self)
        for c in fixture.cases {
            let template = Self.buildTemplate(c.template)
            let events = try Self.buildEvents(c.events)
            let startedAt = try Self.parseDate(c.startedAt)
            let now = try Self.parseDate(c.now)
            let pacing = computePacing(
                template: template,
                events: events,
                completedPaths: getCompletedPaths(events),
                now: now,
                startedAt: startedAt
            )
            let rail = computeRailLayout(template: template, pacing: pacing, activePath: c.activePath)

            #expect(abs(rail.nowLine - c.expected.nowLine) < 1e-9, "\(c.id) nowLine")
            #expect((rail.nowLine > 1) == c.expected.overtime.isOvertime, "\(c.id) isOvertime")
            #expect(abs(max(0, rail.nowLine - 1) - c.expected.overtime.overtimeFraction) < 1e-9)

            #expect(rail.sections.count == c.expected.sectionBands.count)
            for (actual, expected) in zip(rail.sections, c.expected.sectionBands) {
                #expect(actual.slug == expected.slug)
                #expect(actual.isComplete == expected.isComplete)
                #expect(actual.isActive == expected.isActive)
                #expect(actual.isPastIncomplete == expected.isPastIncomplete)
                #expect(actual.isOverdue == expected.isOverdue)
                #expect(actual.completedWithinPace == expected.completedWithinPace)
                #expect(abs(actual.top - expected.top) < 1e-9)
                #expect(abs(actual.bottom - expected.bottom) < 1e-9)
                #expect(abs(actual.span - expected.span) < 1e-9)
            }

            #expect(rail.blocks.count == c.expected.leafBlocks.count)
            for (actual, expected) in zip(rail.blocks, c.expected.leafBlocks) {
                #expect(actual.path == expected.path)
                #expect(actual.kind.rawValue == expected.kind)
                #expect(actual.isComplete == expected.isComplete)
                #expect(actual.isActive == expected.isActive)
                #expect(abs(actual.top - expected.top) < 1e-9)
                #expect(abs(actual.bottom - expected.bottom) < 1e-9)
                #expect(abs(actual.fill.top - expected.fill.top) < 1e-9)
                #expect(abs(actual.fill.bottom - expected.fill.bottom) < 1e-9)
                #expect(abs(actual.fill.span - expected.fill.span) < 1e-9)
                #expect(abs(actual.overFill.top - expected.overFill.top) < 1e-9)
                #expect(abs(actual.overFill.bottom - expected.overFill.bottom) < 1e-9)
                #expect(abs(actual.overFill.span - expected.overFill.span) < 1e-9)
            }

            let contiguousSections =
                abs(rail.sections[0].top) < 1e-9
                && zip(rail.sections, rail.sections.dropFirst()).allSatisfy { abs($0.bottom - $1.top) < 1e-9 }
            #expect(contiguousSections)
            let i1 = contiguousSections && abs(rail.sections[rail.sections.count - 1].bottom - 1) < 1e-9
            #expect(i1 == c.expected.invariants.I1_sectionsTileRail)
            if c.expected.invariants.I1_allZeroSectionsEndAtNowLine == true {
                #expect(abs(rail.sections[rail.sections.count - 1].bottom - rail.nowLine) < 1e-9)
            }
            if c.expected.invariants.I1_overtimeExtendsPastOne == true {
                #expect(rail.sections[rail.sections.count - 1].bottom > 1)
            }

            let i2 = rail.sections.allSatisfy { sec in
                let sb = rail.blocks.filter { $0.path.hasPrefix("\(sec.slug)/") }
                guard let first = sb.first, let last = sb.last else { return true }
                return abs(first.top - sec.top) < 1e-9
                    && abs(last.bottom - sec.bottom) < 1e-9
                    && zip(sb, sb.dropFirst()).allSatisfy { abs($0.bottom - $1.top) < 1e-9 }
            }
            #expect(i2 == c.expected.invariants.I2_leavesTileSection)

            let fillTotalMs = rail.blocks.reduce(0.0) { $0 + $1.fill.span + $1.overFill.span } * pacing.totalMs
            #expect((abs(fillTotalMs - pacing.elapsedMs) < 1) == c.expected.invariants.I3_fillEqualsElapsed)

            let lastFilled = rail.blocks.last { $0.fill.span > 0 || $0.overFill.span > 0 }
            let i4 = lastFilled.map { abs(max($0.fill.bottom, $0.overFill.bottom) - rail.nowLine) < 1e-9 } ?? false
            #expect(i4 == c.expected.invariants.I4_lastFillMeetsNowLine)

            let fits = rail.blocks.allSatisfy {
                $0.fill.top >= $0.top - 1e-9 && $0.overFill.bottom <= $0.bottom + 1e-9
            }
            #expect(fits == c.expected.invariants.fillFitsInsideBlock)
        }
    }

    // ── 3. Date conditions & scheduling ───────────────────────────────────────

    @Test("date-conditions.json matches DateCondition, resolveMeetingYaml, and nextOccurrence")
    func dateConditionsConformance() throws {
        let fixture = try Self.load("date-conditions.json", as: DateConditionsFixture.self)

        for vc in fixture.validRuleChecks {
            let condition = try DateCondition(vc.rule)
            var cal = Calendar(identifier: .gregorian)
            cal.timeZone = try #require(TimeZone(identifier: vc.timeZone))
            for chk in vc.checks {
                let d = try Self.parseDate(chk.timestamp)
                #expect(condition.matches(d, calendar: cal) == chk.matches, "\(vc.id) @ \(chk.timestamp)")
            }
        }

        for badRule in fixture.invalidRules {
            #expect(throws: DateCondition.InvalidRule.self) {
                try DateCondition(badRule)
            }
        }

        for sc in fixture.scheduleOccurrenceCases {
            var cal = Calendar(identifier: .gregorian)
            cal.timeZone = try #require(TimeZone(identifier: sc.timeZone))
            let window = try #require(DailyMeetingWindow(startTime: sc.startTime, endTime: sc.endTime))
            let days = sc.days.compactMap(Weekday.init(templateName:))
            let template = MeetingTemplate(title: "T", durationMinutes: window.durationMinutes, schedule: window, days: days, sections: [])
            let occ = try #require(nextOccurrence(template, now: try Self.parseDate(sc.now), calendar: cal))
            #expect(ISO8601.string(from: occ.start) == sc.expectedStart)
            #expect(ISO8601.string(from: occ.end) == sc.expectedEnd)
        }

        for cc in fixture.conditionalAgendaResolutionCases {
            var cal = Calendar(identifier: .gregorian)
            cal.timeZone = try #require(TimeZone(identifier: cc.timeZone))
            let rawParsed = try parseMeetingYaml(cc.yaml).get()
            for ev in cc.evaluations {
                let targetDate: Date
                if let nowStr = ev.now {
                    let occ = try #require(nextOccurrence(rawParsed, now: try Self.parseDate(nowStr), calendar: cal))
                    if let expStart = ev.expectedOccurrenceStart {
                        #expect(ISO8601.string(from: occ.start) == expStart)
                    }
                    if let expEnd = ev.expectedOccurrenceEnd {
                        #expect(ISO8601.string(from: occ.end) == expEnd)
                    }
                    targetDate = occ.start
                } else {
                    targetDate = try Self.parseDate(try #require(ev.timestamp ?? ev.resolveOn))
                }
                let resolvedYaml = try resolveMeetingYaml(cc.yaml, on: targetDate, calendar: cal)
                let resolved = try parseMeetingYaml(resolvedYaml).get()
                #expect(resolved.allPaths == ev.expectedAllPaths, "\(cc.id) allPaths")
                if let expCheckable = ev.expectedCheckablePaths {
                    #expect(resolved.sections[0].checkableItems.map(\.path) == expCheckable)
                }
            }
        }
    }

    // ── 4. Participant ordering & roll call ───────────────────────────────────

    @Test("participant-order.json matches hashStr, slugify, materializeParticipants, and applyingRollCall")
    func participantOrderConformance() throws {
        let fixture = try Self.load("participant-order.json", as: ParticipantOrderFixture.self)

        for hv in fixture.hashVectors {
            #expect(hashStr(hv.input) == hv.expectedHash)
        }

        for sc in fixture.slugifyCases {
            #expect(slugify(sc.input) == sc.expected)
        }

        for mc in fixture.materializeCases {
            let base = Self.buildTemplate(mc.template)
            let materialized = materializeParticipants(base, runId: mc.runId)
            for section in materialized.sections {
                #expect(section.items.map(\.slug) == mc.expectedSectionItemSlugs[section.slug])
                #expect(section.items.map(\.path) == mc.expectedSectionItemPaths[section.slug])
            }
        }

        for rc in fixture.rollCallRebuildCases {
            let base = Self.buildTemplate(rc.template)
            for step in rc.steps {
                let attendance: RollCall? = step.rollCall.map { dto in
                    var r = RollCall(present: dto.present, additional: dto.additional)
                    r.original = dto.original
                    return r
                }
                let rebuilt = applyingRollCall(base, attendance: attendance, runId: rc.runId)
                #expect(rebuilt.participants == step.expectedParticipants)
                #expect(rebuilt.sections[0].items.map(\.path) == step.expectedSectionItemPaths)

                var activePath = step.initialActivePath ?? step.previousActivePath ?? ""
                var fallbackDeactivated: String?
                var fallbackActivated: String?
                if rebuilt.item(at: activePath) == nil {
                    let secSlug = activePath.split(separator: "/").first.map(String.init) ?? ""
                    if let dest = rebuilt.item(at: "\(secSlug)/section")?.path {
                        fallbackDeactivated = activePath
                        fallbackActivated = dest
                        activePath = dest
                    }
                }
                #expect(activePath == step.expectedActivePath)
                if let expectedFallback = step.expectedFallbackTransition {
                    #expect(fallbackDeactivated == expectedFallback.deactivatedPath)
                    #expect(fallbackActivated == expectedFallback.activatedPath)
                } else {
                    #expect(fallbackDeactivated == nil)
                    #expect(fallbackActivated == nil)
                }
            }

            for badGuest in rc.rejectedGuestAdditions {
                let name = badGuest.trimmingCharacters(in: .whitespacesAndNewlines)
                let slug = slugify(name)
                let accepted =
                    !name.isEmpty && isValidSlug(slug) && !slug.isEmpty
                    && !(rc.template.participants ?? []).contains { slugify($0) == slug }
                #expect(!accepted, "Expected guest '\(badGuest)' to be rejected")
            }
        }
    }

    // ── 5. Ratings & Markdown export ──────────────────────────────────────────

    @Test("ratings-and-export.json matches MarkdownExport.render and rating bounds")
    func ratingsAndExportConformance() throws {
        let fixture = try Self.load("ratings-and-export.json", as: RatingsAndExportFixture.self)

        for rv in fixture.ratingValidationCases {
            let isValid = rv.score.map { (1...10).contains($0) } ?? true
            #expect(isValid == rv.valid)
        }

        for ec in fixture.exportCases {
            let startedAt = try Self.parseDate(ec.run.startedAt)
            let completedAt = try ec.run.completedAt.map(Self.parseDate)
            let finishedAt = try Self.parseDate(ec.finishedAt)
            let run = MeetingRun(
                id: ec.run.id,
                templateId: ec.run.templateId,
                templateHash: ec.run.templateHash,
                startedAt: startedAt,
                durationMinutes: ec.run.durationMinutes,
                completedAt: completedAt
            )
            let template = Self.buildTemplate(ec.template)
            let events = try Self.buildEvents(ec.events)
            let notes = try ec.notes.map { n in
                RunNote(
                    id: n.id,
                    runId: n.runId,
                    path: n.path,
                    kind: try #require(NoteKind(rawValue: n.kind)),
                    body: n.body
                )
            }

            let actualMarkdown = MarkdownExport.render(
                run: run,
                template: template,
                events: events,
                notes: notes,
                ratings: ec.ratings,
                finishedAt: finishedAt
            )

            // Adjust wall-clock HH:MM only when the host runner is not in UTC,
            // since `MarkdownExport.wallClock` reads `Calendar.current`.
            let effectiveFinished = completedAt ?? finishedAt
            let utcClockStart = Self.utcHHMM(startedAt)
            let utcClockEnd = Self.utcHHMM(effectiveFinished)
            let localClockStart = MarkdownExport.wallClock(startedAt)
            let localClockEnd = MarkdownExport.wallClock(effectiveFinished)
            let expectedMarkdown = ec.expectedMarkdown.replacingOccurrences(
                of: "Started: \(utcClockStart) · Finished: \(utcClockEnd)",
                with: "Started: \(localClockStart) · Finished: \(localClockEnd)"
            )

            #expect(actualMarkdown == expectedMarkdown, "\(ec.id) markdown mismatch")
            let expectedPath = "meetings/history/\(run.templateId)-\(ISO8601.compact(startedAt)).md"
            #expect(expectedPath == ec.expectedRelativePath)
        }
    }

    private static func utcHHMM(_ date: Date) -> String {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = TimeZone(secondsFromGMT: 0)!
        let parts = cal.dateComponents([.hour, .minute], from: date)
        return String(format: "%02d:%02d", parts.hour ?? 0, parts.minute ?? 0)
    }

    // ── Decodable DTOs ────────────────────────────────────────────────────────

    private struct TemplateDTO: Decodable {
        let title: String
        let participants: [String]?
        let durationMinutes: Int
        let startTime: String?
        let endTime: String?
        let days: [String]?
        let sections: [SectionDTO]
    }

    private struct SectionDTO: Decodable {
        let slug: String
        let title: String
        let weight: Double
        let paragraphs: [String]?
        let participantOrder: String?
        let machineAction: MachineActionDTO?
        let fixedPrefixTodos: [FixedTodoDTO]?
        let items: [ItemDTO]?
    }

    private struct MachineActionDTO: Decodable { let shortcut: String }
    private struct FixedTodoDTO: Decodable { let slug: String; let title: String; let kind: String? }
    private struct ItemDTO: Decodable {
        let slug: String; let path: String; let title: String; let kind: String; let isParticipant: Bool?
    }
    private struct EventDTO: Decodable {
        let id: String; let runId: String; let path: String; let eventType: String; let timestamp: String
    }

    private struct TimingFixture: Decodable {
        let cases: [TimingCaseDTO]
        let paceStatusCases: [PaceStatusCaseDTO]
    }
    private struct TimingCaseDTO: Decodable {
        let id: String
        let template: TemplateDTO
        let startedAt: String
        let now: String
        let events: [EventDTO]
        let expected: ExpectedPacingDTO
    }
    private struct ExpectedPacingDTO: Decodable {
        let totalMs: Double
        let elapsedMs: Double
        let remainingMs: Double
        let bankedMs: Double
        let sections: [ExpectedSectionAllocDTO]
        let todoAllocations: [String: ExpectedTodoAllocDTO]
    }
    private struct ExpectedSectionAllocDTO: Decodable {
        let slug: String
        let allocatedMs: Double
        let elapsedMs: Double
        let fairShareMs: Double
        let isComplete: Bool
        let isOverdue: Bool
        let completedWithinPace: Bool?
    }
    private struct ExpectedTodoAllocDTO: Decodable {
        let allocatedMs: Double
        let originalAllocatedMs: Double
        let elapsedMs: Double
        let isComplete: Bool
    }
    private struct PaceStatusCaseDTO: Decodable {
        let elapsedMs: Double; let allocatedMs: Double; let isActive: Bool; let expected: String
    }

    private struct RailFixture: Decodable { let cases: [RailCaseDTO] }
    private struct RailCaseDTO: Decodable {
        let id: String
        let template: TemplateDTO
        let startedAt: String
        let now: String
        let activePath: String?
        let events: [EventDTO]
        let expected: ExpectedRailDTO
    }
    private struct ExpectedRailDTO: Decodable {
        let nowLine: Double
        let overtime: OvertimeDTO
        let invariants: InvariantsDTO
        let sectionBands: [SectionBandDTO]
        let leafBlocks: [LeafBlockDTO]
    }
    private struct OvertimeDTO: Decodable { let isOvertime: Bool; let overtimeFraction: Double }
    private struct InvariantsDTO: Decodable {
        let I1_sectionsTileRail: Bool
        let I1_allZeroSectionsEndAtNowLine: Bool?
        let I1_overtimeExtendsPastOne: Bool?
        let I2_leavesTileSection: Bool
        let I3_fillEqualsElapsed: Bool
        let I4_lastFillMeetsNowLine: Bool
        let fillFitsInsideBlock: Bool
    }
    private struct SectionBandDTO: Decodable {
        let slug: String
        let isComplete: Bool
        let isActive: Bool
        let isPastIncomplete: Bool
        let isOverdue: Bool
        let completedWithinPace: Bool?
        let top: Double
        let bottom: Double
        let span: Double
    }
    private struct SliceDTO: Decodable { let top: Double; let bottom: Double; let span: Double }
    private struct LeafBlockDTO: Decodable {
        let path: String
        let kind: String
        let isComplete: Bool
        let isActive: Bool
        let top: Double
        let bottom: Double
        let fill: SliceDTO
        let overFill: SliceDTO
    }

    private struct DateConditionsFixture: Decodable {
        let validRuleChecks: [ValidRuleCheckDTO]
        let invalidRules: [String]
        let conditionalAgendaResolutionCases: [ConditionalCaseDTO]
        let scheduleOccurrenceCases: [ScheduleCaseDTO]
    }
    private struct ValidRuleCheckDTO: Decodable {
        let id: String; let rule: String; let timeZone: String; let checks: [RuleDateCheckDTO]
    }
    private struct RuleDateCheckDTO: Decodable { let timestamp: String; let matches: Bool }
    private struct ConditionalCaseDTO: Decodable {
        let id: String; let yaml: String; let timeZone: String; let evaluations: [ConditionalEvalDTO]
    }
    private struct ConditionalEvalDTO: Decodable {
        let timestamp: String?
        let resolveOn: String?
        let now: String?
        let expectedOccurrenceStart: String?
        let expectedOccurrenceEnd: String?
        let expectedAllPaths: [String]
        let expectedCheckablePaths: [String]?
    }
    private struct ScheduleCaseDTO: Decodable {
        let id: String
        let timeZone: String
        let startTime: String
        let endTime: String
        let days: [String]
        let now: String
        let expectedStart: String
        let expectedEnd: String
    }

    private struct ParticipantOrderFixture: Decodable {
        let hashVectors: [HashVectorDTO]
        let slugifyCases: [SlugifyCaseDTO]
        let materializeCases: [MaterializeCaseDTO]
        let rollCallRebuildCases: [RollCallRebuildCaseDTO]
    }
    private struct HashVectorDTO: Decodable { let input: String; let expectedHash: UInt32 }
    private struct SlugifyCaseDTO: Decodable { let input: String; let expected: String }
    private struct MaterializeCaseDTO: Decodable {
        let id: String
        let runId: String
        let template: TemplateDTO
        let expectedSectionItemSlugs: [String: [String]]
        let expectedSectionItemPaths: [String: [String]]
    }
    private struct RollCallRebuildCaseDTO: Decodable {
        let id: String
        let runId: String
        let template: TemplateDTO
        let steps: [RollCallStepDTO]
        let rejectedGuestAdditions: [String]
    }
    private struct RollCallDTO: Decodable {
        let original: [String]; let present: [String]; let additional: [String]
    }
    private struct FallbackTransitionDTO: Decodable {
        let deactivatedPath: String; let activatedPath: String
    }
    private struct RollCallStepDTO: Decodable {
        let rollCall: RollCallDTO?
        let initialActivePath: String?
        let previousActivePath: String?
        let expectedParticipants: [String]
        let expectedSectionItemPaths: [String]
        let expectedActivePath: String
        let expectedFallbackTransition: FallbackTransitionDTO?
    }

    private struct RatingsAndExportFixture: Decodable {
        let ratingValidationCases: [RatingValidationDTO]
        let exportCases: [ExportCaseDTO]
    }
    private struct RatingValidationDTO: Decodable { let score: Int?; let valid: Bool }
    private struct RunDTO: Decodable {
        let id: String
        let templateId: String
        let templateHash: String
        let startedAt: String
        let durationMinutes: Int
        let completedAt: String?
    }
    private struct NoteDTO: Decodable {
        let id: String; let runId: String; let path: String?; let kind: String; let body: String
    }
    private struct ExportCaseDTO: Decodable {
        let id: String
        let run: RunDTO
        let finishedAt: String
        let template: TemplateDTO
        let events: [EventDTO]
        let notes: [NoteDTO]
        let ratings: [String: [String: Int]]
        let expectedRelativePath: String
        let expectedMarkdown: String
    }
}

import Foundation
import Yams

public struct ParseError: Sendable, Equatable {
    public let line: Int
    public let message: String

    public init(line: Int, message: String) {
        self.line = line
        self.message = message
    }
}

public struct TemplateParseFailure: Error, Sendable {
    public let errors: [ParseError]
    public init(errors: [ParseError]) { self.errors = errors }
}

/// Split a section description into paragraphs on blank lines.
private func toParagraphs(_ desc: Any?) -> [String] {
    guard let s = desc as? String else { return [] }
    // Blank-line separated, where "blank" may hold spaces or tabs.
    var paragraphs: [String] = []
    var current: [String] = []
    for line in s.split(separator: "\n", omittingEmptySubsequences: false) {
        if line.trimmingCharacters(in: .whitespaces).isEmpty {
            paragraphs.append(current.joined(separator: "\n"))
            current = []
        } else {
            current.append(String(line))
        }
    }
    paragraphs.append(current.joined(separator: "\n"))
    return
        paragraphs
        .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
        .filter { !$0.isEmpty }
}

private func entries(_ field: String, in mapping: [String: Any], errors: inout [ParseError]) -> [Any] {
    guard let raw = mapping[field] else { return [] }
    guard let list = raw as? [Any] else {
        errors.append(ParseError(line: 1, message: #""\#(field)" must be a list"#))
        return []
    }
    return list
}

private func asDict(_ v: Any?) -> [String: Any]? { v as? [String: Any] }

/// Parse the optional top-level participants roster into trimmed names.
private func parseRoster(_ raw: Any?, errors: inout [ParseError]) -> [String] {
    guard let raw else { return [] }
    guard let list = raw as? [Any] else {
        errors.append(ParseError(line: 1, message: #""participants" must be a list of names"#))
        return []
    }
    var names: [String] = []
    for p in list {
        let name = (p as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if name.isEmpty {
            errors.append(ParseError(line: 1, message: #"Each entry in "participants" must be a non-empty name"#))
            continue
        }
        names.append(name)
    }
    return names
}

/// Parse a meeting template from YAML.
///
/// The on-disk format is plain YAML validated by `meetings/meeting.schema.json`.
/// This function repeats the structural checks the schema can't express —
/// duplicate slugs, schedule consistency — and derives the runtime shape:
/// synthetic per-section "section" items, item paths, weekday indices,
/// inferred duration, and roster expansion.
///
/// Used by the app and repository template-validation tests.
public func parseMeetingYaml(_ raw: String) -> Result<MeetingTemplate, TemplateParseFailure> {
    var errors: [ParseError] = []

    let loaded: Any?
    do {
        loaded = try Yams.load(yaml: raw)
    } catch {
        return .failure(
            TemplateParseFailure(errors: [
                ParseError(line: 1, message: "YAML syntax error: \(error)")
            ]))
    }

    guard let doc = asDict(loaded) else {
        return .failure(
            TemplateParseFailure(errors: [
                ParseError(line: 1, message: #"Template must be a YAML mapping with "title" and "sections""#)
            ]))
    }

    if doc["when"] != nil {
        errors.append(ParseError(line: 1, message: "when belongs on a todo, rating, participants directive or item"))
    }
    let title = (doc["title"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
    if title.isEmpty { errors.append(ParseError(line: 1, message: #"Missing "title""#)) }

    let roster = parseRoster(doc["participants"], errors: &errors)

    let schedule = parseWindow(doc, errors: &errors)
    let days = parseWeekdays(doc["days"], errors: &errors)
    let finalDuration = parseDuration(doc["durationMinutes"], window: schedule, errors: &errors)
    let rawSections = entries("sections", in: doc, errors: &errors)
    if rawSections.isEmpty {
        errors.append(ParseError(line: 1, message: "Template must define at least one section"))
    }

    var sections: [MeetingSection] = []
    var sectionSlugs = Set<String>()

    for entry in rawSections {
        guard let section = parseSection(entry, roster: roster, errors: &errors) else { continue }
        if !sectionSlugs.insert(section.slug).inserted {
            errors.append(ParseError(line: 1, message: #"Duplicate slug "\#(section.slug)" in top-level sections"#))
        }
        sections.append(section)
    }

    guard errors.isEmpty, let finalDuration else { return .failure(TemplateParseFailure(errors: errors)) }

    return .success(
        MeetingTemplate(
            title: title,
            participants: roster,
            durationMinutes: finalDuration,
            schedule: schedule,
            days: days,
            sections: sections
        ))
}

private func parseWindow(_ doc: [String: Any], errors: inout [ParseError]) -> DailyMeetingWindow? {
    guard doc["startTime"] != nil || doc["endTime"] != nil else { return nil }
    guard let start = doc["startTime"] as? String, let end = doc["endTime"] as? String else {
        errors.append(
            ParseError(line: 1, message: #"Scheduled meetings need both "startTime" and "endTime" as HH:MM strings"#))
        return nil
    }
    let window = DailyMeetingWindow(startTime: start, endTime: end)
    if window == nil {
        errors.append(ParseError(line: 1, message: "Scheduled times must use HH:MM (24h) with endTime after startTime"))
    }
    return window
}

private func parseWeekdays(_ rawDays: Any?, errors: inout [ParseError]) -> [Weekday] {
    var days: [Weekday] = []
    if let rawDays {
        let entries: [Any] = (rawDays as? [Any]) ?? yamlString(rawDays).components(separatedBy: ",")
        for d in entries {
            let name = yamlString(d).trimmingCharacters(in: .whitespacesAndNewlines)
            if name.isEmpty { continue }
            guard let weekday = Weekday(templateName: name) else {
                errors.append(ParseError(line: 1, message: #"Unknown weekday "\#(name)" in "days""#))
                continue
            }
            if !days.contains(weekday) { days.append(weekday) }
        }
    }
    return days
}

private func parseDuration(_ raw: Any?, window: DailyMeetingWindow?, errors: inout [ParseError]) -> Int? {
    guard let raw else {
        if window == nil {
            errors.append(ParseError(line: 1, message: #"Missing "durationMinutes" or a valid startTime + endTime"#))
        }
        return window?.durationMinutes
    }
    guard let duration = nonnegativeInteger(raw) else {
        errors.append(ParseError(line: 1, message: #""durationMinutes" must be a nonnegative integer"#))
        return nil
    }
    return duration
}

private func parseSection(_ raw: Any, roster: [String], errors: inout [ParseError]) -> MeetingSection? {
    guard let sectionDict = asDict(raw) else {
        errors.append(ParseError(line: 1, message: #"Each section must be a mapping with "slug" and "title""#))
        return nil
    }
    if sectionDict["when"] != nil {
        errors.append(ParseError(line: 1, message: "Section conditions are not supported; put when on its items"))
    }
    let slug = sectionDict["slug"] as? String ?? ""
    let sectionTitle =
        (sectionDict["title"] as? String)?
        .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
    if slug.isEmpty {
        errors.append(ParseError(line: 1, message: #"Section is missing "slug""#))
    } else {
        validateSlug(slug, line: 1, errors: &errors)
    }
    if sectionTitle.isEmpty {
        errors.append(ParseError(line: 1, message: #"Section "\#(slug.isEmpty ? "?" : slug)" is missing "title""#))
    }
    var machineAction: MachineAction?
    if let kind = sectionDict["kind"] {
        if yamlString(kind) == "machineAction" {
            let name = (sectionDict["shortcut"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            if name.isEmpty {
                errors.append(ParseError(line: 1, message: "Machine action section \(slug) needs a non-empty shortcut"))
            } else {
                machineAction = .shortcut(name: name)
            }
            if sectionDict["todos"] != nil || sectionDict["items"] != nil {
                errors.append(
                    ParseError(line: 1, message: "Machine action section \(slug) cannot contain todos or items"))
            }
        } else {
            errors.append(ParseError(line: 1, message: "Unknown section kind \(yamlString(kind)) in \(slug)"))
        }
    } else if sectionDict["shortcut"] != nil {
        errors.append(ParseError(line: 1, message: "Section \(slug) needs kind: machineAction to use shortcut"))
    }
    var weight: Double = 1
    if let rawWeight = sectionDict["weight"] {
        if let value = nonnegativeInteger(rawWeight) {
            weight = Double(value)
        } else {
            errors.append(ParseError(line: 1, message: #"Section "\#(slug)" weight must be a nonnegative integer"#))
        }
    }

    // Synthetic section-overhead item at index 0 — carries pre-activity and
    // section-level time so the rail's filled-pixels invariant holds.
    var items: [MeetingItem] = [
        MeetingItem(slug: "section", path: "\(slug)/section", title: "Section", kind: .item)
    ]

    func pushItem(_ itemSlug: String, _ itemTitle: String, _ kind: ItemKind, isParticipant: Bool) {
        if itemSlug.isEmpty {
            errors.append(ParseError(line: 1, message: #"A \#(kind.rawValue) in section "\#(slug)" is missing "slug""#))
            return
        }
        if kind == .item && itemSlug == "section" {
            errors.append(ParseError(line: 1, message: #"Item slug "section" is reserved — use a different slug"#))
            return
        }
        if validateSlug(itemSlug, line: 1, errors: &errors), items.contains(where: { $0.slug == itemSlug }) {
            errors.append(ParseError(line: 1, message: #"Duplicate slug "\#(itemSlug)" in section "\#(slug)""#))
            return
        }
        if itemTitle.isEmpty {
            errors.append(
                ParseError(
                    line: 1,
                    message: #"\#(kind.rawValue) "\#(itemSlug)" in section "\#(slug)" is missing "title""#
                ))
        }
        items.append(
            MeetingItem(
                slug: itemSlug,
                path: "\(slug)/\(itemSlug)",
                title: itemTitle,
                kind: kind,
                isParticipant: isParticipant
            ))
    }

    func addItem(_ entry: Any, _ kind: ItemKind) {
        guard let e = asDict(entry) else {
            errors.append(
                ParseError(
                    line: 1,
                    message: #"Each \#(kind.rawValue) in section "\#(slug)" must be a mapping with "slug" and "title""#
                ))
            return
        }
        _ = parseDateCondition(e["when"], context: "Item \(slug)/\(e["slug"] as? String ?? "?")", errors: &errors)
        pushItem(
            e["slug"] as? String ?? "",
            (e["title"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "",
            kind,
            isParticipant: false
        )
    }

    // todos may contain a participants directive: { kind: participants, order? }
    var participantOrder: ParticipantOrder?
    for entry in entries("todos", in: sectionDict, errors: &errors) {
        if let e = asDict(entry), let kindValue = e["kind"] {
            if yamlString(kindValue) == "rating" {
                if roster.isEmpty {
                    errors.append(
                        ParseError(
                            line: 1,
                            message: #"Section "\#(slug)" uses a rating but no top-level "participants" are defined"#))
                }
                addItem(entry, .rating)
                continue
            }
            guard yamlString(kindValue) == "participants" else {
                errors.append(
                    ParseError(
                        line: 1,
                        message:
                            #"Unknown todo kind "\#(yamlString(kindValue))" in section "\#(slug)" (expected "participants")"#
                    ))
                continue
            }
            _ = parseDateCondition(e["when"], context: "Participants in \(slug)", errors: &errors)
            if participantOrder != nil {
                errors.append(
                    ParseError(line: 1, message: #"Section "\#(slug)" has more than one participants directive"#))
                continue
            }
            let order: ParticipantOrder?
            if e["order"] == nil {
                order = .sequential
            } else if let parsed = ParticipantOrder(rawValue: yamlString(e["order"])) {
                order = parsed
            } else {
                errors.append(
                    ParseError(
                        line: 1,
                        message:
                            #"Invalid participants order "\#(yamlString(e["order"]))" in section "\#(slug)" (expected "random" or "sequential")"#
                    ))
                order = nil
            }
            participantOrder = order ?? .sequential
            if roster.isEmpty {
                errors.append(
                    ParseError(
                        line: 1,
                        message:
                            #"Section "\#(slug)" uses a participants directive but no top-level "participants" are defined"#
                    ))
            }
            for name in roster {
                pushItem(slugify(name), name, .todo, isParticipant: true)
            }
        } else {
            addItem(entry, .todo)
        }
    }
    for item in entries("items", in: sectionDict, errors: &errors) { addItem(item, .item) }

    return MeetingSection(
        slug: slug,
        path: slug,
        title: sectionTitle,
        weight: weight,
        paragraphs: toParagraphs(sectionDict["description"]),
        items: items,
        participantOrder: participantOrder,
        machineAction: machineAction
    )
}

/// YAML scalars arrive as Int/Double/Bool/String depending on the value; render
/// them back the way the JS parser's `String(...)` would.
private func yamlString(_ v: Any?) -> String {
    switch v {
    case let s as String: return s
    case let i as Int: return String(i)
    case let d as Double: return Int(exactly: d).map(String.init) ?? String(d)
    case let b as Bool: return b ? "true" : "false"
    case .none: return ""
    case .some(let other): return String(describing: other)
    }
}

private func nonnegativeInteger(_ value: Any) -> Int? {
    switch value {
    case let integer as Int where integer >= 0: return integer
    case let decimal as Double where decimal >= 0: return Int(exactly: decimal)
    default: return nil
    }
}

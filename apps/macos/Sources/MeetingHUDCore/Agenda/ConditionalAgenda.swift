import Foundation
import Yams

/// Validate even entries that will be excluded. Invalid conditions must never
/// silently hide an agenda item.
func parseDateCondition(_ raw: Any?, context: String, errors: inout [ParseError]) -> DateCondition? {
    guard let raw else { return nil }
    guard let rule = raw as? String else {
        errors.append(ParseError(line: 1, message: "\(context) when must be an RRULE string"))
        return nil
    }
    do {
        return try DateCondition(rule)
    } catch {
        errors.append(ParseError(line: 1, message: "\(context) when: \(error)"))
        return nil
    }
}

/// Freeze conditional entries into a plain YAML snapshot. All downstream
/// consumers (attendance, pacing, navigation, exports and restore) use that same
/// agenda, independent of future clock, time zone or start-time edits.
func resolveMeetingYaml(_ raw: String, on date: Date, calendar: Calendar = .current) throws -> String {
    _ = try parseMeetingYaml(raw).get()
    guard var document = try Yams.load(yaml: raw) as? [String: Any],
        var sections = document["sections"] as? [[String: Any]]
    else { return raw }
    var changed = false
    for index in sections.indices {
        for field in ["todos", "items"] {
            guard let entries = sections[index][field] as? [[String: Any]] else { continue }
            sections[index][field] = try entries.compactMap { entry -> [String: Any]? in
                guard let rule = entry["when"] as? String else { return entry }
                changed = true
                guard try DateCondition(rule).matches(date, calendar: calendar) else { return nil }
                var resolved = entry
                resolved.removeValue(forKey: "when")
                return resolved
            }
        }
    }
    guard changed else { return raw }
    document["sections"] = sections
    return try Yams.dump(object: document, sortKeys: true)
}

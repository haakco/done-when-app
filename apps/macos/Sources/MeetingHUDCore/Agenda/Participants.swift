import Foundation

/// Roster name → stable item slug (lowercase, hyphen-separated alphanumerics).
public func slugify(_ name: String) -> String {
    var out = ""
    var pendingHyphen = false
    for ch in name.lowercased().trimmingCharacters(in: .whitespacesAndNewlines) {
        if ch.isASCII && (ch.isLetter || ch.isNumber) {
            if pendingHyphen && !out.isEmpty { out.append("-") }
            pendingHyphen = false
            out.append(ch)
        } else {
            pendingHyphen = true
        }
    }
    return out
}

/// FNV-1a 32-bit over UTF-16 code units. Preserve this encoding and algorithm
/// so saved runs retain their original participant order.
public func hashStr(_ s: String) -> UInt32 {
    var h: UInt32 = 0x811c_9dc5
    for unit in s.utf16 {
        h ^= UInt32(unit)
        h = h &* 0x0100_0193
    }
    return h
}

/// Sort key for one participant within a given run and section. Hashing
/// (runId, sectionSlug, slug) gives a per-run shuffle that is stable across
/// reloads, yet independent for each go-around section within the meeting.
public func participantSortKey(runId: String, sectionSlug: String, slug: String) -> UInt32 {
    hashStr(runId + " " + sectionSlug + " " + slug)
}

/// Resolve the per-run order of participant items. Sections marked
/// `participantOrder: .random` have their roster-derived items reordered by a
/// per-run, per-section seeded shuffle; `.sequential` keeps roster order.
///
/// Pure and idempotent: the result depends only on (participant set, runId,
/// sectionSlug), not on the items' current order.
public func materializeParticipants(_ template: MeetingTemplate, runId: String) -> MeetingTemplate {
    guard template.sections.contains(where: { $0.participantOrder == .random }) else { return template }
    var result = template
    result.sections = template.sections.map { section in
        guard section.participantOrder == .random else { return section }
        var items = section.items
        var indices: [Int] = []
        var block: [MeetingItem] = []
        for (i, item) in items.enumerated() where item.isParticipant {
            indices.append(i)
            block.append(item)
        }
        guard block.count > 1 else { return section }
        let ordered = block.sorted { a, b in
            let ka = participantSortKey(runId: runId, sectionSlug: section.slug, slug: a.slug)
            let kb = participantSortKey(runId: runId, sectionSlug: section.slug, slug: b.slug)
            if ka != kb { return ka < kb }
            return a.slug < b.slug
        }
        for (k, idx) in indices.enumerated() { items[idx] = ordered[k] }
        var updated = section
        updated.items = items
        return updated
    }
    return result
}

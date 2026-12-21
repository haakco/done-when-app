import Foundation

/// Pacing uses milliseconds as Double. Timeline replay clips to run bounds
/// and attributes each instant to one owner.
public typealias Millis = Double

public struct SectionAllocation: Sendable, Equatable, Identifiable {
    public let slug: String
    public let path: String
    public let title: String
    public let weight: Double
    /// Section's claim on the timeline: elapsed for complete sections, elapsed +
    /// future share for incomplete. Sums to totalMs in non-overtime when an
    /// incomplete positive-weight section remains.
    public let allocatedMs: Millis
    public let elapsedMs: Millis
    /// Weight-share of totalMs the section would have received under perfect
    /// pacing. Drives pace status colours independently of the current claim.
    public let fairShareMs: Millis
    public let isComplete: Bool
    public let isOverdue: Bool
    public let completedWithinPace: Bool?

    public var id: String { slug }
}

public struct TodoAllocation: Sendable, Equatable {
    public let path: String
    /// Current dynamic allocation (the leaf's claim on the timeline):
    /// max(elapsed, waterline) for incomplete todos, elapsed for completed.
    /// Holds steady while a todo consumes its share; grows only on overrun.
    public let allocatedMs: Millis
    /// Stable ideal allocation, independent of pacing. Items: 0. Todos: an
    /// equal slice of the section's fairShare. The yardstick for "did this run
    /// over its original budget?".
    public let originalAllocatedMs: Millis
    public let elapsedMs: Millis
    public let isComplete: Bool
}

public struct PacingState: Sendable, Equatable {
    public let totalMs: Millis
    public let elapsedMs: Millis
    public let remainingMs: Millis
    public let sections: [SectionAllocation]
    public let todoAllocations: [String: TodoAllocation]
    /// Net time banked against the original plan, across the whole meeting.
    /// Completed todos deposit (originalAllocatedMs − elapsedMs) — negative if
    /// they ran over. Incomplete todos withdraw any elapsed beyond their
    /// original, so an over-running active todo drains the bank live, 1:1 with
    /// the clock. Items don't participate.
    public let bankedMs: Millis
}

public enum PaceStatus: Sendable {
    case normal, amber, danger, pulse
}

public func getPaceStatus(elapsedMs: Millis, allocatedMs: Millis, isActive: Bool) -> PaceStatus {
    if allocatedMs == 0 { return .normal }
    let ratio = elapsedMs / allocatedMs
    if ratio <= 1.0 { return .normal }
    if ratio <= 1.25 { return .amber }
    if !isActive { return .danger }
    return .pulse
}

/// Scale before summing so even very large finite YAML weights keep their proportions.
private struct SectionWeights {
    let scale: Double
    let total: Double

    init(_ sections: [MeetingSection]) {
        let largest = sections.map(\.weight).max() ?? 0
        let divisor = largest > 0 ? largest : 1
        scale = divisor
        total = sections.reduce(0) { $0 + $1.weight / divisor }
    }

    func share(of section: MeetingSection) -> Double {
        total > 0 ? (section.weight / scale) / total : 0
    }
}

public func computePacing(
    template: MeetingTemplate,
    events: [TimingEvent],
    completedPaths: Set<String>,
    now: Date,
    startedAt: Date
) -> PacingState {
    let totalMs = Double(template.durationMinutes) * 60_000
    let elapsedMs = max(0, now.millis - startedAt.millis)
    let remainingMs = max(0, totalMs - elapsedMs)

    // One pass over the event log for every leaf, instead of re-filtering it
    // per path: the log grows through the meeting and this runs every tick.
    let leafElapsed = computeMeetingElapsedTimes(template: template, events: events, startedAt: startedAt, now: now)
    func elapsed(_ path: String) -> Millis { leafElapsed[path] ?? 0 }

    var completedSections = Set<String>()
    for section in template.sections {
        let checkable = section.checkableItems
        let allTodosComplete = !checkable.isEmpty && checkable.allSatisfy { completedPaths.contains($0.path) }
        if allTodosComplete { completedSections.insert(section.slug) }
    }

    let incompleteSections = template.sections.filter { !completedSections.contains($0.slug) }
    let remainingWeights = SectionWeights(incompleteSections)
    let originalWeights = SectionWeights(template.sections)

    // Use the actual remaining clock so incomplete-section allocations shrink
    // as time passes, not just when sections are explicitly marked complete.
    let timeForIncomplete = remainingMs

    var futureShareBySection: [String: Millis] = [:]

    let sections: [SectionAllocation] = template.sections.map { section in
        let isComplete = completedSections.contains(section.slug)
        let sectionElapsed = section.items.reduce(0.0) { $0 + elapsed($1.path) }
        let futureShareMs: Millis = isComplete ? 0 : remainingWeights.share(of: section) * timeForIncomplete
        futureShareBySection[section.slug] = futureShareMs

        // CLAIM semantics: total time this section occupies on the timeline.
        // - complete sections: just elapsed (locked)
        // - incomplete sections: elapsed + their share of the remaining clock
        let allocatedMs = isComplete ? sectionElapsed : sectionElapsed + futureShareMs

        // Fair share of the total meeting time, based on weight. Shared
        // yardstick for isOverdue (early warning) and completedWithinPace
        // (final verdict).
        let fairShare = originalWeights.share(of: section) * totalMs
        let isOverdue = !isComplete && fairShare > 0 && sectionElapsed > fairShare
        let completedWithinPace: Bool? =
            isComplete
            ? (fairShare == 0 || sectionElapsed <= fairShare)
            : nil

        return SectionAllocation(
            slug: section.slug,
            path: section.path,
            title: section.title,
            weight: section.weight,
            allocatedMs: allocatedMs,
            elapsedMs: sectionElapsed,
            fairShareMs: fairShare,
            isComplete: isComplete,
            isOverdue: isOverdue,
            completedWithinPace: completedWithinPace
        )
    }

    // ── Todo allocations: remaining-budget model ──────────────────────────────
    var todoAllocations: [String: TodoAllocation] = [:]
    var bankedMs: Millis = 0

    for (index, section) in template.sections.enumerated() {
        let sectionAlloc = sections[index]
        // Todo allocation operates on the future share (not the claim) so the
        // section's already-elapsed time is not double-counted in the pool.
        let futureShareMs = futureShareBySection[section.slug] ?? 0

        let todoItems = section.checkableItems
        let kindItems = section.items.filter { item in !todoItems.contains { $0.path == item.path } }

        // Stable per-todo original allocation: the section's fairShare split
        // equally across its todos. Items get no share.
        let todoOriginalShare: Millis =
            todoItems.isEmpty
            ? 0
            : sectionAlloc.fairShareMs / Double(todoItems.count)

        for item in kindItems {
            todoAllocations[item.path] = TodoAllocation(
                path: item.path,
                allocatedMs: elapsed(item.path),
                originalAllocatedMs: 0,
                elapsedMs: elapsed(item.path),
                isComplete: false
            )
        }

        if todoItems.isEmpty { continue }

        // Incomplete todos share a pool: the section's future share plus the
        // time already spent inside incomplete todos. Completed todos' and
        // items' elapsed time is already counted in the section claim, so leaf
        // claims tile the section claim by construction.
        //
        // The pool is distributed by water-filling: every incomplete todo claims
        // max(elapsedMs, λ), with λ chosen so the claims sum to the pool. While
        // a todo is under λ its block holds steady as the fill rises through it.
        // Once it overruns λ, its claim is its elapsed and the remaining todos
        // compress — the cost of the overrun stays visible.
        let incompleteElapsed =
            todoItems
            .filter { !completedPaths.contains($0.path) }
            .map { elapsed($0.path) }
        let pool = futureShareMs + incompleteElapsed.reduce(0, +)
        let waterline = waterFillLevel(incompleteElapsed, pool: pool)

        for todo in todoItems {
            let isComplete = completedPaths.contains(todo.path)
            let todoElapsed = elapsed(todo.path)

            // Completed: locked at the time it actually took.
            // Incomplete: its slice of the pool, never less than its own elapsed.
            let todoAllocated = isComplete ? todoElapsed : max(todoElapsed, waterline)

            bankedMs +=
                isComplete
                ? todoOriginalShare - todoElapsed
                : -max(0, todoElapsed - todoOriginalShare)

            todoAllocations[todo.path] = TodoAllocation(
                path: todo.path,
                allocatedMs: todoAllocated,
                originalAllocatedMs: todoOriginalShare,
                elapsedMs: todoElapsed,
                isComplete: isComplete
            )
        }
    }

    return PacingState(
        totalMs: totalMs,
        elapsedMs: elapsedMs,
        remainingMs: remainingMs,
        sections: sections,
        todoAllocations: todoAllocations,
        bankedMs: bankedMs
    )
}

/// Water-fill level λ such that Σ max(elapsedᵢ, λ) = pool. Assumes
/// pool ≥ Σ elapsedᵢ (future shares are non-negative); when the pool is exactly
/// exhausted (overtime), λ = 0 and every claim collapses to its elapsed time.
func waterFillLevel(_ elapsed: [Millis], pool: Millis) -> Millis {
    let desc = elapsed.sorted(by: >)
    var lockedMs: Millis = 0
    for m in desc.indices {
        let level = (pool - lockedMs) / Double(desc.count - m)
        if level >= desc[m] { return level }
        lockedMs += desc[m]
    }
    return 0
}

/// Replay the event log once, accumulating elapsed time per leaf path.
///
/// Spans are clamped at 0: before a scheduled meeting starts the auto-activation
/// event sits in the future, which would otherwise make the active leaf accrue
/// negative time.
public func computeLeafElapsedTimes(events: [TimingEvent], now: Date) -> [String: Millis] {
    var total: [String: Millis] = [:]
    var activatedAt: [String: Date] = [:]
    let nowMs = now.millis

    for event in events {
        switch event.eventType {
        case .activated:
            activatedAt[event.path] = event.timestamp
        case .deactivated, .completed:
            if let start = activatedAt.removeValue(forKey: event.path) {
                total[event.path, default: 0] += max(0, event.timestamp.millis - start.millis)
            }
        case .uncompleted:
            break
        }
    }

    for (path, start) in activatedAt {
        total[path, default: 0] += max(0, nowMs - start.millis)
    }
    return total
}

public func computeItemElapsedMs(events: [TimingEvent], path: String, now: Date) -> Millis {
    computeLeafElapsedTimes(events: events.filter { $0.path == path }, now: now)[path] ?? 0
}

// ── Formatting ────────────────────────────────────────────────────────────────

public func formatDuration(_ ms: Millis) -> String {
    guard let totalSec = Int(exactly: (ms / 1000).rounded(.down)) else { return formatMinutes(ms) }
    let h = totalSec / 3600
    let m = (totalSec % 3600) / 60
    let s = totalSec % 60
    if h > 0 { return "\(h)" + String(format: ":%02d:%02d", m, s) }
    return String(format: "%d:%02d", m, s)
}

public func formatMinutes(_ ms: Millis) -> String {
    let minutes = (ms / 60_000).rounded()
    return (Int(exactly: minutes).map(String.init) ?? String(minutes)) + "m"
}

extension Date {
    /// Milliseconds since the Unix epoch.
    var millis: Double { timeIntervalSince1970 * 1000 }
}

/// Replay a single-owner timeline clipped to the run's actual bounds. Completion
/// and deactivation transfer time to section discussion until the next activation.
/// Start edits change the clipping bounds, never the historical event timestamps.
public func computeMeetingElapsedTimes(
    template: MeetingTemplate, events: [TimingEvent], startedAt: Date, now: Date
) -> [String: Millis] {
    guard now > startedAt, let firstPath = template.sections.lazy.compactMap({ $0.items.first?.path }).first else {
        return [:]
    }
    var discussionByPath: [String: String] = [:]
    for section in template.sections {
        guard let discussion = section.items.first?.path else { continue }
        for item in section.items { discussionByPath[item.path] = discussion }
    }
    let firstActivation = events.firstIndex { $0.eventType == .activated }
    let earliest = events.map(\.timestamp).min() ?? startedAt
    var ordered: [(index: Int, event: TimingEvent, time: Date)] = []
    for (index, event) in events.enumerated() {
        // Legacy clients seeded the initial owner at a future scheduled start.
        let time = index == firstActivation ? min(event.timestamp, min(startedAt, earliest)) : event.timestamp
        ordered.append((index, event, time))
    }
    ordered.sort { a, b in
        if a.time == b.time { return a.index < b.index }
        return a.time < b.time
    }
    var owner = firstPath
    var cursor = startedAt
    var totals: [String: Millis] = [:]
    for (_, event, timestamp) in ordered where timestamp <= now {
        guard let discussion = discussionByPath[event.path] else { continue }
        let boundary = max(startedAt, timestamp)
        if boundary > cursor {
            totals[owner, default: 0] += boundary.timeIntervalSince(cursor) * 1000
            cursor = boundary
        }
        switch event.eventType {
        case .activated: owner = event.path
        case .deactivated, .completed:
            if owner == event.path { owner = discussion }
        case .uncompleted: break
        }
    }
    totals[owner, default: 0] += now.timeIntervalSince(cursor) * 1000
    return totals
}

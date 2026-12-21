import Foundation

/// A vertical slice on the rail in normalised coordinates. 0 is the meeting's
/// start, 1 its scheduled end; values above 1 occur in overtime.
public struct Slice: Sendable, Equatable {
    public let top: Double
    public let bottom: Double

    public init(top: Double, bottom: Double) {
        self.top = top
        self.bottom = bottom
    }

    public var span: Double { bottom - top }
}

/// A section's claim region on the rail.
public struct SectionRegion: Sendable, Equatable, Identifiable {
    public let slug: String
    public let path: String
    public let title: String
    public let isComplete: Bool
    public let isActive: Bool
    public let isPastIncomplete: Bool
    public let isOverdue: Bool
    public let completedWithinPace: Bool?
    public let top: Double
    public let bottom: Double

    public var id: String { slug }
    public var span: Double { bottom - top }
}

/// A leaf (item or todo) block within a section.
public struct LeafBlock: Sendable, Equatable, Identifiable {
    public let path: String
    public let kind: ItemKind
    public let isComplete: Bool
    public let isActive: Bool
    public let top: Double
    public let bottom: Double
    /// The filled (elapsed) sub-span within [top, bottom]. For todos that have
    /// run over their originalAllocatedMs this is clipped at the original-
    /// allocation mark and the overflow moves into `overFill`.
    public let fill: Slice
    /// Portion of fill that exceeds the leaf's stable originalAllocatedMs.
    /// Degenerate (top == bottom) unless this todo has run over budget.
    public let overFill: Slice

    public var id: String { path }
    public var span: Double { bottom - top }
}

public struct RailLayout: Sendable, Equatable {
    /// One per section in template order.
    public let sections: [SectionRegion]
    /// One per leaf in template order (across all sections).
    public let blocks: [LeafBlock]
    /// Position of the now-line as a fraction; clamped externally for display.
    public let nowLine: Double
}

/// Pure projection from (template, pacing, activePath) to rail coordinates.
/// The result is invariant under window size — the renderer multiplies by the
/// rail's current pixel height.
public func computeRailLayout(
    template: MeetingTemplate,
    pacing: PacingState,
    activePath: String?
) -> RailLayout {
    let norm = pacing.totalMs > 0 ? pacing.totalMs : 1
    var sections: [SectionRegion] = []
    var blocks: [LeafBlock] = []
    var cursorMs: Millis = 0

    for sectionAlloc in pacing.sections {
        guard let tpl = template.sections.first(where: { $0.slug == sectionAlloc.slug }) else { continue }

        let sectionTop = cursorMs
        let sectionBottom = cursorMs + sectionAlloc.allocatedMs
        let isActive = tpl.items.contains { $0.path == activePath }

        sections.append(
            SectionRegion(
                slug: sectionAlloc.slug,
                path: sectionAlloc.path,
                title: sectionAlloc.title,
                isComplete: sectionAlloc.isComplete,
                isActive: isActive,
                isPastIncomplete: !sectionAlloc.isComplete && !isActive
                    && (template.sections.firstIndex { $0.items.contains { $0.path == activePath } } ?? -1)
                        > (template.sections.firstIndex { $0.slug == tpl.slug } ?? 0),
                isOverdue: sectionAlloc.isOverdue,
                completedWithinPace: sectionAlloc.completedWithinPace,
                top: sectionTop / norm,
                bottom: sectionBottom / norm
            ))

        // Distribute the section claim among leaves. Pacing has already done the
        // maths (TodoAllocation.allocatedMs is each leaf's claim). Items carry
        // no allocation in the claim sense, so use their elapsed.
        var leafCursorMs = sectionTop
        for item in tpl.items {
            let alloc = pacing.todoAllocations[item.path]
            let elapsedMs = alloc?.elapsedMs ?? 0
            let isItemComplete = alloc?.isComplete ?? false
            let isItemActive = item.path == activePath

            let claimMs = alloc?.allocatedMs ?? elapsedMs

            // Fill is the leaf's elapsed time, unconditionally — touched-but-
            // deselected todos keep their recorded time visible (invariant I3:
            // filled pixels equal elapsed time). Claims never drop below
            // elapsed, so the fill always fits inside the block.
            let fillMs = elapsedMs

            // Over-allocation: portion of fill beyond the leaf's stable
            // originalAllocatedMs. Items never get an over-treatment.
            let originalMs: Millis = item.kind != .item ? (alloc?.originalAllocatedMs ?? 0) : 0
            let isOver = item.kind != .item && fillMs > originalMs
            let normalFillMs = isOver ? originalMs : fillMs

            let top = leafCursorMs / norm
            let bottom = (leafCursorMs + claimMs) / norm
            blocks.append(
                LeafBlock(
                    path: item.path,
                    kind: item.kind,
                    isComplete: isItemComplete,
                    isActive: isItemActive,
                    top: top,
                    bottom: bottom,
                    fill: Slice(top: top, bottom: top + normalFillMs / norm),
                    overFill: Slice(
                        top: isOver ? top + originalMs / norm : top,
                        bottom: isOver ? top + fillMs / norm : top
                    )
                ))

            leafCursorMs += claimMs
        }

        cursorMs += sectionAlloc.allocatedMs
    }

    return RailLayout(sections: sections, blocks: blocks, nowLine: pacing.elapsedMs / norm)
}

import MeetingHUDCore
import SwiftUI

/// The narrow vertical strip on the right edge of the HUD.
///
/// The rail is a [0, 1] coordinate system: position 0 is the meeting's start,
/// position 1 its scheduled end. `computeRailLayout` hands back fractions, and
/// this view is the only place they become pixels — so the rail is
/// window-size-invariant by construction. See `docs/design/RAIL.md`.
///
/// Section bands and leaf blocks are siblings in one ZStack, not nested, which
/// avoids nested percentage calculations: a section's blocks tile it exactly.
struct ProgressRailView: View {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let layout: RailLayout
    let totalMs: Millis
    let elapsedMs: Millis
    let bankedMs: Millis

    private var isOvertime: Bool { elapsedMs > totalMs }
    private var overtimeMs: Millis { isOvertime ? elapsedMs - totalMs : 0 }

    var body: some View {
        GeometryReader { geometry in
            let height = geometry.size.height

            ZStack(alignment: .topLeading) {
                HUD.surface.opacity(0.3)

                ForEach(layout.sections) { section in
                    SectionBand(region: section, railHeight: height)
                }

                ForEach(layout.blocks) { block in
                    LeafBand(
                        block: block, railHeight: height,
                        overrunColor: bankedMs > 0 ? HUD.amber : HUD.danger,
                        activeFillColor: layout.sections.first { block.path.hasPrefix($0.slug + "/") }?.isOverdue
                            == true
                            ? HUD.danger : HUD.accent
                    )
                }

                // Overtime overlay: grows upward from the bottom, capped at half
                // the rail so it never swallows the whole timeline.
                if isOvertime {
                    let fraction = totalMs > 0 ? min(0.5, overtimeMs / totalMs) : 0
                    Rectangle()
                        .fill(HUD.danger.opacity(0.25))
                        .overlay(alignment: .top) { HairLine(color: HUD.danger.opacity(0.5)) }
                        .frame(height: height * fraction)
                        .offset(y: height * (1 - fraction))
                        .help("Overtime: +\(formatDuration(overtimeMs))")
                }

                // The now-line: elapsed / total, clamped to the bottom in overtime.
                Rectangle()
                    .fill(isOvertime ? HUD.danger : .white)
                    .frame(height: 2)
                    .shadow(color: (isOvertime ? HUD.danger : .white).opacity(0.7), radius: 2)
                    .offset(y: height * min(1, layout.nowLine) - 1)
            }
            .animation(reduceMotion ? nil : HUD.railAnimation, value: layout)
        }
        .clipped()
        .frame(width: 34)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Meeting pacing")
        .accessibilityValue("\(formatDuration(elapsedMs)) elapsed of \(formatDuration(totalMs))")
        .overlay(alignment: .leading) {
            HairLine(color: isOvertime ? HUD.danger.opacity(0.6) : HUD.border)
                .frame(width: 1)
        }
    }
}

/// A section's claim on the timeline — its band's height is exactly the time
/// the section list shows next to its title.
private struct SectionBand: View {
    let region: SectionRegion
    let railHeight: CGFloat

    var body: some View {
        Rectangle()
            .fill(background)
            .overlay(alignment: .bottom) { HairLine(color: .white.opacity(0.1)) }
            .overlay {
                if region.isComplete {
                    Image(systemName: "checkmark")
                        .font(.system(size: 7, weight: .bold))
                        .foregroundStyle(iconColor)
                }
            }
            .frame(height: max(0, region.span * railHeight))
            .offset(y: region.top * railHeight)
            .help(region.title)
    }

    private var background: Color {
        if region.isComplete {
            return (region.completedWithinPace == true ? HUD.success : HUD.danger).opacity(0.15)
        }
        if region.isOverdue { return HUD.danger.opacity(region.isActive ? 0.3 : 0.15) }
        if region.isPastIncomplete { return HUD.amber.opacity(0.18) }
        if region.isActive { return HUD.accent.opacity(0.1) }
        return .clear
    }

    private var iconColor: Color {
        region.completedWithinPace == true ? HUD.success.opacity(0.8) : HUD.danger.opacity(0.8)
    }
}

/// One leaf's block. Its height is the leaf's claim; the fill inside it is the
/// leaf's elapsed time, anchored to the top and growing downward. A todo that
/// has run past its original budget shows the overrun in red below the
/// original-allocation mark.
private struct LeafBand: View {
    let block: LeafBlock
    let railHeight: CGFloat
    let overrunColor: Color
    let activeFillColor: Color

    var body: some View {
        let blockHeight = max(0, block.span * railHeight)
        if blockHeight > 0 {
            ZStack(alignment: .topLeading) {
                Rectangle()
                    .fill(fillColor)
                    .frame(height: max(0, block.fill.span * railHeight))

                if block.overFill.span > 0 {
                    Rectangle()
                        .fill(overrunColor.opacity(0.7))
                        .frame(height: block.overFill.span * railHeight)
                        .offset(y: (block.overFill.top - block.top) * railHeight)
                }
            }
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .frame(height: blockHeight, alignment: .top)
            .clipped()
            .overlay {
                if block.isActive {
                    // Mirror the blue agenda selection even when overdue fill
                    // and the section background are red.
                    Rectangle().strokeBorder(HUD.accent, lineWidth: 1)
                }
            }
            .overlay(alignment: .bottom) {
                if !block.isActive { HairLine(color: .white.opacity(0.05)) }
            }
            .offset(y: block.top * railHeight)
            .zIndex(block.isActive ? 1 : 0)
        }
    }

    private var fillColor: Color {
        if block.isComplete { return HUD.success.opacity(0.3) }
        if block.isActive { return activeFillColor.opacity(0.6) }
        return HUD.muted.opacity(0.1)
    }
}

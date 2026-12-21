import SwiftUI

/// The HUD palette shared by agenda controls and the pacing rail.
enum HUD {
    static let bg = Color(hex: 0x0d1117)
    static let surface = Color(hex: 0x161b22)
    static let border = Color(hex: 0x21262d)
    static let text = Color(hex: 0xe6edf3)
    static let muted = Color(hex: 0x7d8590)
    static let accent = Color(hex: 0x58a6ff)
    static let success = Color(hex: 0x3fb950)
    static let warning = Color(hex: 0xd29922)
    static let danger = Color(hex: 0xf85149)
    static let amber = Color(hex: 0xe3b341)

    /// The rail redraws once a second; moves are linear over just under a tick
    /// so blocks creep smoothly instead of stepping.
    static let railAnimation: Animation = .linear(duration: 0.95)

    static func mono(_ size: CGFloat, weight: Font.Weight = .regular) -> Font {
        .system(size: size, weight: weight, design: .monospaced)
    }
}

extension Color {
    init(hex: UInt32) {
        self.init(
            .sRGB,
            red: Double((hex >> 16) & 0xff) / 255,
            green: Double((hex >> 8) & 0xff) / 255,
            blue: Double(hex & 0xff) / 255,
            opacity: 1
        )
    }
}

extension View {
    /// The bordered surface used for the header, the note panels and the
    /// dropdown menus.
    func hudPanel() -> some View {
        background(HUD.surface)
            .overlay(Rectangle().stroke(HUD.border, lineWidth: 1))
    }
}

/// A hairline divider at the HUD's border colour.
struct HairLine: View {
    var color: Color = HUD.border
    var body: some View {
        Rectangle().fill(color).frame(height: 1)
    }
}

/// True while the view tree is being drawn by `ImageRenderer` for a snapshot.
/// A couple of containers need a non-scrolling stand-in there.
extension EnvironmentValues {
    @Entry var hudSnapshot: Bool = false
}

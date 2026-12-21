import AppKit
import Testing

@testable import MeetingHUD

@MainActor
struct HUDKeyboardTests {
    private func key(_ code: UInt16, _ text: String, modifiers: NSEvent.ModifierFlags = [], windowNumber: Int = 0)
        throws -> NSEvent
    {
        try #require(
            NSEvent.keyEvent(
                with: .keyDown, location: .zero, modifierFlags: modifiers, timestamp: 0,
                windowNumber: windowNumber, context: nil, characters: text, charactersIgnoringModifiers: text,
                isARepeat: false, keyCode: code
            ))
    }

    @Test func onlyTheAttachedWindowReceivesCommands() throws {
        _ = NSApplication.shared
        // Neither window needs to become visible or take keyboard focus from the user.
        final class KeyWindow: NSWindow {
            override var isKeyWindow: Bool { true }
        }
        let hud = KeyWindow(contentRect: .zero, styleMask: .titled, backing: .buffered, defer: false)
        let other = NSWindow(contentRect: .zero, styleMask: .titled, backing: .buffered, defer: false)
        var commands: [HudCommand] = []
        let attachment = HUDWindowAttachment.Attachment(controller: HUDWindowController()) { commands.append($0) }
        hud.contentView = attachment
        defer { hud.contentView = nil }

        let otherEvent = try key(38, "j", windowNumber: other.windowNumber)
        #expect(otherEvent.window === other)
        #expect(!attachment.handle(otherEvent))
        #expect(attachment.handle(try key(38, "j", windowNumber: hud.windowNumber)))
        #expect(commands == [.next])
    }

    @Test func agendaKeys() throws {
        #expect(HudCommand(event: try key(38, "j"), isEditing: false) == .next)
        #expect(HudCommand(event: try key(126, ""), isEditing: false) == .previous)
        #expect(HudCommand(event: try key(49, " "), isEditing: false) == .toggleDone)
        #expect(HudCommand(event: try key(36, "\r"), isEditing: false) == .focusNotes)
    }

    @Test func textEditingReservesOnlyEscapeForTheHUD() throws {
        #expect(HudCommand(event: try key(35, "p"), isEditing: true) == nil)
        #expect(HudCommand(event: try key(125, ""), isEditing: true) == nil)
        #expect(HudCommand(event: try key(53, ""), isEditing: true) == .blur)
    }

    @Test(arguments: [NSEvent.ModifierFlags.command, .control, .option])
    func menuShortcutsPassThrough(_ modifier: NSEvent.ModifierFlags) throws {
        #expect(HudCommand(event: try key(38, "j", modifiers: modifier), isEditing: false) == nil)
    }
}

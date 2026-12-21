import AppKit
import SwiftUI

@MainActor
@Observable
final class HUDWindowController {
    private(set) var isFloating = false
    @ObservationIgnored private weak var window: NSWindow?

    func attach(to window: NSWindow) {
        self.window = window
        window.isMovableByWindowBackground = true
        window.level = isFloating ? .floating : .normal
    }

    func toggleFloating() {
        isFloating.toggle()
        window?.level = isFloating ? .floating : .normal
    }

    func snapToRightQuarter() {
        guard let window, let screen = window.screen ?? NSScreen.main else { return }
        let visible = screen.visibleFrame
        let width = (visible.width / 4).rounded()
        window.setFrame(
            NSRect(x: visible.maxX - width, y: visible.minY, width: width, height: visible.height),
            display: true,
            animate: true
        )
    }
}

/// SwiftUI owns this attachment alongside the actual HUD window. Scope shortcuts
/// to that window so panels, alerts and text editing keep their native keys.
struct HUDWindowAttachment: NSViewRepresentable {
    let controller: HUDWindowController
    let onCommand: (HudCommand) -> Void

    func makeNSView(context: Context) -> Attachment {
        Attachment(controller: controller, onCommand: onCommand)
    }

    func updateNSView(_ view: Attachment, context: Context) {
        view.onCommand = onCommand
    }

    static func dismantleNSView(_ view: Attachment, coordinator: ()) {
        view.removeMonitor()
    }

    final class Attachment: NSView {
        let controller: HUDWindowController
        var onCommand: (HudCommand) -> Void
        private var monitor: Any?

        init(controller: HUDWindowController, onCommand: @escaping (HudCommand) -> Void) {
            self.controller = controller
            self.onCommand = onCommand
            super.init(frame: .zero)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { nil }

        override func hitTest(_ point: NSPoint) -> NSView? { nil }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            removeMonitor()
            guard let window else { return }
            controller.attach(to: window)
            monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
                self?.handle(event) == true ? nil : event
            }
        }

        func removeMonitor() {
            if let monitor { NSEvent.removeMonitor(monitor) }
            monitor = nil
        }

        func handle(_ event: NSEvent) -> Bool {
            guard let window, event.window === window, window.isKeyWindow,
                window.attachedSheet == nil, NSApp.modalWindow == nil
            else { return false }
            let responder = window.firstResponder
            // A date field consumes navigation keys even outside text-editor mode.
            if responder is NSDatePicker { return false }
            guard let command = HudCommand(event: event, isEditing: responder is NSTextView) else { return false }
            if command == .blur { window.makeFirstResponder(nil) }
            onCommand(command)
            return true
        }
    }
}

enum HudCommand: Equatable {
    case next, previous, toggleDone, focusNotes, focusSpinOff, rebalance, blur

    init?(event: NSEvent, isEditing: Bool) {
        guard event.modifierFlags.intersection([.command, .control, .option]).isEmpty else { return nil }
        if isEditing {
            guard event.keyCode == 53 else { return nil }
            self = .blur
            return
        }
        switch event.keyCode {
        case 125: self = .next
        case 126: self = .previous
        case 36, 76: self = .focusNotes
        case 49: self = .toggleDone
        default:
            switch event.charactersIgnoringModifiers {
            case "j": self = .next
            case "k": self = .previous
            case "p": self = .focusSpinOff
            case "r": self = .rebalance
            default: return nil
            }
        }
    }
}

import AppKit
import MeetingHUDCore
import SwiftUI

/// Renders the HUD offscreen at its usual size and writes a PNG.
///
/// The HUD's whole job is a glanceable column beside your real work, so the
/// quickest check that a layout change still reads correctly is to look at it
/// at the size it actually runs. `just snapshot` wraps this.
@MainActor
enum Snapshot {
    static func render(to url: URL, size: CGSize = CGSize(width: 440, height: 1000)) {
        let store = MeetingStore()
        let session = AppSessionController(tokenStore: InMemoryTokenStore())
        let appSupport = Workspace.applicationSupport()
        store.initialize(workspace: appSupport)

        let preview = Workspace(root: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        defer { try? FileManager.default.removeItem(at: preview.root) }
        if store.run == nil {
            do {
                try preview.ensureDirectories()
                if let workspace = store.workspace, let first = store.availableTemplates.first {
                    try workspace.readTemplate(first).write(
                        to: preview.templateURL(first), atomically: true, encoding: .utf8)
                    store.initialize(workspace: preview)
                    store.startNewRun(templateId: first)
                } else {
                    try """
                    title: Sample Meeting
                    durationMinutes: 30
                    sections:
                      - slug: checkin
                        title: Check-in
                        todos:
                          - slug: status
                            title: Quick status
                    """.write(to: preview.templateURL("sample"), atomically: true, encoding: .utf8)
                    store.initialize(workspace: preview)
                    store.startNewRun(templateId: "sample")
                }
            } catch {
                FileHandle.standardError.write(Data("snapshot: \(error)\n".utf8))
                exit(1)
            }
        }
        let view = ContentView(windowController: nil)
            .environment(store)
            .environment(session)
            .environment(\.hudSnapshot, true)
            .frame(width: size.width, height: size.height)
            .preferredColorScheme(.dark)

        let renderer = ImageRenderer(content: view)
        renderer.scale = 2

        guard let image = renderer.nsImage,
            let tiff = image.tiffRepresentation,
            let bitmap = NSBitmapImageRep(data: tiff),
            let png = bitmap.representation(using: .png, properties: [:])
        else {
            FileHandle.standardError.write(Data("snapshot: could not render\n".utf8))
            exit(1)
        }
        do {
            try png.write(to: url)
            print("Wrote \(url.path(percentEncoded: false))")
        } catch {
            FileHandle.standardError.write(Data("snapshot: \(error)\n".utf8))
            exit(1)
        }
    }
}

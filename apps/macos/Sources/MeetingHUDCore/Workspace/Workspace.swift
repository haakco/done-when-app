import Foundation

/// Local storage root holding `meetings/*.yaml`, `meetings/history/` and
/// `meeting-hud.db`.
///
/// The app stores its local cache in Application Support (`DoneWhen/`).
/// Users can also import legacy workspace folders and export meeting types as YAML.
public struct Workspace: Sendable, Equatable {
    public let root: URL

    public init(root: URL) { self.root = root }

    public var meetingsDirectory: URL { root.appending(path: "meetings") }
    public var historyDirectory: URL { meetingsDirectory.appending(path: "history") }
    public var databaseURL: URL { root.appending(path: "meeting-hud.db") }

    /// Default local cache location inside the user's Application Support directory.
    public static func applicationSupport(fileManager: FileManager = .default) -> Workspace {
        let base =
            fileManager.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? fileManager.temporaryDirectory
        return Workspace(root: base.appending(path: "DoneWhen"))
    }

    /// Ensure the root and `meetings/` directories exist on disk.
    public func ensureDirectories(fileManager: FileManager = .default) throws {
        try fileManager.createDirectory(at: meetingsDirectory, withIntermediateDirectories: true)
    }

    /// Template ids (filename without extension) for every `.yaml`/`.yml` in
    /// `meetings/`, sorted by filename for stable default selection.
    public func templateIds() throws -> [String] {
        guard FileManager.default.fileExists(atPath: meetingsDirectory.path(percentEncoded: false)) else {
            return []
        }
        let files = try FileManager.default.contentsOfDirectory(
            at: meetingsDirectory,
            includingPropertiesForKeys: [.isRegularFileKey]
        )
        let templates = try files.filter { url in
            guard ["yaml", "yml"].contains(url.pathExtension) else { return false }
            return try url.resourceValues(forKeys: [.isRegularFileKey]).isRegularFile == true
        }
        return Set(
            templates
                .map { $0.deletingPathExtension().lastPathComponent }
        ).sorted()
    }

    public func templateURL(_ id: String) -> URL {
        let yaml = meetingsDirectory.appending(path: "\(id).yaml")
        let yml = meetingsDirectory.appending(path: "\(id).yml")
        var isDirectory: ObjCBool = false
        if FileManager.default.fileExists(atPath: yaml.path, isDirectory: &isDirectory), !isDirectory.boolValue {
            return yaml
        }
        return FileManager.default.fileExists(atPath: yml.path) ? yml : yaml
    }

    public func readTemplate(_ id: String) throws -> String {
        try String(contentsOf: templateURL(id), encoding: .utf8)
    }

    public func writeTemplate(id: String, content: String) throws {
        try ensureDirectories()
        let url = meetingsDirectory.appending(path: "\(id).yaml")
        try content.write(to: url, atomically: true, encoding: .utf8)
    }
}

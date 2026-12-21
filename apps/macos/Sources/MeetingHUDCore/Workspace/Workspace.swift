import Foundation

/// Where the meeting-hud data lives: the repository checkout holding
/// `meetings/*.yaml`, `meetings/history/` and `meeting-hud.db`.
///
/// Existing meeting data stays in this folder. Workspace resolution order:
///
/// 1. `MEETING_HUD_ROOT` in the environment,
/// 2. a folder the user picked before (stored in UserDefaults, as a security-
///    scoped bookmark so a sandboxed or translocated build keeps access),
/// 3. walking up from the executable — this is how a build living inside the
///    checkout (`dist/MeetingHUD.app`) finds its own repository,
/// 4. the current working directory and its parents.
public struct Workspace: Sendable, Equatable {
    public let root: URL

    public init(root: URL) { self.root = root }

    public var meetingsDirectory: URL { root.appending(path: "meetings") }
    public var historyDirectory: URL { meetingsDirectory.appending(path: "history") }
    public var databaseURL: URL { root.appending(path: "meeting-hud.db") }

    /// A directory is a workspace when it holds a `meetings/` folder.
    public static func isWorkspace(_ url: URL) -> Bool {
        var isDir: ObjCBool = false
        let path = url.appending(path: "meetings").path(percentEncoded: false)
        return FileManager.default.fileExists(atPath: path, isDirectory: &isDir) && isDir.boolValue
    }

    static func walkUp(from start: URL) -> URL? {
        var current = start.standardizedFileURL
        for _ in 0..<12 {
            if isWorkspace(current) { return current }
            let parent = current.deletingLastPathComponent().standardizedFileURL
            if parent == current { break }
            current = parent
        }
        return nil
    }

    /// Best guess at the workspace, or nil when the user needs to pick one.
    public static func discover(
        environment: [String: String] = ProcessInfo.processInfo.environment,
        bookmarked: URL? = nil
    ) -> Workspace? {
        if let raw = environment["MEETING_HUD_ROOT"], !raw.isEmpty {
            let url = URL(filePath: (raw as NSString).expandingTildeInPath)
            if isWorkspace(url) { return Workspace(root: url) }
        }
        if let bookmarked, isWorkspace(bookmarked) { return Workspace(root: bookmarked) }
        if let fromBundle = walkUp(from: Bundle.main.bundleURL) { return Workspace(root: fromBundle) }
        if let fromExecutable = walkUp(from: URL(filePath: CommandLine.arguments[0]).deletingLastPathComponent()) {
            return Workspace(root: fromExecutable)
        }
        if let fromCwd = walkUp(from: URL(filePath: FileManager.default.currentDirectoryPath)) {
            return Workspace(root: fromCwd)
        }
        return nil
    }

    /// Template ids (filename without extension) for every `.yaml`/`.yml` in
    /// `meetings/`, sorted by filename for stable default selection.
    public func templateIds() throws -> [String] {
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
}

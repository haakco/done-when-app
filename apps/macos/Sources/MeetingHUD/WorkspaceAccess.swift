import Foundation
import MeetingHUDCore

/// Owns one security-scoped access for the currently selected workspace.
final class WorkspaceAccess {
    private let defaults: UserDefaults
    private let key = "workspaceBookmark"
    private var accessedURL: URL?

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
    }

    deinit { accessedURL?.stopAccessingSecurityScopedResource() }

    func select(_ url: URL) -> Workspace {
        access(url)
        remember(url)
        return Workspace(root: url)
    }

    func resolve() -> Workspace? {
        var stale = false
        let bookmarked = defaults.data(forKey: key).flatMap { data in
            try? URL(
                resolvingBookmarkData: data, options: [.withSecurityScope, .withoutUI],
                bookmarkDataIsStale: &stale)
        }
        access(bookmarked)
        let workspace = Workspace.discover(bookmarked: bookmarked)
        if let bookmarked, bookmarked == workspace?.root {
            if stale { remember(bookmarked) }
        } else {
            access(nil)
        }
        return workspace
    }

    private func access(_ url: URL?) {
        guard accessedURL != url else { return }
        accessedURL?.stopAccessingSecurityScopedResource()
        accessedURL = nil
        if let url, url.startAccessingSecurityScopedResource() { accessedURL = url }
    }

    private func remember(_ url: URL) {
        if let data = try? url.bookmarkData(options: .withSecurityScope) {
            defaults.set(data, forKey: key)
        }
    }
}

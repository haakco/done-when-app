import Testing

@testable import MeetingHUDCore

@Suite("Shortcut permission store")
struct ShortcutPermissionStoreTests {
    @Test func defaultsToAskAndPersistsAllowAndDenyDecisions() {
        let backing = InMemoryKeyValueStore()
        let store = ShortcutPermissionStore(store: backing)

        #expect(store.decision(for: "Weekly retro setup") == .ask)
        #expect(!store.shouldRunImmediately(shortcutName: "Weekly retro setup"))
        #expect(!store.isDenied(shortcutName: "Weekly retro setup"))

        store.setDecision(.allow, for: "Weekly retro setup")
        store.setDecision(.deny, for: "Send summary")

        // Reloading from the same backing store preserves both rules independently.
        let reloaded = ShortcutPermissionStore(store: backing)
        #expect(reloaded.decision(for: "Weekly retro setup") == .allow)
        #expect(reloaded.shouldRunImmediately(shortcutName: "Weekly retro setup"))
        #expect(reloaded.decision(for: "Send summary") == .deny)
        #expect(reloaded.isDenied(shortcutName: "Send summary"))
        #expect(reloaded.decision(for: "Other shortcut") == .ask)

        // Resetting a single entry to .ask removes only that shortcut's override.
        reloaded.setDecision(.ask, for: "Weekly retro setup")
        #expect(reloaded.decision(for: "Weekly retro setup") == .ask)
        #expect(reloaded.decision(for: "Send summary") == .deny)

        // Blank names fail closed.
        #expect(reloaded.decision(for: "   ") == .deny)
    }
}

import MeetingHUDCore
import SwiftUI

/// Keep the instance selected when the user invoked the action, including when
/// the library and HUD are open at the same time.
struct DeleteInstanceConfirmation: ViewModifier {
    @Environment(MeetingStore.self) private var store
    @Binding var target: MeetingRun?
    var onDeleted: () -> Void = {}
    @State private var failure: String?

    func body(content: Content) -> some View {
        content
            .alert(item: $target) { instance in
                Alert(
                    title: Text("Are you sure?"),
                    message: Text(
                        "Delete the \(instance.templateId) instance from \(instance.startedAt.formatted()) and its notes and timing history?"
                    ),
                    primaryButton: .destructive(Text("Delete Instance")) {
                        do {
                            try store.deleteInstance(id: instance.id)
                            onDeleted()
                        } catch { failure = String(describing: error) }
                    },
                    secondaryButton: .cancel(Text("Keep Instance"))
                )
            }
            .alert(
                "Could not delete instance",
                isPresented: Binding(
                    get: { failure != nil }, set: { if !$0 { failure = nil } }
                )
            ) {
                Button("OK", role: .cancel) {}
            } message: {
                Text(failure ?? "")
            }
    }
}

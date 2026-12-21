public enum NoteKind: String, Sendable {
    case item
    case meeting
    case spinOff = "spin-off"
}

public struct RunNote: Sendable, Equatable, Identifiable {
    public let id: String
    public let runId: String
    public let path: String?
    public let kind: NoteKind
    public let body: String

    public init(id: String, runId: String, path: String?, kind: NoteKind, body: String) {
        self.id = id
        self.runId = runId
        self.path = path
        self.kind = kind
        self.body = body
    }
}

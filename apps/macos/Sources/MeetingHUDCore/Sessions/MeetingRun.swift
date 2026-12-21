import Foundation

public struct MeetingRun: Sendable, Equatable, Identifiable {
    public let id: String
    public let templateId: String
    public let templateHash: String
    public var startedAt: Date
    public var durationMinutes: Int
    public var activePath: String?
    public var completedAt: Date?

    public init(
        id: String,
        templateId: String,
        templateHash: String,
        startedAt: Date,
        durationMinutes: Int,
        activePath: String? = nil,
        completedAt: Date? = nil
    ) {
        self.id = id
        self.templateId = templateId
        self.templateHash = templateHash
        self.startedAt = startedAt
        self.durationMinutes = durationMinutes
        self.activePath = activePath
        self.completedAt = completedAt
    }

    public var endsAt: Date {
        startedAt.addingTimeInterval(Double(durationMinutes) * 60)
    }
}

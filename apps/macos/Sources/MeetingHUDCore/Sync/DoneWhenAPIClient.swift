import Foundation

public enum APIError: Error, Sendable, Equatable, CustomStringConvertible {
    case unauthorized(message: String)
    case notFound(message: String)
    case conflict(message: String)
    case http(statusCode: Int, error: String?, message: String)
    case transport(String)
    case invalidResponse
    case invalidURL(String)

    public var isUnauthorized: Bool {
        if case .unauthorized = self { return true }
        return false
    }

    public var isTransport: Bool {
        if case .transport = self { return true }
        return false
    }

    public var description: String {
        switch self {
        case .unauthorized(let message): "Unauthorized: \(message)"
        case .notFound(let message): "Not found: \(message)"
        case .conflict(let message): "Conflict: \(message)"
        case .http(let status, _, let message): "HTTP \(status): \(message)"
        case .transport(let message): "Network unavailable: \(message)"
        case .invalidResponse: "Server returned an invalid response."
        case .invalidURL(let raw): "Invalid API URL: \(raw)"
        }
    }
}

/// Async client for the Done When Meeting HUD REST API (`/api/v1/*`).
public final class DoneWhenAPIClient: Sendable {
    public let baseURL: URL
    private let session: URLSession
    private let tokenProvider: @Sendable () async throws -> String
    private let onUnauthorized: (@Sendable () async -> Void)?
    private let clock: @Sendable () -> Date
    private let offsetLock = NSLock()
    private nonisolated(unsafe) var storedServerTimeOffset: TimeInterval = 0

    public init(
        baseURL: URL,
        session: URLSession = .shared,
        tokenProvider: @escaping @Sendable () async throws -> String,
        onUnauthorized: (@Sendable () async -> Void)? = nil,
        clock: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.baseURL = baseURL
        self.session = session
        self.tokenProvider = tokenProvider
        self.onUnauthorized = onUnauthorized
        self.clock = clock
    }

    /// Last observed `serverTime - localClock` offset in seconds.
    public var serverTimeOffset: TimeInterval {
        offsetLock.lock()
        defer { offsetLock.unlock() }
        return storedServerTimeOffset
    }

    private func recordServerTime(_ serverTime: Date) {
        let offset = serverTime.timeIntervalSince(clock())
        offsetLock.lock()
        storedServerTimeOffset = offset
        offsetLock.unlock()
    }

    // ── Library & Meeting Types ───────────────────────────────────────────────

    public func getLibrary() async throws -> LibraryViewDTO {
        let response: LibraryViewDTO = try await sendJSON(method: "GET", pathSegments: ["api", "v1", "library"])
        recordServerTime(response.serverTime)
        return response
    }

    public func listMeetingTypes() async throws -> MeetingTypeListResponseDTO {
        let response: MeetingTypeListResponseDTO = try await sendJSON(
            method: "GET",
            pathSegments: ["api", "v1", "meeting-types"]
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func getMeetingType(id: String) async throws -> MeetingTypeResponseDTO {
        let response: MeetingTypeResponseDTO = try await sendJSON(
            method: "GET",
            pathSegments: ["api", "v1", "meeting-types", id]
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func saveMeetingType(id: String, title: String? = nil, yamlContent: String) async throws
        -> MeetingTypeResponseDTO
    {
        let body = SaveMeetingTypeRequestDTO(title: title, yamlContent: yamlContent)
        let response: MeetingTypeResponseDTO = try await sendJSON(
            method: "PUT",
            pathSegments: ["api", "v1", "meeting-types", id],
            body: body
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func importMeetingTypes(_ items: [ImportMeetingTypeItemDTO]) async throws -> ImportMeetingTypesResponseDTO {
        let body = ImportMeetingTypesRequestDTO(items: items)
        let response: ImportMeetingTypesResponseDTO = try await sendJSON(
            method: "POST",
            pathSegments: ["api", "v1", "meeting-types", "import"],
            body: body
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func exportMeetingType(id: String) async throws -> String {
        let (data, _) = try await sendRaw(
            method: "GET",
            pathSegments: ["api", "v1", "meeting-types", id, "export"],
            accept: "text/yaml"
        )
        guard let yaml = String(data: data, encoding: .utf8) else {
            throw APIError.invalidResponse
        }
        return yaml
    }

    // ── Meeting Runs ──────────────────────────────────────────────────────────

    public func createRun(_ request: CreateRunRequestDTO) async throws -> CreateRunResponseDTO {
        let response: CreateRunResponseDTO = try await sendJSON(
            method: "POST",
            pathSegments: ["api", "v1", "meeting-runs"],
            body: request
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func getRun(id: String, sinceSeq: Int64? = nil) async throws -> RunSnapshotDTO {
        let query = sinceSeq.map { [URLQueryItem(name: "sinceSeq", value: String($0))] } ?? []
        let response: RunSnapshotDTO = try await sendJSON(
            method: "GET",
            pathSegments: ["api", "v1", "meeting-runs", id],
            queryItems: query
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func deleteRun(id: String) async throws {
        _ = try await sendRaw(
            method: "DELETE",
            pathSegments: ["api", "v1", "meeting-runs", id]
        )
    }

    public func updateBounds(runId: String, request: UpdateBoundsRequestDTO) async throws -> RunResponseDTO {
        let response: RunResponseDTO = try await sendJSON(
            method: "PATCH",
            pathSegments: ["api", "v1", "meeting-runs", runId, "bounds"],
            body: request
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func appendEvents(runId: String, events: [AppendEventItemDTO]) async throws -> AppendEventsResponseDTO {
        let body = AppendEventsRequestDTO(events: events)
        let response: AppendEventsResponseDTO = try await sendJSON(
            method: "POST",
            pathSegments: ["api", "v1", "meeting-runs", runId, "events"],
            body: body
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func upsertNote(runId: String, noteId: String, request: UpsertNoteRequestDTO) async throws
        -> NoteResponseDTO
    {
        let response: NoteResponseDTO = try await sendJSON(
            method: "PUT",
            pathSegments: ["api", "v1", "meeting-runs", runId, "notes", noteId],
            body: request
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func upsertRollCall(runId: String, request: UpsertRollCallRequestDTO) async throws -> RollCallResponseDTO {
        let response: RollCallResponseDTO = try await sendJSON(
            method: "PUT",
            pathSegments: ["api", "v1", "meeting-runs", runId, "roll-call"],
            body: request
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func updateRatings(runId: String, request: UpdateRatingsRequestDTO) async throws -> RatingsResponseDTO {
        let response: RatingsResponseDTO = try await sendJSON(
            method: "PUT",
            pathSegments: ["api", "v1", "meeting-runs", runId, "ratings"],
            body: request
        )
        recordServerTime(response.serverTime)
        return response
    }

    public func finishRun(runId: String, request: FinishRunRequestDTO) async throws -> FinishRunResponseDTO {
        let response: FinishRunResponseDTO = try await sendJSON(
            method: "POST",
            pathSegments: ["api", "v1", "meeting-runs", runId, "finish"],
            body: request
        )
        recordServerTime(response.serverTime)
        return response
    }

    // ── HTTP Transport ────────────────────────────────────────────────────────

    private func sendJSON<Response: Decodable>(
        method: String,
        pathSegments: [String],
        queryItems: [URLQueryItem] = []
    ) async throws -> Response {
        let (data, _) = try await sendRaw(method: method, pathSegments: pathSegments, queryItems: queryItems)
        return try APIDateCodec.makeDecoder().decode(Response.self, from: data)
    }

    private func sendJSON<Body: Encodable, Response: Decodable>(
        method: String,
        pathSegments: [String],
        queryItems: [URLQueryItem] = [],
        body: Body
    ) async throws -> Response {
        let payload = try APIDateCodec.makeEncoder().encode(body)
        let (data, _) = try await sendRaw(
            method: method,
            pathSegments: pathSegments,
            queryItems: queryItems,
            body: payload
        )
        return try APIDateCodec.makeDecoder().decode(Response.self, from: data)
    }

    private func sendRaw(
        method: String,
        pathSegments: [String],
        queryItems: [URLQueryItem] = [],
        body: Data? = nil,
        accept: String = "application/json"
    ) async throws -> (Data, HTTPURLResponse) {
        let url = try buildURL(pathSegments: pathSegments, queryItems: queryItems)
        let token: String
        do {
            token = try await tokenProvider()
        } catch let authError as AuthError {
            if authError == .sessionExpired {
                await onUnauthorized?()
                throw APIError.unauthorized(message: authError.description)
            }
            throw APIError.transport(authError.description)
        }

        var request = URLRequest(url: url)
        request.httpMethod = method
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        request.setValue(accept, forHTTPHeaderField: "Accept")
        if let body {
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = body
        }

        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: request)
        } catch {
            throw APIError.transport(error.localizedDescription)
        }
        guard let http = response as? HTTPURLResponse else {
            throw APIError.invalidResponse
        }
        if (200..<300).contains(http.statusCode) {
            return (data, http)
        }
        let envelope = try? APIDateCodec.makeDecoder().decode(APIErrorEnvelopeDTO.self, from: data)
        let message = envelope?.message ?? String(data: data, encoding: .utf8) ?? "Request failed"
        if http.statusCode == 401 {
            await onUnauthorized?()
            throw APIError.unauthorized(message: message)
        }
        if http.statusCode == 404 {
            throw APIError.notFound(message: message)
        }
        if http.statusCode == 409 {
            throw APIError.conflict(message: message)
        }
        throw APIError.http(statusCode: http.statusCode, error: envelope?.error, message: message)
    }

    private func buildURL(pathSegments: [String], queryItems: [URLQueryItem]) throws -> URL {
        var url = baseURL
        for segment in pathSegments {
            url = url.appending(path: segment)
        }
        guard !queryItems.isEmpty else { return url }
        guard var components = URLComponents(url: url, resolvingAgainstBaseURL: false) else {
            throw APIError.invalidURL(url.absoluteString)
        }
        components.queryItems = queryItems
        guard let finalURL = components.url else {
            throw APIError.invalidURL(url.absoluteString)
        }
        return finalURL
    }
}

import Foundation

public struct CodexRelaySessionSummary: Identifiable, Codable, Hashable, Sendable {
    public let id: String
    public let title: String
    public let preview: String?
    public let cwd: String?
    public let workspaceName: String?
    public let source: String?
    public let originator: String?
    public let createdAt: String?
    public let updatedAt: String?
    public let fileSize: Int64?
    public let isArchived: Bool?
    public let relayedCascadeId: String?
    public let relayedAt: String?
    public let relayedCascadeIds: [String]?

    public var isRelayed: Bool {
        if let cid = relayedCascadeId, !cid.isEmpty { return true }
        return !(relayedCascadeIds?.isEmpty ?? true)
    }

    public var displayWorkspace: String {
        if let ws = workspaceName?.trimmingCharacters(in: .whitespacesAndNewlines), !ws.isEmpty {
            return ws
        }
        if let cwd = cwd?.trimmingCharacters(in: .whitespacesAndNewlines), !cwd.isEmpty {
            return URL(fileURLWithPath: cwd).lastPathComponent
        }
        return "Codex"
    }

    private static let isoFormatterWithFraction: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()

    private static let isoFormatterStandard: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        return f
    }()

    public var updatedDate: Date? {
        guard let raw = updatedAt ?? createdAt, !raw.isEmpty else { return nil }
        return Self.isoFormatterWithFraction.date(from: raw)
            ?? Self.isoFormatterStandard.date(from: raw)
    }

    public var relativeTimeString: String {
        guard let date = updatedDate else { return "" }
        let diff = Date().timeIntervalSince(date)
        if diff < 60 { return String(localized: "刚刚") }
        if diff < 3600 { return String(localized: "\(Int(diff / 60))分钟前") }
        if diff < 86400 { return String(localized: "\(Int(diff / 3600))小时前") }
        return String(localized: "\(Int(diff / 86400))天前")
    }
}

public struct CodexRelayMessage: Identifiable, Codable, Hashable, Sendable {
    public let id: String
    public let role: String
    public let text: String
    public let timestamp: String?

    public var isUser: Bool {
        role.lowercased() == "user"
    }
}

public struct CodexRelaySessionsResponse: Codable, Sendable {
    public let available: Bool
    public let codexDir: String?
    public let sessions: [CodexRelaySessionSummary]
    public let relayedCascadeIds: [String]?
}

public struct CodexRelaySessionDetailResponse: Codable, Sendable {
    public let session: CodexRelaySessionSummary
    public let totalMessages: Int
    public let truncated: Bool?
    public let messages: [CodexRelayMessage]
}

public struct CodexRelayContinueRequest: Encodable, Sendable {
    public let sessionId: String
    public let prompt: String?
    public let workspaceUri: String?
    public let model: String?
    public let maxHistoryMessages: Int?
}

public struct CodexRelayContinueResponse: Codable, Sendable {
    public let status: String?
    public let cascadeId: String?
    public let title: String?
    public let workspaceName: String?
    public let codexSessionId: String?
    public let error: String?
}

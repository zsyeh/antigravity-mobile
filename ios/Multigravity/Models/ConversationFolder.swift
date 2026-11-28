import Foundation
import SwiftUI

/// 用户自定义的会话文件夹：支持手动归类任意会话，也支持按工作区/纯对话自动收录。
public struct ConversationFolder: Identifiable, Codable, Hashable, Sendable {
    public let id: String
    public var name: String
    public var icon: String
    public var color: String
    public var conversationIds: [String]
    public var workspaces: [String]
    public var includePureChat: Bool

    enum CodingKeys: String, CodingKey {
        case id
        case name
        case icon
        case color
        case conversationIds
        case workspaces
        case includePureChat
    }

    public init(
        id: String = "fld_\(UUID().uuidString.prefix(12).lowercased())",
        name: String,
        icon: String = "folder.fill",
        color: String = "indigo",
        conversationIds: [String] = [],
        workspaces: [String] = [],
        includePureChat: Bool = false
    ) {
        self.id = id
        self.name = name
        self.icon = icon
        self.color = color
        self.conversationIds = conversationIds
        self.workspaces = workspaces
        self.includePureChat = includePureChat
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        self.id = try container.decode(String.self, forKey: .id)
        self.name = try container.decode(String.self, forKey: .name)
        self.icon = try container.decodeIfPresent(String.self, forKey: .icon) ?? "folder.fill"
        self.color = try container.decodeIfPresent(String.self, forKey: .color) ?? "indigo"
        self.conversationIds = try container.decodeIfPresent([String].self, forKey: .conversationIds) ?? []
        self.workspaces = try container.decodeIfPresent([String].self, forKey: .workspaces) ?? []
        self.includePureChat = try container.decodeIfPresent(Bool.self, forKey: .includePureChat) ?? false
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(id, forKey: .id)
        try container.encode(name, forKey: .name)
        try container.encode(icon, forKey: .icon)
        try container.encode(color, forKey: .color)
        if !conversationIds.isEmpty {
            try container.encode(conversationIds, forKey: .conversationIds)
        }
        if !workspaces.isEmpty {
            try container.encode(workspaces, forKey: .workspaces)
        }
        if includePureChat {
            try container.encode(includePureChat, forKey: .includePureChat)
        }
    }

    /// 判断某条未归档会话是否属于该自定义文件夹（显式归类、工作区自动收录、或纯对话自动收录）。
    public func matches(_ item: ConversationItem) -> Bool {
        if item.isArchived { return false }
        if conversationIds.contains(item.id) { return true }
        if includePureChat && item.isPureChat { return true }
        if !item.isPureChat && !workspaces.isEmpty && workspaces.contains(item.workspaceName) {
            return true
        }
        return false
    }

    /// 显式包含该会话（不含工作区自动匹配），用于 UI 勾选态展示。
    public func explicitlyContains(_ conversationId: String) -> Bool {
        conversationIds.contains(conversationId)
    }

    /// 是否由工作区/纯对话规则自动匹配（而非手动勾选）。
    public func matchesByRuleOnly(_ item: ConversationItem) -> Bool {
        guard !conversationIds.contains(item.id) else { return false }
        if includePureChat && item.isPureChat { return true }
        if !item.isPureChat && workspaces.contains(item.workspaceName) { return true }
        return false
    }

    public var tintColor: Color {
        ConversationFolderStyle.color(for: color)
    }

    public var resolvedIcon: String {
        let trimmed = icon.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? "folder.fill" : trimmed
    }
}

public struct ConversationFoldersResponse: Codable, Sendable {
    public let version: Int?
    public let updatedAt: String?
    public let folders: [ConversationFolder]

    public init(version: Int? = 1, updatedAt: String? = nil, folders: [ConversationFolder] = []) {
        self.version = version
        self.updatedAt = updatedAt
        self.folders = folders
    }
}

public struct ConversationFoldersUpdateRequest: Encodable, Sendable {
    public let folders: [ConversationFolder]

    public init(folders: [ConversationFolder]) {
        self.folders = folders
    }
}

public enum ConversationFolderStyle {
    public struct ColorOption: Identifiable, Hashable {
        public let key: String
        public let label: String
        public let color: Color
        public var id: String { key }
    }

    public struct IconOption: Identifiable, Hashable {
        public let symbol: String
        public let label: String
        public var id: String { symbol }
    }

    public static let colorOptions: [ColorOption] = [
        ColorOption(key: "indigo", label: String(localized: "靛蓝"), color: .indigo),
        ColorOption(key: "blue", label: String(localized: "蔚蓝"), color: .blue),
        ColorOption(key: "teal", label: String(localized: "青绿"), color: .teal),
        ColorOption(key: "emerald", label: String(localized: "翠绿"), color: Color(red: 0.12, green: 0.68, blue: 0.44)),
        ColorOption(key: "amber", label: String(localized: "琥珀"), color: .orange),
        ColorOption(key: "coral", label: String(localized: "珊瑚"), color: Color(red: 0.92, green: 0.34, blue: 0.34)),
        ColorOption(key: "purple", label: String(localized: "紫罗兰"), color: .purple),
        ColorOption(key: "pink", label: String(localized: "玫粉"), color: .pink),
        ColorOption(key: "slate", label: String(localized: "石墨"), color: Color(red: 0.44, green: 0.48, blue: 0.54)),
    ]

    public static let iconOptions: [IconOption] = [
        IconOption(symbol: "folder.fill", label: String(localized: "文件夹")),
        IconOption(symbol: "book.fill", label: String(localized: "学习")),
        IconOption(symbol: "graduationcap.fill", label: String(localized: "课程")),
        IconOption(symbol: "briefcase.fill", label: String(localized: "工作")),
        IconOption(symbol: "terminal.fill", label: String(localized: "代码")),
        IconOption(symbol: "cpu.fill", label: String(localized: "硬件")),
        IconOption(symbol: "sparkles", label: String(localized: "灵感")),
        IconOption(symbol: "doc.text.fill", label: String(localized: "文档")),
        IconOption(symbol: "bookmark.fill", label: String(localized: "收藏")),
        IconOption(symbol: "tray.full.fill", label: String(localized: "收纳")),
        IconOption(symbol: "wrench.and.screwdriver.fill", label: String(localized: "工具")),
        IconOption(symbol: "lightbulb.fill", label: String(localized: "想法")),
        IconOption(symbol: "globe", label: String(localized: "网络")),
        IconOption(symbol: "hammer.fill", label: String(localized: "构建")),
        IconOption(symbol: "star.fill", label: String(localized: "重点")),
        IconOption(symbol: "bolt.fill", label: String(localized: "常用")),
    ]

    public static func color(for key: String) -> Color {
        switch key.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "blue": return .blue
        case "teal": return .teal
        case "emerald", "green": return Color(red: 0.12, green: 0.68, blue: 0.44)
        case "amber", "orange", "yellow": return .orange
        case "coral", "red": return Color(red: 0.92, green: 0.34, blue: 0.34)
        case "purple": return .purple
        case "pink": return .pink
        case "slate", "gray", "grey": return Color(red: 0.44, green: 0.48, blue: 0.54)
        default: return .indigo
        }
    }
}

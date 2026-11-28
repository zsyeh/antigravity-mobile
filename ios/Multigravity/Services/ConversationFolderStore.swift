import Foundation
import Observation
import SwiftUI

/// 自定义文件夹仓库：按网关 Profile 隔离的 UserDefaults 本地缓存 + Go 网关 `/gateway/folders` 跨端同步。
@MainActor
@Observable
public final class ConversationFolderStore {
    public static let shared = ConversationFolderStore()
    public static let maxFolders = 64

    public private(set) var folders: [ConversationFolder] = []
    public private(set) var isSyncing: Bool = false
    public var syncError: String? = nil

    private var lastSyncTask: Task<Void, Never>? = nil

    private init() {
        self.folders = Self.loadCache(for: Self.currentCacheKey())
    }

    private static func currentCacheKey() -> String {
        if AppSettings.shared.isDemoMode {
            return "mgy_conversation_folders_v1.demo"
        }
        if let profileId = GatewayProfileStore.shared.activeProfileId, !profileId.isEmpty {
            return "mgy_conversation_folders_v1.\(profileId)"
        }
        return "mgy_conversation_folders_v1.default"
    }

    private static func loadCache(for key: String) -> [ConversationFolder] {
        guard let data = UserDefaults.standard.data(forKey: key),
              let decoded = try? JSONDecoder().decode([ConversationFolder].self, from: data) else {
            return []
        }
        return decoded
    }

    private static func saveCache(_ folders: [ConversationFolder], for key: String) {
        if let data = try? JSONEncoder().encode(folders) {
            UserDefaults.standard.set(data, forKey: key)
        }
    }

    public func reloadForActiveGateway() {
        lastSyncTask?.cancel()
        lastSyncTask = nil
        syncError = nil
        isSyncing = false
        folders = Self.loadCache(for: Self.currentCacheKey())
    }

    public func clearForUnpaired() {
        lastSyncTask?.cancel()
        lastSyncTask = nil
        syncError = nil
        isSyncing = false
        folders = []
    }

    public func folder(id: String) -> ConversationFolder? {
        folders.first(where: { $0.id == id })
    }

    /// 返回包含某会话的所有自定义文件夹（含手动归类及工作区规则匹配）。
    public func folders(matching item: ConversationItem) -> [ConversationFolder] {
        folders.filter { $0.matches(item) }
    }

    public func refresh() async {
        guard AppSettings.shared.isPaired, let baseURL = AppSettings.shared.serverURL else { return }
        let startEpoch = GatewayRuntimeState.shared.epoch
        let cacheKey = Self.currentCacheKey()
        do {
            let resp = try await APIClient.shared.fetchConversationFolders(baseURL: baseURL)
            guard GatewayRuntimeState.shared.epoch == startEpoch else { return }
            let serverFolders = Array(resp.folders.prefix(Self.maxFolders))
            if serverFolders != folders {
                folders = serverFolders
                Self.saveCache(serverFolders, for: cacheKey)
            }
            if syncError != nil { syncError = nil }
        } catch {
            // 离线或旧版本网关 404 时静默保留本地缓存
        }
    }

    @discardableResult
    public func createFolder(
        name: String,
        icon: String = "folder.fill",
        color: String = "indigo",
        conversationIds: [String] = [],
        workspaces: [String] = [],
        includePureChat: Bool = false
    ) -> ConversationFolder? {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, folders.count < Self.maxFolders else { return nil }
        let created = ConversationFolder(
            name: String(trimmed.prefix(48)),
            icon: icon,
            color: color,
            conversationIds: Array(NSOrderedSet(array: conversationIds).compactMap { $0 as? String }),
            workspaces: Array(NSOrderedSet(array: workspaces).compactMap { $0 as? String }),
            includePureChat: includePureChat
        )
        var next = folders
        next.append(created)
        applyAndSync(next)
        return created
    }

    public func updateFolder(_ updated: ConversationFolder) {
        let trimmed = updated.name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        guard let idx = folders.firstIndex(where: { $0.id == updated.id }) else { return }
        var normalized = updated
        normalized.name = String(trimmed.prefix(48))
        var next = folders
        next[idx] = normalized
        applyAndSync(next)
    }

    public func deleteFolder(id: String) {
        let next = folders.filter { $0.id != id }
        guard next.count != folders.count else { return }
        applyAndSync(next)
    }

    public func moveFolder(from sourceIndex: Int, to destinationIndex: Int) {
        guard folders.indices.contains(sourceIndex),
              folders.indices.contains(destinationIndex),
              sourceIndex != destinationIndex else { return }
        var next = folders
        let item = next.remove(at: sourceIndex)
        next.insert(item, at: destinationIndex)
        applyAndSync(next)
    }

    public func moveFolders(fromOffsets source: IndexSet, toOffset destination: Int) {
        var next = folders
        next.move(fromOffsets: source, toOffset: destination)
        applyAndSync(next)
    }

    /// 切换某会话在指定文件夹中的显式归属。
    public func toggleConversation(_ conversationId: String, inFolder folderId: String) {
        guard let idx = folders.firstIndex(where: { $0.id == folderId }) else { return }
        var next = folders
        if let existingIdx = next[idx].conversationIds.firstIndex(of: conversationId) {
            next[idx].conversationIds.remove(at: existingIdx)
        } else {
            next[idx].conversationIds.append(conversationId)
        }
        applyAndSync(next)
    }

    /// 将某会话显式归属同步为指定的文件夹 ID 集合。
    public func setExplicitFolders(_ folderIds: Set<String>, forConversation conversationId: String) {
        var next = folders
        var changed = false
        for idx in next.indices {
            let shouldContain = folderIds.contains(next[idx].id)
            let alreadyContains = next[idx].conversationIds.contains(conversationId)
            if shouldContain && !alreadyContains {
                next[idx].conversationIds.append(conversationId)
                changed = true
            } else if !shouldContain && alreadyContains {
                next[idx].conversationIds.removeAll(where: { $0 == conversationId })
                changed = true
            }
        }
        if changed {
            applyAndSync(next)
        }
    }

    /// 批量设置某个文件夹的显式会话列表。
    public func setConversations(_ conversationIds: [String], forFolder folderId: String) {
        guard let idx = folders.firstIndex(where: { $0.id == folderId }) else { return }
        var next = folders
        next[idx].conversationIds = conversationIds
        applyAndSync(next)
    }

    /// 清理已永久删除会话在各文件夹中的残留 ID（可选延迟整理）。
    public func removeDeletedConversation(id conversationId: String) {
        var next = folders
        var changed = false
        for idx in next.indices {
            if next[idx].conversationIds.contains(conversationId) {
                next[idx].conversationIds.removeAll(where: { $0 == conversationId })
                changed = true
            }
        }
        if changed {
            applyAndSync(next)
        }
    }

    public func applyAndSync(_ raw: [ConversationFolder]) {
        var dedup: [ConversationFolder] = []
        var seen = Set<String>()
        for f in raw {
            let trimmedId = f.id.trimmingCharacters(in: .whitespacesAndNewlines)
            let trimmedName = f.name.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmedId.isEmpty, !trimmedName.isEmpty else { continue }
            if seen.insert(trimmedId).inserted {
                var clean = f
                clean.name = String(trimmedName.prefix(48))
                dedup.append(clean)
                if dedup.count == Self.maxFolders { break }
            }
        }

        let cacheKey = Self.currentCacheKey()
        self.folders = dedup
        Self.saveCache(dedup, for: cacheKey)
        self.syncError = nil

        guard AppSettings.shared.isPaired, let baseURL = AppSettings.shared.serverURL else { return }
        let epoch = GatewayRuntimeState.shared.epoch
        let payload = dedup
        lastSyncTask?.cancel()
        isSyncing = true
        lastSyncTask = Task { [weak self] in
            guard let self else { return }
            defer {
                if !Task.isCancelled {
                    self.isSyncing = false
                }
            }
            do {
                let resp = try await APIClient.shared.saveConversationFolders(payload, baseURL: baseURL)
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                let serverFolders = Array(resp.folders.prefix(Self.maxFolders))
                if serverFolders != self.folders {
                    self.folders = serverFolders
                    Self.saveCache(serverFolders, for: cacheKey)
                }
            } catch {
                guard !Task.isCancelled else { return }
                // 静默兜底本地保存，兼容旧版网关
            }
        }
    }
}

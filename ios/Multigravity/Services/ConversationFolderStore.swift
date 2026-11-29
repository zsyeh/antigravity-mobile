import Foundation
import Observation
import SwiftUI

/// 自定义文件夹仓库：按网关 Profile 隔离的 UserDefaults 本地缓存 + Go 网关 `/gateway/folders` 跨端原子增量同步。
@MainActor
@Observable
public final class ConversationFolderStore {
    public static let shared = ConversationFolderStore()
    public static let maxFolders = 64

    public private(set) var folders: [ConversationFolder] = []
    public private(set) var revision: Int64 = 0
    public private(set) var isSyncing: Bool = false
    public var syncError: String? = nil
    /// 本地草稿 ID -> 目标自定义分类 ID（待草稿发送首条消息晋升为真实 cascadeId 时迁移同步）。
    public private(set) var pendingDraftFolders: [String: String] = [:]

    private var lastSyncTask: Task<Void, Never>? = nil
    private var inFlightRefreshTask: Task<Void, Never>? = nil
    private var lastRefreshAt: Date = .distantPast
    private static let minRefreshInterval: TimeInterval = 4.0

    private struct CachedState: Codable {
        let revision: Int64
        let folders: [ConversationFolder]
    }

    private init() {
        let cached = Self.loadCache(for: Self.currentCacheKey())
        self.revision = cached.revision
        self.pendingDraftFolders = Self.loadPendingDraftFolders(for: Self.currentPendingDraftKey())
        self.folders = Self.overlayPendingDrafts(self.pendingDraftFolders, onto: cached.folders)
    }

    private static func currentProfileSuffix() -> String {
        if AppSettings.shared.isDemoMode {
            return "demo"
        }
        if let profileId = GatewayProfileStore.shared.activeProfileId, !profileId.isEmpty {
            return profileId
        }
        return "default"
    }

    private static func currentCacheKey() -> String {
        "mgy_conversation_folders_v1.\(currentProfileSuffix())"
    }

    private static func currentPendingDraftKey() -> String {
        "mgy_pending_draft_folders_v1.\(currentProfileSuffix())"
    }

    private static func isLocalDraftId(_ id: String) -> Bool {
        id.hasPrefix("local_draft_") || id.hasPrefix("draft_")
    }

    private static func loadCache(for key: String) -> CachedState {
        guard let data = UserDefaults.standard.data(forKey: key) else {
            return CachedState(revision: 0, folders: [])
        }
        if let decoded = try? JSONDecoder().decode(CachedState.self, from: data) {
            return decoded
        }
        // Backward compatibility with v1 array-only cache
        if let legacy = try? JSONDecoder().decode([ConversationFolder].self, from: data) {
            return CachedState(revision: 0, folders: legacy)
        }
        return CachedState(revision: 0, folders: [])
    }

    private static func saveCache(_ folders: [ConversationFolder], revision: Int64, for key: String) {
        let state = CachedState(revision: revision, folders: folders)
        if let data = try? JSONEncoder().encode(state) {
            UserDefaults.standard.set(data, forKey: key)
        }
    }

    private static func loadPendingDraftFolders(for key: String) -> [String: String] {
        (UserDefaults.standard.dictionary(forKey: key) as? [String: String]) ?? [:]
    }

    private static func savePendingDraftFolders(_ map: [String: String], for key: String) {
        if map.isEmpty {
            UserDefaults.standard.removeObject(forKey: key)
        } else {
            UserDefaults.standard.set(map, forKey: key)
        }
    }

    /// Re-injects active local draft bindings onto server-provided folders so background refreshes never
    /// evict unsent local drafts from their chosen category.
    private static func overlayPendingDrafts(
        _ pending: [String: String],
        onto base: [ConversationFolder]
    ) -> [ConversationFolder] {
        guard !pending.isEmpty else { return base }
        var result = base
        for (draftId, folderId) in pending {
            guard let idx = result.firstIndex(where: { $0.id == folderId }) else { continue }
            if !result[idx].conversationIds.contains(draftId) {
                result[idx].conversationIds.append(draftId)
            }
        }
        return result
    }

    /// Strips purely local draft IDs before sending folder definitions to the gateway.
    private static func strippingLocalDrafts(_ folder: ConversationFolder) -> ConversationFolder {
        var copy = folder
        copy.conversationIds.removeAll(where: { isLocalDraftId($0) })
        return copy
    }

    private static func strippingLocalDrafts(_ list: [ConversationFolder]) -> [ConversationFolder] {
        list.map { strippingLocalDrafts($0) }
    }

    private static func deduplicated(_ ids: [String]) -> [String] {
        var seen = Set<String>()
        var result: [String] = []
        result.reserveCapacity(ids.count)
        for raw in ids {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty, seen.insert(trimmed).inserted {
                result.append(trimmed)
            }
        }
        return result
    }

    private func applyServerResponse(_ resp: ConversationFoldersResponse, cacheKey: String) {
        let serverFolders = Array(resp.folders.prefix(Self.maxFolders))
        let merged = Self.overlayPendingDrafts(pendingDraftFolders, onto: serverFolders)
        let nextRev = max(resp.resolvedRevision, 0)
        if nextRev != revision {
            revision = nextRev
        }
        if merged != folders {
            folders = merged
        }
        Self.saveCache(merged, revision: revision, for: cacheKey)
        if syncError != nil {
            syncError = nil
        }
    }

    public func reloadForActiveGateway() {
        lastSyncTask?.cancel()
        lastSyncTask = nil
        inFlightRefreshTask?.cancel()
        inFlightRefreshTask = nil
        lastRefreshAt = .distantPast
        syncError = nil
        isSyncing = false
        let cached = Self.loadCache(for: Self.currentCacheKey())
        revision = cached.revision
        pendingDraftFolders = Self.loadPendingDraftFolders(for: Self.currentPendingDraftKey())
        folders = Self.overlayPendingDrafts(pendingDraftFolders, onto: cached.folders)
    }

    public func clearForUnpaired() {
        lastSyncTask?.cancel()
        lastSyncTask = nil
        inFlightRefreshTask?.cancel()
        inFlightRefreshTask = nil
        lastRefreshAt = .distantPast
        syncError = nil
        isSyncing = false
        revision = 0
        pendingDraftFolders = [:]
        folders = []
    }

    public func folder(id: String) -> ConversationFolder? {
        folders.first(where: { $0.id == id })
    }

    /// 返回包含某会话的所有自定义文件夹（含手动归类及工作区规则匹配）。
    public func folders(matching item: ConversationItem) -> [ConversationFolder] {
        folders.filter { $0.matches(item) }
    }

    public func refresh(force: Bool = false) async {
        guard AppSettings.shared.isPaired, let baseURL = AppSettings.shared.serverURL else { return }
        if !force && Date().timeIntervalSince(lastRefreshAt) < Self.minRefreshInterval {
            return
        }
        if let existing = inFlightRefreshTask {
            await existing.value
            if !force { return }
        }
        let startEpoch = GatewayRuntimeState.shared.epoch
        let cacheKey = Self.currentCacheKey()
        let task = Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let resp = try await APIClient.shared.fetchConversationFolders(baseURL: baseURL)
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == startEpoch else { return }
                self.lastRefreshAt = Date()
                self.applyServerResponse(resp, cacheKey: cacheKey)
            } catch {
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == startEpoch else { return }
                // 旧版网关 404 时静默保留本地缓存；强制刷新遇网络错误时提示以便重试
                if force {
                    if case APIError.serverError(let code, _) = error, code == 404 {
                        return
                    }
                    self.syncError = error.localizedDescription
                }
            }
        }
        inFlightRefreshTask = task
        await task.value
        if inFlightRefreshTask == task {
            inFlightRefreshTask = nil
        }
    }

    public func retrySync() {
        syncError = nil
        Task {
            await refresh(force: true)
        }
    }

    // MARK: - 本地草稿绑定与真实会话 ID 迁移

    /// 记录本地草稿的目标自定义分类（持久化到 UserDefaults，跨重启保留）。
    public func setPendingTargetFolder(draftId: String, folderId: String) {
        let trimmedDraft = draftId.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedFolder = folderId.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedDraft.isEmpty, !trimmedFolder.isEmpty else { return }
        pendingDraftFolders[trimmedDraft] = trimmedFolder
        Self.savePendingDraftFolders(pendingDraftFolders, for: Self.currentPendingDraftKey())
    }

    public func pendingTargetFolderId(for draftId: String) -> String? {
        pendingDraftFolders[draftId]
    }

    public func clearPendingDraftFolder(draftId: String) {
        guard pendingDraftFolders.removeValue(forKey: draftId) != nil else { return }
        Self.savePendingDraftFolders(pendingDraftFolders, for: Self.currentPendingDraftKey())
    }

    /// 将新建本地草稿立即归入指定自定义分类（无需绑定电脑本地目录，也不产生脏远端 ID）。
    public func bindDraftToFolder(draftId: String, folderId: String) {
        let trimmedDraft = draftId.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedFolder = folderId.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedDraft.isEmpty, !trimmedFolder.isEmpty else { return }
        setPendingTargetFolder(draftId: trimmedDraft, folderId: trimmedFolder)
        if let idx = folders.firstIndex(where: { $0.id == trimmedFolder }) {
            if !folders[idx].conversationIds.contains(trimmedDraft) {
                var next = folders
                next[idx].conversationIds.append(trimmedDraft)
                folders = next
                Self.saveCache(next, revision: revision, for: Self.currentCacheKey())
            }
        }
    }

    /// 当本地草稿发出首条消息获得真实 `cascadeId` 时，将分类归属无缝迁移并原子同步到网关。
    public func migrateConversationId(from oldId: String, to newId: String) {
        let trimmedOld = oldId.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedNew = newId.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedOld.isEmpty, !trimmedNew.isEmpty, trimmedOld != trimmedNew else { return }

        var affectedFolderIds: [String] = []
        if let pendingFolder = pendingDraftFolders.removeValue(forKey: trimmedOld) {
            Self.savePendingDraftFolders(pendingDraftFolders, for: Self.currentPendingDraftKey())
            affectedFolderIds.append(pendingFolder)
        }

        var next = folders
        var localChanged = false
        for idx in next.indices {
            var ids = next[idx].conversationIds
            let hadOld = ids.contains(trimmedOld)
            let isTarget = hadOld || affectedFolderIds.contains(next[idx].id)
            guard isTarget else { continue }
            if hadOld {
                ids.removeAll(where: { $0 == trimmedOld })
            }
            if !ids.contains(trimmedNew) {
                ids.append(trimmedNew)
            }
            next[idx].conversationIds = ids
            localChanged = true
            if !affectedFolderIds.contains(next[idx].id) {
                affectedFolderIds.append(next[idx].id)
            }
        }

        if localChanged {
            folders = next
            Self.saveCache(next, revision: revision, for: Self.currentCacheKey())
        }

        guard !affectedFolderIds.isEmpty, !Self.isLocalDraftId(trimmedNew) else { return }
        let removeOldRemotely = !Self.isLocalDraftId(trimmedOld)

        guard AppSettings.shared.isPaired, let baseURL = AppSettings.shared.serverURL else { return }
        let epoch = GatewayRuntimeState.shared.epoch
        let cacheKey = Self.currentCacheKey()
        let folderIdsToSync = affectedFolderIds

        Task { @MainActor [weak self] in
            guard let self else { return }
            for fid in folderIdsToSync {
                let req = ConversationFolderMutationRequest(
                    action: "add_conversation",
                    folderId: fid,
                    conversationId: trimmedNew,
                    expectedRevision: self.revision > 0 ? self.revision : nil
                )
                await self.performAtomicMutation(req, fallbackFolders: self.folders, baseURL: baseURL, epoch: epoch, cacheKey: cacheKey)
            }
            if removeOldRemotely {
                let remReq = ConversationFolderMutationRequest(
                    action: "remove_conversation",
                    conversationId: trimmedOld,
                    expectedRevision: self.revision > 0 ? self.revision : nil
                )
                await self.performAtomicMutation(remReq, fallbackFolders: self.folders, baseURL: baseURL, epoch: epoch, cacheKey: cacheKey)
            }
        }
    }

    // MARK: - 原子增量 CRUD 操作（多设备安全）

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
            conversationIds: Self.deduplicated(conversationIds),
            workspaces: Self.deduplicated(workspaces),
            includePureChat: includePureChat
        )
        var next = folders
        next.append(created)
        commitLocalState(next)
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "upsert_folder",
                folder: Self.strippingLocalDrafts(created),
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
        return created
    }

    public func updateFolder(_ updated: ConversationFolder) {
        let trimmed = updated.name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        guard let idx = folders.firstIndex(where: { $0.id == updated.id }) else { return }
        var normalized = updated
        normalized.name = String(trimmed.prefix(48))
        normalized.conversationIds = Self.deduplicated(normalized.conversationIds)
        normalized.workspaces = Self.deduplicated(normalized.workspaces)
        var next = folders
        next[idx] = normalized
        commitLocalState(next)
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "upsert_folder",
                folder: Self.strippingLocalDrafts(normalized),
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
    }

    public func deleteFolder(id: String) {
        let next = folders.filter { $0.id != id }
        guard next.count != folders.count else { return }
        let removedDrafts = pendingDraftFolders.filter { $0.value == id }.map(\.key)
        if !removedDrafts.isEmpty {
            for k in removedDrafts { pendingDraftFolders.removeValue(forKey: k) }
            Self.savePendingDraftFolders(pendingDraftFolders, for: Self.currentPendingDraftKey())
        }
        commitLocalState(next)
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "delete_folder",
                folderId: id,
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
    }

    public func moveFolder(from sourceIndex: Int, to destinationIndex: Int) {
        guard folders.indices.contains(sourceIndex),
              folders.indices.contains(destinationIndex),
              sourceIndex != destinationIndex else { return }
        var next = folders
        let item = next.remove(at: sourceIndex)
        next.insert(item, at: destinationIndex)
        commitLocalState(next)
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "reorder",
                folderIds: next.map(\.id),
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
    }

    public func moveFolders(fromOffsets source: IndexSet, toOffset destination: Int) {
        var next = folders
        next.move(fromOffsets: source, toOffset: destination)
        commitLocalState(next)
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "reorder",
                folderIds: next.map(\.id),
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
    }

    /// 将某会话显式添加到指定分类。
    public func addConversation(_ conversationId: String, toFolder folderId: String) {
        let trimmedConv = conversationId.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedConv.isEmpty else { return }
        if Self.isLocalDraftId(trimmedConv) {
            bindDraftToFolder(draftId: trimmedConv, folderId: folderId)
            return
        }
        guard let idx = folders.firstIndex(where: { $0.id == folderId }) else { return }
        guard !folders[idx].conversationIds.contains(trimmedConv) else { return }
        var next = folders
        next[idx].conversationIds.append(trimmedConv)
        commitLocalState(next)
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "add_conversation",
                folderId: folderId,
                conversationId: trimmedConv,
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
    }

    /// 将某会话从指定分类移除。
    public func removeConversation(_ conversationId: String, fromFolder folderId: String) {
        let trimmedConv = conversationId.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedConv.isEmpty else { return }
        if pendingDraftFolders[trimmedConv] == folderId {
            clearPendingDraftFolder(draftId: trimmedConv)
        }
        guard let idx = folders.firstIndex(where: { $0.id == folderId }) else { return }
        guard folders[idx].conversationIds.contains(trimmedConv) else { return }
        var next = folders
        next[idx].conversationIds.removeAll(where: { $0 == trimmedConv })
        commitLocalState(next)
        if Self.isLocalDraftId(trimmedConv) { return }
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "remove_conversation",
                folderId: folderId,
                conversationId: trimmedConv,
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
    }

    /// 切换某会话在指定文件夹中的显式归属。
    public func toggleConversation(_ conversationId: String, inFolder folderId: String) {
        guard let idx = folders.firstIndex(where: { $0.id == folderId }) else { return }
        if folders[idx].conversationIds.contains(conversationId) {
            removeConversation(conversationId, fromFolder: folderId)
        } else {
            addConversation(conversationId, toFolder: folderId)
        }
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
        next[idx].conversationIds = Self.deduplicated(conversationIds)
        commitLocalState(next)
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "upsert_folder",
                folder: Self.strippingLocalDrafts(next[idx]),
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
    }

    /// 清理已永久删除会话在各文件夹中的残留 ID。
    public func removeDeletedConversation(id conversationId: String) {
        clearPendingDraftFolder(draftId: conversationId)
        var next = folders
        var changed = false
        for idx in next.indices {
            if next[idx].conversationIds.contains(conversationId) {
                next[idx].conversationIds.removeAll(where: { $0 == conversationId })
                changed = true
            }
        }
        guard changed else { return }
        commitLocalState(next)
        if Self.isLocalDraftId(conversationId) { return }
        enqueueAtomicMutation(
            ConversationFolderMutationRequest(
                action: "remove_conversation",
                conversationId: conversationId,
                expectedRevision: revision > 0 ? revision : nil
            ),
            fallbackFolders: next
        )
    }

    // MARK: - 内部持久化与跨端同步管线

    private func commitLocalState(_ raw: [ConversationFolder]) {
        let clean = Self.sanitizeList(raw)
        self.folders = clean
        Self.saveCache(clean, revision: revision, for: Self.currentCacheKey())
        self.syncError = nil
    }

    private static func sanitizeList(_ raw: [ConversationFolder]) -> [ConversationFolder] {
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
        return dedup
    }

    private func enqueueAtomicMutation(
        _ mutation: ConversationFolderMutationRequest,
        fallbackFolders: [ConversationFolder]
    ) {
        guard AppSettings.shared.isPaired, let baseURL = AppSettings.shared.serverURL else { return }
        let epoch = GatewayRuntimeState.shared.epoch
        let cacheKey = Self.currentCacheKey()
        let prevTask = lastSyncTask
        isSyncing = true
        lastSyncTask = Task { [weak self] in
            if let prevTask {
                await prevTask.value
            }
            guard let self, !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
            defer {
                if !Task.isCancelled {
                    self.isSyncing = false
                }
            }
            await self.performAtomicMutation(
                mutation,
                fallbackFolders: fallbackFolders,
                baseURL: baseURL,
                epoch: epoch,
                cacheKey: cacheKey
            )
        }
    }

    private func performAtomicMutation(
        _ mutation: ConversationFolderMutationRequest,
        fallbackFolders: [ConversationFolder],
        baseURL: URL,
        epoch: UInt64,
        cacheKey: String
    ) async {
        do {
            let resp = try await APIClient.shared.mutateConversationFolders(mutation, baseURL: baseURL)
            guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
            self.lastRefreshAt = Date()
            self.applyServerResponse(resp, cacheKey: cacheKey)
        } catch ConversationFolderSyncError.revisionConflict(let current) {
            guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
            // Server has newer edits from another device: apply server state first, then replay this atomic op once!
            self.applyServerResponse(current, cacheKey: cacheKey)
            let retried = ConversationFolderMutationRequest(
                action: mutation.action,
                folderId: mutation.folderId,
                conversationId: mutation.conversationId,
                conversationIds: mutation.conversationIds,
                folder: mutation.folder,
                folderIds: mutation.folderIds,
                expectedRevision: current.resolvedRevision > 0 ? current.resolvedRevision : nil
            )
            do {
                let resp2 = try await APIClient.shared.mutateConversationFolders(retried, baseURL: baseURL)
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                self.lastRefreshAt = Date()
                self.applyServerResponse(resp2, cacheKey: cacheKey)
            } catch {
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                self.syncError = error.localizedDescription
            }
        } catch ConversationFolderSyncError.methodNotSupported {
            // Older gateway without PATCH /gateway/folders: gracefully fall back to full PUT.
            guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
            do {
                let resp = try await APIClient.shared.saveConversationFolders(
                    Self.strippingLocalDrafts(fallbackFolders),
                    expectedRevision: nil,
                    baseURL: baseURL
                )
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                self.lastRefreshAt = Date()
                self.applyServerResponse(resp, cacheKey: cacheKey)
            } catch {
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                if case APIError.serverError(let code, _) = error, code == 404 {
                    return
                }
                self.syncError = error.localizedDescription
            }
        } catch ConversationFolderSyncError.folderNotFound {
            // Folder was deleted on another device: pull authoritative server state.
            guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
            await self.refresh(force: true)
        } catch {
            guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
            self.syncError = error.localizedDescription
        }
    }

    public func applyAndSync(_ raw: [ConversationFolder]) {
        let dedup = Self.sanitizeList(raw)
        let cacheKey = Self.currentCacheKey()
        self.folders = dedup
        Self.saveCache(dedup, revision: revision, for: cacheKey)
        self.syncError = nil

        guard AppSettings.shared.isPaired, let baseURL = AppSettings.shared.serverURL else { return }
        let epoch = GatewayRuntimeState.shared.epoch
        let payload = Self.strippingLocalDrafts(dedup)
        let expectedRev = revision > 0 ? revision : nil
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
                let resp = try await APIClient.shared.saveConversationFolders(
                    payload,
                    expectedRevision: expectedRev,
                    baseURL: baseURL
                )
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                self.lastRefreshAt = Date()
                self.applyServerResponse(resp, cacheKey: cacheKey)
            } catch ConversationFolderSyncError.revisionConflict(let current) {
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                self.lastRefreshAt = Date()
                self.applyServerResponse(current, cacheKey: cacheKey)
                self.syncError = ConversationFolderSyncError.revisionConflict(current: current).errorDescription
            } catch {
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                if case APIError.serverError(let code, _) = error, code == 404 {
                    return
                }
                self.syncError = error.localizedDescription
            }
        }
    }
}

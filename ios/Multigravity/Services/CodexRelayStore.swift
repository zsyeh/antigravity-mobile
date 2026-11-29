import Foundation
import Observation

/// 本机 Codex 对话接力仓库：读取 `~/.codex` 会话列表与完整对话内容，并一键接力为本机 Antigravity 会话。
@MainActor
@Observable
public final class CodexRelayStore {
    public static let shared = CodexRelayStore()

    public private(set) var available: Bool = true
    public private(set) var sessions: [CodexRelaySessionSummary] = []
    public private(set) var relayedCascadeIds: Set<String> = []
    public private(set) var isLoading: Bool = false
    public var errorMessage: String? = nil

    private var lastFetchAt: Date = .distantPast
    private var inFlightRefreshTask: Task<Void, Never>? = nil

    private struct LocalCache: Codable {
        let available: Bool
        let sessions: [CodexRelaySessionSummary]
        let relayedCascadeIds: [String]
    }

    private init() {
        loadFromCache()
    }

    private static func currentCacheKey() -> String {
        if AppSettings.shared.isDemoMode {
            return "mgy_codex_relay_v1.demo"
        }
        if let profileId = GatewayProfileStore.shared.activeProfileId, !profileId.isEmpty {
            return "mgy_codex_relay_v1.\(profileId)"
        }
        return "mgy_codex_relay_v1.default"
    }

    private func loadFromCache() {
        let key = Self.currentCacheKey()
        guard let data = UserDefaults.standard.data(forKey: key),
              let cached = try? JSONDecoder().decode(LocalCache.self, from: data) else {
            self.available = true
            self.sessions = []
            self.relayedCascadeIds = []
            return
        }
        self.available = cached.available
        self.sessions = cached.sessions
        self.relayedCascadeIds = Set(cached.relayedCascadeIds)
    }

    private func saveToCache(for key: String) {
        let payload = LocalCache(
            available: available,
            sessions: sessions,
            relayedCascadeIds: Array(relayedCascadeIds).sorted()
        )
        if let data = try? JSONEncoder().encode(payload) {
            UserDefaults.standard.set(data, forKey: key)
        }
    }

    public func reloadForActiveGateway() {
        inFlightRefreshTask?.cancel()
        inFlightRefreshTask = nil
        lastFetchAt = .distantPast
        errorMessage = nil
        isLoading = false
        loadFromCache()
    }

    public func clearForUnpaired() {
        inFlightRefreshTask?.cancel()
        inFlightRefreshTask = nil
        lastFetchAt = .distantPast
        errorMessage = nil
        isLoading = false
        available = true
        sessions = []
        relayedCascadeIds = []
    }

    public var shouldShowTab: Bool {
        available || !sessions.isEmpty || !relayedCascadeIds.isEmpty
    }

    public var unrelayedSessionCount: Int {
        sessions.filter { !$0.isRelayed }.count
    }

    public func isRelayedCascade(_ cascadeId: String) -> Bool {
        relayedCascadeIds.contains(cascadeId)
    }

    public func refresh(force: Bool = false) async {
        guard AppSettings.shared.isPaired, let baseURL = AppSettings.shared.serverURL else { return }
        if !force && !sessions.isEmpty && Date().timeIntervalSince(lastFetchAt) < 12 {
            return
        }
        // Single-flight guard: coalesce concurrent refresh callers onto the active request.
        if let existing = inFlightRefreshTask {
            await existing.value
            if !force { return }
        }

        let epoch = GatewayRuntimeState.shared.epoch
        let cacheKey = Self.currentCacheKey()
        let task = Task { @MainActor [weak self] in
            guard let self else { return }
            if self.sessions.isEmpty {
                self.isLoading = true
            }
            self.errorMessage = nil
            defer { self.isLoading = false }

            do {
                let resp = try await APIClient.shared.fetchCodexRelaySessions(baseURL: baseURL)
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                self.available = resp.available
                self.sessions = resp.sessions
                var relayed = Set(resp.relayedCascadeIds ?? [])
                for s in resp.sessions {
                    if let cid = s.relayedCascadeId, !cid.isEmpty {
                        relayed.insert(cid)
                    }
                    for cid in (s.relayedCascadeIds ?? []) where !cid.isEmpty {
                        relayed.insert(cid)
                    }
                }
                self.relayedCascadeIds = relayed
                self.lastFetchAt = Date()
                self.saveToCache(for: cacheKey)
            } catch {
                guard !Task.isCancelled, GatewayRuntimeState.shared.epoch == epoch else { return }
                if case APIError.serverError(let code, _) = error, code == 404 {
                    self.available = false
                }
                if self.sessions.isEmpty {
                    self.errorMessage = error.localizedDescription
                }
            }
        }
        inFlightRefreshTask = task
        await task.value
        if inFlightRefreshTask == task {
            inFlightRefreshTask = nil
        }
    }

    public func fetchDetail(sessionId: String, limit: Int = 150) async throws -> CodexRelaySessionDetailResponse {
        guard let baseURL = AppSettings.shared.serverURL else {
            throw APIError.invalidURL
        }
        return try await APIClient.shared.fetchCodexRelaySessionDetail(sessionId: sessionId, limit: limit, baseURL: baseURL)
    }

    public func continueLocally(
        sessionId: String,
        prompt: String,
        workspaceUri: String?,
        model: String? = nil,
        clientMessageId: String = UUID().uuidString
    ) async throws -> CodexRelayContinueResponse {
        guard let baseURL = AppSettings.shared.serverURL else {
            throw APIError.invalidURL
        }
        let resp = try await APIClient.shared.continueCodexRelaySession(
            sessionId: sessionId,
            prompt: prompt,
            workspaceUri: workspaceUri,
            model: model,
            clientMessageId: clientMessageId,
            baseURL: baseURL
        )
        if let cid = resp.cascadeId, !cid.isEmpty {
            relayedCascadeIds.insert(cid)
            saveToCache(for: Self.currentCacheKey())
        }
        return resp
    }
}

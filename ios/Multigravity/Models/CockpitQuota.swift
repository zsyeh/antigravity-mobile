import Foundation

public struct CockpitQuotaResponse: Codable, Sendable {
    public let currentAccount: CockpitAccountQuota?
    public let accounts: [CockpitAccountQuota]
    public let updatedAt: Int64
    /// "cockpit" or "live"; nil from older gateways.
    public let source: String?
    /// nil from older gateways (treated as installed).
    public let cockpitInstalled: Bool?
    public let cockpitHint: String?
    
    /// 网关未配置 Cockpit 时为 true,此时只有当前账号的实时额度。
    public var needsCockpitInstall: Bool { cockpitInstalled == false }
    
    enum CodingKeys: String, CodingKey {
        case currentAccount = "current_account"
        case accounts
        case updatedAt = "updated_at"
        case source
        case cockpitInstalled = "cockpit_installed"
        case cockpitHint = "cockpit_hint"
    }
}

public enum QuotaBucketKind: String, CaseIterable, Codable, Sendable {
    case auto = "auto"
    case gemini5h = "gemini_5h"
    case geminiWeekly = "gemini_weekly"
    case claude5h = "claude_5h"
    case claudeWeekly = "claude_weekly"

    public var displayTitle: String {
        switch self {
        case .auto: return String(localized: "自动最紧")
        case .gemini5h: return "Gemini · 5h"
        case .geminiWeekly: return "Gemini · Weekly"
        case .claude5h: return "Claude · 5h"
        case .claudeWeekly: return "Claude · Weekly"
        }
    }
}

public struct CockpitAccountQuota: Codable, Identifiable, Sendable {
    public let id: String
    public let email: String
    public let name: String
    public let subscriptionTier: String?
    public let isCurrent: Bool
    public let claude5h: CockpitQuotaBucket?
    public let claudeWeekly: CockpitQuotaBucket?
    public let gemini5h: CockpitQuotaBucket?
    public let geminiWeekly: CockpitQuotaBucket?
    public let gemini4Argon: CockpitQuotaBucket?
    public let updatedAt: Int64
    
    enum CodingKeys: String, CodingKey {
        case id, email, name
        case subscriptionTier = "subscription_tier"
        case isCurrent = "is_current"
        case claude5h = "claude_5h"
        case claudeWeekly = "claude_weekly"
        case gemini5h = "gemini_5h"
        case geminiWeekly = "gemini_weekly"
        case gemini4Argon = "gemini_4_argon"
        case updatedAt = "updated_at"
    }
    
    public var displayName: String {
        if !name.isEmpty {
            return "\(name) (\(email))"
        }
        return email
    }

    public var isFreeTier: Bool {
        subscriptionTier?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() == "FREE" ||
            (gemini5h == nil && claude5h == nil)
    }

    public func bucket(for kind: QuotaBucketKind) -> CockpitQuotaBucket? {
        switch kind {
        case .auto: return nil
        case .gemini5h: return gemini5h
        case .geminiWeekly: return geminiWeekly
        case .claude5h: return claude5h
        case .claudeWeekly: return claudeWeekly
        }
    }

    /// Resolves the effective quota kind and bucket to display on the home quota bar,
    /// falling back gracefully when the preferred bucket is unavailable (e.g. FREE accounts).
    /// When `preferred == .auto`, automatically selects the tightest (lowest remaining %) bucket.
    public func resolvedQuotaDisplay(preferred: QuotaBucketKind) -> (kind: QuotaBucketKind, bucket: CockpitQuotaBucket)? {
        let candidatesOrder: [QuotaBucketKind] = isFreeTier
            ? [.geminiWeekly, .claudeWeekly]
            : [.gemini5h, .geminiWeekly, .claude5h, .claudeWeekly]
        if preferred == .auto {
            var tightest: (kind: QuotaBucketKind, bucket: CockpitQuotaBucket)?
            for kind in candidatesOrder {
                guard let b = bucket(for: kind) else { continue }
                if let cur = tightest {
                    if b.remainingPercent < cur.bucket.remainingPercent {
                        tightest = (kind, b)
                    }
                } else {
                    tightest = (kind, b)
                }
            }
            return tightest
        }
        if let selected = bucket(for: preferred) {
            return (preferred, selected)
        }
        for kind in candidatesOrder {
            if let fallback = bucket(for: kind) {
                return (kind, fallback)
            }
        }
        return nil
    }
}

public struct CockpitQuotaBucket: Codable, Sendable {
    public let remainingFraction: Double
    public let remainingPercent: Double
    public let resetTime: String?
    public let resetFriendly: String?
    public let estCycleUsedTokens: Int64?
    public let estRemainingTokens: Int64?
    public let estTotalTokens: Int64?
    public let estReliable: Bool?
    
    enum CodingKeys: String, CodingKey {
        case remainingFraction = "remaining_fraction"
        case remainingPercent = "remaining_percent"
        case resetTime = "reset_time"
        case resetFriendly = "reset_friendly"
        case estCycleUsedTokens = "est_cycle_used_tokens"
        case estRemainingTokens = "est_remaining_tokens"
        case estTotalTokens = "est_total_tokens"
        case estReliable = "est_reliable"
    }

    public func calculateWeeklyPace(totalWindowHours: Double = 168.0) -> WeeklyPaceInfo? {
        guard let rt = resetTime?.trimmingCharacters(in: .whitespacesAndNewlines), !rt.isEmpty else { return nil }
        let cleanRt = rt.components(separatedBy: ".").first ?? rt
        let isoFmt = ISO8601DateFormatter()
        isoFmt.formatOptions = [.withFullDate, .withTime, .withColonSeparatorInTime]
        if let date = isoFmt.date(from: cleanRt) ?? isoFmt.date(from: cleanRt + "Z") {
            return evaluatePace(date: date, totalWindowHours: totalWindowHours)
        }
        let df = DateFormatter()
        df.locale = Locale(identifier: "en_US_POSIX")
        df.timeZone = TimeZone(secondsFromGMT: 0)
        df.dateFormat = "yyyy-MM-dd'T'HH:mm:ss"
        if let fallbackDate = df.date(from: cleanRt) {
            return evaluatePace(date: fallbackDate, totalWindowHours: totalWindowHours)
        }
        return nil
    }

    public func calculatePaceForTitle(_ title: String, tier: String? = nil) -> WeeklyPaceInfo? {
        let lower = title.lowercased()
        let hours: Double
        if lower.contains("carbon") {
            hours = 168.0
        } else if lower.contains("argon") {
            let isUltra = tier?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased().contains("ULTRA") == true
            hours = isUltra ? 5.0 : 168.0
        } else if lower.contains("5h") {
            hours = 5.0
        } else if lower.contains("weekly") {
            hours = 168.0
        } else {
            hours = 168.0
        }
        return calculateWeeklyPace(totalWindowHours: hours)
    }

    private func evaluatePace(date: Date, totalWindowHours: Double) -> WeeklyPaceInfo? {
        let remainingSeconds = date.timeIntervalSinceNow
        guard remainingSeconds > 0 else { return nil }
        let totalSeconds = totalWindowHours * 3600.0
        let expectedRemaining = min(100.0, max(0.0, (remainingSeconds / totalSeconds) * 100.0))
        let actualRemaining = min(100.0, max(0.0, remainingPercent))
        let used = min(100.0, max(0.0, 100.0 - actualRemaining))
        let expectedUsed = min(100.0, max(0.0, 100.0 - expectedRemaining))
        let delta = actualRemaining - expectedRemaining
        let isOver = delta < -1.0

        let deltaAbsStr = String(format: "%.1f%%", abs(delta))
        let status: String
        if isOver {
            status = String(localized: "消耗偏快 (-\(deltaAbsStr))")
        } else if abs(delta) <= 1.0 {
            status = String(localized: "匀速正常 (±\(deltaAbsStr))")
        } else {
            status = String(localized: "节奏充裕 (+\(deltaAbsStr))")
        }

        return WeeklyPaceInfo(
            actualRemainingPercent: actualRemaining,
            expectedRemainingPercent: expectedRemaining,
            usedPercent: used,
            expectedUsedPercent: expectedUsed,
            paceDeltaPercent: delta,
            isOverPacing: isOver,
            statusText: status,
            windowHours: totalWindowHours,
            resetCountdownDisplay: resetFriendly ?? String(localized: "计算中")
        )
    }
}

public struct WeeklyPaceInfo: Sendable {
    public let actualRemainingPercent: Double
    public let expectedRemainingPercent: Double
    public let usedPercent: Double
    public let expectedUsedPercent: Double
    public let paceDeltaPercent: Double
    public let isOverPacing: Bool
    public let statusText: String
    public let windowHours: Double
    public let resetCountdownDisplay: String
    
    public var windowLabel: String {
        windowHours <= 5.0 ? String(localized: "5小时") : String(localized: "7天")
    }
}

public struct ModelTokenBreakdown: Codable, Identifiable, Sendable, Equatable {
    public var id: String { model }
    public let model: String
    public let total: Int64
    public let input: Int64
    public let output: Int64
    public let cacheRead: Int64
    public let thinking: Int64
    public let steps: Int
    public let costUsd: Double
    public let medianTps: Double?
    public let medianTtftSec: Double?
    public let speedSamples: Int?

    public init(
        model: String,
        total: Int64,
        input: Int64 = 0,
        output: Int64 = 0,
        cacheRead: Int64 = 0,
        thinking: Int64 = 0,
        steps: Int = 0,
        costUsd: Double = 0,
        medianTps: Double? = nil,
        medianTtftSec: Double? = nil,
        speedSamples: Int? = nil
    ) {
        self.model = model
        self.total = total
        self.input = input
        self.output = output
        self.cacheRead = cacheRead
        self.thinking = thinking
        self.steps = steps
        self.costUsd = costUsd
        self.medianTps = medianTps
        self.medianTtftSec = medianTtftSec
        self.speedSamples = speedSamples
    }

    enum CodingKeys: String, CodingKey {
        case model, total, input, output, thinking, steps
        case cacheRead = "cache_read"
        case costUsd = "cost_usd"
        case medianTps = "median_tps"
        case medianTtftSec = "median_ttft_sec"
        case speedSamples = "speed_samples"
    }
}

public struct DailyTokenRecord: Codable, Identifiable, Sendable, Equatable {
    public var id: String { date }
    public let date: String
    public let total: Int64
    public let input: Int64
    public let output: Int64
    public let cacheRead: Int64
    public let thinking: Int64
    public let steps: Int
    public let costUsd: Double
    public let models: [String: Int64]
    public let modelDetails: [String: ModelTokenBreakdown]?

    public init(
        date: String,
        total: Int64,
        input: Int64,
        output: Int64,
        cacheRead: Int64,
        thinking: Int64,
        steps: Int,
        costUsd: Double,
        models: [String: Int64],
        modelDetails: [String: ModelTokenBreakdown]? = nil
    ) {
        self.date = date
        self.total = total
        self.input = input
        self.output = output
        self.cacheRead = cacheRead
        self.thinking = thinking
        self.steps = steps
        self.costUsd = costUsd
        self.models = models
        self.modelDetails = modelDetails
    }

    enum CodingKeys: String, CodingKey {
        case date, total, input, output, thinking, steps, models
        case cacheRead = "cache_read"
        case costUsd = "cost_usd"
        case modelDetails = "model_details"
    }
}

public struct TokenHistorySummary: Codable, Sendable, Equatable {
    public let totalTokens: Int64
    public let todayTokens: Int64
    public let last7dTokens: Int64
    public let thisMonthTokens: Int64?
    public let thisMonthCostUsd: Double?
    public let desktopTokens: Int64
    public let cliTokens: Int64
    public let estimatedCostUsd: Double
    public let estimatedCostCny: Double
    public let planTier: String?
    public let planMonthlyUsd: Double?
    public let monthlyRoiMultiple: Double?
    public let activeDays: Int
    public let totalSteps: Int

    public init(
        totalTokens: Int64,
        todayTokens: Int64,
        last7dTokens: Int64,
        desktopTokens: Int64,
        cliTokens: Int64,
        estimatedCostUsd: Double,
        estimatedCostCny: Double,
        activeDays: Int,
        totalSteps: Int,
        thisMonthTokens: Int64? = nil,
        thisMonthCostUsd: Double? = nil,
        planTier: String? = nil,
        planMonthlyUsd: Double? = nil,
        monthlyRoiMultiple: Double? = nil
    ) {
        self.totalTokens = totalTokens
        self.todayTokens = todayTokens
        self.last7dTokens = last7dTokens
        self.thisMonthTokens = thisMonthTokens
        self.thisMonthCostUsd = thisMonthCostUsd
        self.desktopTokens = desktopTokens
        self.cliTokens = cliTokens
        self.estimatedCostUsd = estimatedCostUsd
        self.estimatedCostCny = estimatedCostCny
        self.planTier = planTier
        self.planMonthlyUsd = planMonthlyUsd
        self.monthlyRoiMultiple = monthlyRoiMultiple
        self.activeDays = activeDays
        self.totalSteps = totalSteps
    }

    enum CodingKeys: String, CodingKey {
        case totalTokens = "total_tokens"
        case todayTokens = "today_tokens"
        case last7dTokens = "last_7d_tokens"
        case thisMonthTokens = "this_month_tokens"
        case thisMonthCostUsd = "this_month_cost_usd"
        case desktopTokens = "desktop_tokens"
        case cliTokens = "cli_tokens"
        case estimatedCostUsd = "estimated_cost_usd"
        case estimatedCostCny = "estimated_cost_cny"
        case planTier = "plan_tier"
        case planMonthlyUsd = "plan_monthly_usd"
        case monthlyRoiMultiple = "monthly_roi_multiple"
        case activeDays = "active_days"
        case totalSteps = "total_steps"
    }
}

public struct AutoSwitchConfig: Codable, Sendable, Equatable {
    public var enabled: Bool
    public var targetBucket: String
    public var thresholdPercent: Double
    public var waitUntilIdle: Bool
    public var strategy: String
    public var candidates: [String]
    public var debounceSec: Int
    public var cooldownSec: Int

    enum CodingKeys: String, CodingKey {
        case enabled, strategy, candidates
        case targetBucket = "target_bucket"
        case thresholdPercent = "threshold_percent"
        case waitUntilIdle = "wait_until_idle"
        case debounceSec = "debounce_sec"
        case cooldownSec = "cooldown_sec"
    }
}

public struct AutoSwitchStatus: Codable, Sendable, Equatable {
    public let state: String
    public let reason: String?
    public let lastCheckAt: Int64?
    public let lastSwitchAt: Int64?
    public let lastFromEmail: String?
    public let lastToEmail: String?
    public let lastToRemainingPct: Double?
    public let lastSwitchNoticeId: String?

    enum CodingKeys: String, CodingKey {
        case state, reason
        case lastCheckAt = "last_check_at"
        case lastSwitchAt = "last_switch_at"
        case lastFromEmail = "last_from_email"
        case lastToEmail = "last_to_email"
        case lastToRemainingPct = "last_to_remaining_pct"
        case lastSwitchNoticeId = "last_switch_notice_id"
    }
}

public struct AutoSwitchResponse: Codable, Sendable, Equatable {
    public let config: AutoSwitchConfig
    public let status: AutoSwitchStatus
    public let cockpitInstalled: Bool

    enum CodingKeys: String, CodingKey {
        case config, status
        case cockpitInstalled = "cockpit_installed"
    }
}

public struct TokenHistoryResponse: Codable, Sendable, Equatable {
    public let updatedAt: Int64
    public let summary: TokenHistorySummary
    public let dailyMatrix: [DailyTokenRecord]
    public let modelSummary: [ModelTokenBreakdown]?

    public init(
        updatedAt: Int64,
        summary: TokenHistorySummary,
        dailyMatrix: [DailyTokenRecord],
        modelSummary: [ModelTokenBreakdown]? = nil
    ) {
        self.updatedAt = updatedAt
        self.summary = summary
        self.dailyMatrix = dailyMatrix
        self.modelSummary = modelSummary
    }

    /// 后端下发毫秒级 Unix 时间戳；兼容秒级历史结构并转为本地可格式化 Date
    public var updatedAtDate: Date {
        let seconds = updatedAt >= 10_000_000_000 ? Double(updatedAt) / 1000.0 : Double(updatedAt)
        return Date(timeIntervalSince1970: seconds)
    }

    /// 返回按总 Token 降序的全量模型明细（兼容旧网关未下发 model_summary 的情况）
    public var resolvedModelSummary: [ModelTokenBreakdown] {
        if let list = modelSummary, !list.isEmpty {
            return list.sorted { lhs, rhs in
                if lhs.total != rhs.total { return lhs.total > rhs.total }
                return lhs.model < rhs.model
            }
        }
        var totals: [String: Int64] = [:]
        for rec in dailyMatrix {
            for (m, cnt) in rec.models where cnt > 0 {
                totals[m, default: 0] += cnt
            }
        }
        return totals.sorted { lhs, rhs in
            if lhs.value != rhs.value { return lhs.value > rhs.value }
            return lhs.key < rhs.key
        }.map { ModelTokenBreakdown(model: $0.key, total: $0.value) }
    }

    enum CodingKeys: String, CodingKey {
        case summary
        case updatedAt = "updated_at"
        case dailyMatrix = "daily_matrix"
        case modelSummary = "model_summary"
    }
}

public struct ContextBreakdownCategory: Codable, Sendable, Equatable, Identifiable {
    public var id: String { key }
    public let key: String
    public let tokens: Int64
    public let percent: Double
}

public struct ContextTopConsumer: Codable, Sendable, Equatable, Identifiable {
    public var id: String { "\(stepIndex)-\(kind)-\(tokens)" }
    public let stepIndex: Int
    public let messageId: String?
    public let kind: String
    public let label: String
    public let tokens: Int64
}

public struct ContextBreakdownSummary: Codable, Sendable, Equatable {
    public let categories: [ContextBreakdownCategory]?
    public let topConsumers: [ContextTopConsumer]?
}

public struct ContextMeterItem: Codable, Sendable, Equatable {
    public let usedTokens: Int64
    public let maxTokens: Int64
    public let percentage: Double
    public let inputTokens: Int64?
    public let outputTokens: Int64?
    public let cacheReadTokens: Int64?
    public let thinkingTokens: Int64?
    public let timeToFirstTokenSec: Double?
    public let streamingDurationSec: Double?
    public let tokensPerSecond: Double?
    public let isOverflow: Bool?
    public let errorKind: String?
    public let cacheHitRate: Double?
    public let cacheMissStreak: Int?
    public let cacheMissTokens: Int64?
    public let cacheStatus: String?
    public let lastActivityAt: String?
    public let sessionSteps: Int?
    public let sessionInputTokens: Int64?
    public let sessionOutputTokens: Int64?
    public let sessionCacheReadTokens: Int64?
    public let sessionThinkingTokens: Int64?
    public let sessionTotalTokens: Int64?
    public let sessionCacheHitRate: Double?
    public let sessionCostUsd: Double?
    public let compacted: Bool?
    public let checkpointCount: Int?
    public let lastCheckpointStep: Int?
    public let breakdown: ContextBreakdownSummary?

    public init(
        usedTokens: Int64,
        maxTokens: Int64,
        percentage: Double,
        inputTokens: Int64? = nil,
        outputTokens: Int64? = nil,
        cacheReadTokens: Int64? = nil,
        thinkingTokens: Int64? = nil,
        timeToFirstTokenSec: Double? = nil,
        streamingDurationSec: Double? = nil,
        tokensPerSecond: Double? = nil,
        isOverflow: Bool? = nil,
        errorKind: String? = nil,
        cacheHitRate: Double? = nil,
        cacheMissStreak: Int? = nil,
        cacheMissTokens: Int64? = nil,
        cacheStatus: String? = nil,
        lastActivityAt: String? = nil,
        sessionSteps: Int? = nil,
        sessionInputTokens: Int64? = nil,
        sessionOutputTokens: Int64? = nil,
        sessionCacheReadTokens: Int64? = nil,
        sessionThinkingTokens: Int64? = nil,
        sessionTotalTokens: Int64? = nil,
        sessionCacheHitRate: Double? = nil,
        sessionCostUsd: Double? = nil,
        compacted: Bool? = nil,
        checkpointCount: Int? = nil,
        lastCheckpointStep: Int? = nil,
        breakdown: ContextBreakdownSummary? = nil
    ) {
        self.usedTokens = usedTokens
        self.maxTokens = maxTokens
        self.percentage = percentage
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.cacheReadTokens = cacheReadTokens
        self.thinkingTokens = thinkingTokens
        self.timeToFirstTokenSec = timeToFirstTokenSec
        self.streamingDurationSec = streamingDurationSec
        self.tokensPerSecond = tokensPerSecond
        self.isOverflow = isOverflow
        self.errorKind = errorKind
        self.cacheHitRate = cacheHitRate
        self.cacheMissStreak = cacheMissStreak
        self.cacheMissTokens = cacheMissTokens
        self.cacheStatus = cacheStatus
        self.lastActivityAt = lastActivityAt
        self.sessionSteps = sessionSteps
        self.sessionInputTokens = sessionInputTokens
        self.sessionOutputTokens = sessionOutputTokens
        self.sessionCacheReadTokens = sessionCacheReadTokens
        self.sessionThinkingTokens = sessionThinkingTokens
        self.sessionTotalTokens = sessionTotalTokens
        self.sessionCacheHitRate = sessionCacheHitRate
        self.sessionCostUsd = sessionCostUsd
        self.compacted = compacted
        self.checkpointCount = checkpointCount
        self.lastCheckpointStep = lastCheckpointStep
        self.breakdown = breakdown
    }

    public var hasSessionTotals: Bool {
        (sessionSteps ?? 0) > 0 ||
            (sessionInputTokens ?? 0) + (sessionOutputTokens ?? 0) + (sessionCacheReadTokens ?? 0) + (sessionThinkingTokens ?? 0) > 0
    }

    public var effectiveSessionCacheHitRate: Double? {
        if let rate = sessionCacheHitRate {
            return min(max(rate, 0), 100)
        }
        let inp = max(sessionInputTokens ?? 0, 0)
        let cr = max(sessionCacheReadTokens ?? 0, 0)
        let total = inp + cr
        guard total > 0 else { return nil }
        return (Double(cr) / Double(total)) * 100.0
    }

    public var isNearCompactionCeiling: Bool {
        isOverflow == true || percentage >= 75
    }

    /// 兼容新旧网关：优先采用网关回传命中率，缺失时基于最近一步 input + cacheRead 本地计算。
    public var effectiveCacheHitRate: Double? {
        if let rate = cacheHitRate {
            return min(max(rate, 0), 100)
        }
        let inp = max(inputTokens ?? 0, 0)
        let cr = max(cacheReadTokens ?? 0, 0)
        let total = inp + cr
        guard total > 0 else { return nil }
        return (Double(cr) / Double(total)) * 100.0
    }

    public var isCacheMissStreak: Bool {
        cacheStatus == "miss_streak" || (cacheMissStreak ?? 0) >= 2
    }

    /// 仅当重上下文（>= 40K）、非运行中且无待审批、距最后活动已闲置 >= 15 分钟时返回闲置分钟数。
    public func staleIdleMinutes(
        isRunning: Bool,
        hasPendingInteraction: Bool,
        now: Date = Date()
    ) -> Int? {
        guard !isRunning, !hasPendingInteraction, usedTokens >= 40_000 else { return nil }
        guard let raw = lastActivityAt, !raw.isEmpty,
              let lastDate = Self.parseISO8601Date(raw) else { return nil }
        let minutes = Int(now.timeIntervalSince(lastDate) / 60.0)
        return minutes >= 15 ? minutes : nil
    }

    public func hasCacheWarning(
        isRunning: Bool,
        hasPendingInteraction: Bool,
        now: Date = Date()
    ) -> Bool {
        isCacheMissStreak || staleIdleMinutes(
            isRunning: isRunning,
            hasPendingInteraction: hasPendingInteraction,
            now: now
        ) != nil
    }

    private static func parseISO8601Date(_ raw: String) -> Date? {
        let withFrac = ISO8601DateFormatter()
        withFrac.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let d = withFrac.date(from: raw) { return d }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        return plain.date(from: raw)
    }
}

// MARK: - Cockpit Usage Analytics (Switches, Token vs Quota %, Quota Resets)

public enum CockpitAnalyticsRange: String, CaseIterable, Identifiable, Sendable {
    case today = "today"
    case sevenDays = "7d"
    case thirtyDays = "30d"
    case all = "all"

    public var id: String { rawValue }

    public var label: String {
        switch self {
        case .today: return String(localized: "今日")
        case .sevenDays: return String(localized: "7天")
        case .thirtyDays: return String(localized: "30天")
        case .all: return String(localized: "全部")
        }
    }
}

public struct AnalyticsSummary: Codable, Sendable, Equatable {
    public let totalTokens: Int64
    public let inputTokens: Int64
    public let outputTokens: Int64
    public let cacheReadTokens: Int64
    public let thinkingTokens: Int64
    public let totalSteps: Int
    public let totalCostUsd: Double
    public let totalQuotaPct: Double
    public let accountCount: Int
    public let activeDays: Int
    public let totalSwitches: Int
    public let totalResets: Int

    public static let empty = AnalyticsSummary()

    public init(
        totalTokens: Int64 = 0,
        inputTokens: Int64 = 0,
        outputTokens: Int64 = 0,
        cacheReadTokens: Int64 = 0,
        thinkingTokens: Int64 = 0,
        totalSteps: Int = 0,
        totalCostUsd: Double = 0,
        totalQuotaPct: Double = 0,
        accountCount: Int = 0,
        activeDays: Int = 0,
        totalSwitches: Int = 0,
        totalResets: Int = 0
    ) {
        self.totalTokens = totalTokens
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.cacheReadTokens = cacheReadTokens
        self.thinkingTokens = thinkingTokens
        self.totalSteps = totalSteps
        self.totalCostUsd = totalCostUsd
        self.totalQuotaPct = totalQuotaPct
        self.accountCount = accountCount
        self.activeDays = activeDays
        self.totalSwitches = totalSwitches
        self.totalResets = totalResets
    }

    public var cacheHitRate: Double? {
        let denom = max(Int64(0), inputTokens) + max(Int64(0), cacheReadTokens)
        guard denom > 0 else { return nil }
        return min(100.0, max(0.0, (Double(cacheReadTokens) / Double(denom)) * 100.0))
    }

    enum CodingKeys: String, CodingKey {
        case totalTokens = "total_tokens"
        case inputTokens = "input_tokens"
        case outputTokens = "output_tokens"
        case cacheReadTokens = "cache_read_tokens"
        case thinkingTokens = "thinking_tokens"
        case totalSteps = "total_steps"
        case totalCostUsd = "total_cost_usd"
        case totalQuotaPct = "total_quota_pct"
        case accountCount = "account_count"
        case activeDays = "active_days"
        case totalSwitches = "total_switches"
        case totalResets = "total_resets"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.totalTokens = try c.decodeIfPresent(Int64.self, forKey: .totalTokens) ?? 0
        self.inputTokens = try c.decodeIfPresent(Int64.self, forKey: .inputTokens) ?? 0
        self.outputTokens = try c.decodeIfPresent(Int64.self, forKey: .outputTokens) ?? 0
        self.cacheReadTokens = try c.decodeIfPresent(Int64.self, forKey: .cacheReadTokens) ?? 0
        self.thinkingTokens = try c.decodeIfPresent(Int64.self, forKey: .thinkingTokens) ?? 0
        self.totalSteps = try c.decodeIfPresent(Int.self, forKey: .totalSteps) ?? 0
        self.totalCostUsd = try c.decodeIfPresent(Double.self, forKey: .totalCostUsd) ?? 0
        self.totalQuotaPct = try c.decodeIfPresent(Double.self, forKey: .totalQuotaPct) ?? 0
        self.accountCount = try c.decodeIfPresent(Int.self, forKey: .accountCount) ?? 0
        self.activeDays = try c.decodeIfPresent(Int.self, forKey: .activeDays) ?? 0
        self.totalSwitches = try c.decodeIfPresent(Int.self, forKey: .totalSwitches) ?? 0
        self.totalResets = try c.decodeIfPresent(Int.self, forKey: .totalResets) ?? 0
    }
}

public struct AccountSwitchStats: Codable, Sendable, Equatable {
    public let totalCount: Int
    public let manualCount: Int
    public let autoCount: Int
    public let externalCount: Int
    public let rangeCount: Int
    public let lastSwitchAt: Int64?
    public let lastFromEmail: String?
    public let lastToEmail: String?

    public static let empty = AccountSwitchStats()

    public init(
        totalCount: Int = 0,
        manualCount: Int = 0,
        autoCount: Int = 0,
        externalCount: Int = 0,
        rangeCount: Int = 0,
        lastSwitchAt: Int64? = nil,
        lastFromEmail: String? = nil,
        lastToEmail: String? = nil
    ) {
        self.totalCount = totalCount
        self.manualCount = manualCount
        self.autoCount = autoCount
        self.externalCount = externalCount
        self.rangeCount = rangeCount
        self.lastSwitchAt = lastSwitchAt
        self.lastFromEmail = lastFromEmail
        self.lastToEmail = lastToEmail
    }

    enum CodingKeys: String, CodingKey {
        case totalCount = "total_count"
        case manualCount = "manual_count"
        case autoCount = "auto_count"
        case externalCount = "external_count"
        case rangeCount = "range_count"
        case lastSwitchAt = "last_switch_at"
        case lastFromEmail = "last_from_email"
        case lastToEmail = "last_to_email"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.totalCount = try c.decodeIfPresent(Int.self, forKey: .totalCount) ?? 0
        self.manualCount = try c.decodeIfPresent(Int.self, forKey: .manualCount) ?? 0
        self.autoCount = try c.decodeIfPresent(Int.self, forKey: .autoCount) ?? 0
        self.externalCount = try c.decodeIfPresent(Int.self, forKey: .externalCount) ?? 0
        self.rangeCount = try c.decodeIfPresent(Int.self, forKey: .rangeCount) ?? 0
        self.lastSwitchAt = try c.decodeIfPresent(Int64.self, forKey: .lastSwitchAt)
        self.lastFromEmail = try c.decodeIfPresent(String.self, forKey: .lastFromEmail)
        self.lastToEmail = try c.decodeIfPresent(String.self, forKey: .lastToEmail)
    }
}

public struct QuotaResetStats: Codable, Sendable, Equatable {
    public let totalCount: Int
    public let scheduledCount: Int
    public let bonusCount: Int
    public let reboundCount: Int
    public let rangeCount: Int
    public let lastResetAt: Int64?

    public static let empty = QuotaResetStats()

    public init(
        totalCount: Int = 0,
        scheduledCount: Int = 0,
        bonusCount: Int = 0,
        reboundCount: Int = 0,
        rangeCount: Int = 0,
        lastResetAt: Int64? = nil
    ) {
        self.totalCount = totalCount
        self.scheduledCount = scheduledCount
        self.bonusCount = bonusCount
        self.reboundCount = reboundCount
        self.rangeCount = rangeCount
        self.lastResetAt = lastResetAt
    }

    enum CodingKeys: String, CodingKey {
        case totalCount = "total_count"
        case scheduledCount = "scheduled_count"
        case bonusCount = "bonus_count"
        case reboundCount = "rebound_count"
        case rangeCount = "range_count"
        case lastResetAt = "last_reset_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.totalCount = try c.decodeIfPresent(Int.self, forKey: .totalCount) ?? 0
        self.scheduledCount = try c.decodeIfPresent(Int.self, forKey: .scheduledCount) ?? 0
        self.bonusCount = try c.decodeIfPresent(Int.self, forKey: .bonusCount) ?? 0
        self.reboundCount = try c.decodeIfPresent(Int.self, forKey: .reboundCount) ?? 0
        self.rangeCount = try c.decodeIfPresent(Int.self, forKey: .rangeCount) ?? 0
        self.lastResetAt = try c.decodeIfPresent(Int64.self, forKey: .lastResetAt)
    }
}

public struct AccountModelUsageStats: Codable, Sendable, Equatable, Identifiable {
    public var id: String { "\(pool ?? "")|\(model)" }
    public let model: String
    public let pool: String?
    public let totalTokens: Int64
    public let inputTokens: Int64
    public let outputTokens: Int64
    public let cacheReadTokens: Int64
    public let thinkingTokens: Int64
    public let steps: Int
    public let costUsd: Double

    public init(
        model: String,
        pool: String? = nil,
        totalTokens: Int64 = 0,
        inputTokens: Int64 = 0,
        outputTokens: Int64 = 0,
        cacheReadTokens: Int64 = 0,
        thinkingTokens: Int64 = 0,
        steps: Int = 0,
        costUsd: Double = 0
    ) {
        self.model = model
        self.pool = pool
        self.totalTokens = totalTokens
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.cacheReadTokens = cacheReadTokens
        self.thinkingTokens = thinkingTokens
        self.steps = steps
        self.costUsd = costUsd
    }

    enum CodingKeys: String, CodingKey {
        case model, pool, steps
        case totalTokens = "total_tokens"
        case inputTokens = "input_tokens"
        case outputTokens = "output_tokens"
        case cacheReadTokens = "cache_read_tokens"
        case thinkingTokens = "thinking_tokens"
        case costUsd = "cost_usd"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.model = try c.decodeIfPresent(String.self, forKey: .model) ?? "unknown"
        self.pool = try c.decodeIfPresent(String.self, forKey: .pool)
        self.totalTokens = try c.decodeIfPresent(Int64.self, forKey: .totalTokens) ?? 0
        self.inputTokens = try c.decodeIfPresent(Int64.self, forKey: .inputTokens) ?? 0
        self.outputTokens = try c.decodeIfPresent(Int64.self, forKey: .outputTokens) ?? 0
        self.cacheReadTokens = try c.decodeIfPresent(Int64.self, forKey: .cacheReadTokens) ?? 0
        self.thinkingTokens = try c.decodeIfPresent(Int64.self, forKey: .thinkingTokens) ?? 0
        self.steps = try c.decodeIfPresent(Int.self, forKey: .steps) ?? 0
        self.costUsd = try c.decodeIfPresent(Double.self, forKey: .costUsd) ?? 0
    }
}

public struct BucketQuotaUsageStats: Codable, Sendable, Equatable, Identifiable {
    public var id: String { bucket }
    public let bucket: String
    public let pool: String?
    public let quotaPctConsumed: Double
    public let tokensConsumed: Int64
    public let inputTokens: Int64
    public let outputTokens: Int64
    public let cacheReadTokens: Int64
    public let thinkingTokens: Int64
    public let steps: Int
    public let tokensPer1Pct: Int64?
    public let calibratedTotalTokens: Int64?
    public let resetCount: Int

    public init(
        bucket: String,
        pool: String? = nil,
        quotaPctConsumed: Double = 0,
        tokensConsumed: Int64 = 0,
        inputTokens: Int64 = 0,
        outputTokens: Int64 = 0,
        cacheReadTokens: Int64 = 0,
        thinkingTokens: Int64 = 0,
        steps: Int = 0,
        tokensPer1Pct: Int64? = nil,
        calibratedTotalTokens: Int64? = nil,
        resetCount: Int = 0
    ) {
        self.bucket = bucket
        self.pool = pool
        self.quotaPctConsumed = quotaPctConsumed
        self.tokensConsumed = tokensConsumed
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.cacheReadTokens = cacheReadTokens
        self.thinkingTokens = thinkingTokens
        self.steps = steps
        self.tokensPer1Pct = tokensPer1Pct
        self.calibratedTotalTokens = calibratedTotalTokens
        self.resetCount = resetCount
    }

    public var displayLabel: String {
        Self.displayLabel(for: bucket)
    }

    public static func displayLabel(for rawBucket: String) -> String {
        switch rawBucket {
        case "gemini_5h": return "Gemini 5h"
        case "gemini_weekly": return String(localized: "Gemini 周额度")
        case "claude_5h": return "Claude 5h"
        case "claude_weekly": return String(localized: "Claude 周额度")
        case "gemini_4_argon": return "Argon"
        default: return rawBucket
        }
    }

    public var effectiveTokensPer1Pct: Int64? {
        if let v = tokensPer1Pct, v > 0 { return v }
        if quotaPctConsumed >= 0.05 && tokensConsumed > 0 {
            return Int64((Double(tokensConsumed) / quotaPctConsumed).rounded())
        }
        return nil
    }

    public static let canonicalOrder: [String] = [
        "gemini_5h",
        "gemini_weekly",
        "claude_5h",
        "claude_weekly",
        "gemini_4_argon"
    ]

    public var canonicalSortIndex: Int {
        Self.canonicalOrder.firstIndex(of: bucket) ?? Self.canonicalOrder.count
    }

    enum CodingKeys: String, CodingKey {
        case bucket, pool, steps
        case quotaPctConsumed = "quota_pct_consumed"
        case tokensConsumed = "tokens_consumed"
        case inputTokens = "input_tokens"
        case outputTokens = "output_tokens"
        case cacheReadTokens = "cache_read_tokens"
        case thinkingTokens = "thinking_tokens"
        case tokensPer1Pct = "tokens_per_1pct"
        case calibratedTotalTokens = "calibrated_total_tokens"
        case resetCount = "reset_count"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.bucket = try c.decodeIfPresent(String.self, forKey: .bucket) ?? "unknown"
        self.pool = try c.decodeIfPresent(String.self, forKey: .pool)
        self.quotaPctConsumed = try c.decodeIfPresent(Double.self, forKey: .quotaPctConsumed) ?? 0
        self.tokensConsumed = try c.decodeIfPresent(Int64.self, forKey: .tokensConsumed) ?? 0
        self.inputTokens = try c.decodeIfPresent(Int64.self, forKey: .inputTokens) ?? 0
        self.outputTokens = try c.decodeIfPresent(Int64.self, forKey: .outputTokens) ?? 0
        self.cacheReadTokens = try c.decodeIfPresent(Int64.self, forKey: .cacheReadTokens) ?? 0
        self.thinkingTokens = try c.decodeIfPresent(Int64.self, forKey: .thinkingTokens) ?? 0
        self.steps = try c.decodeIfPresent(Int.self, forKey: .steps) ?? 0
        self.tokensPer1Pct = try c.decodeIfPresent(Int64.self, forKey: .tokensPer1Pct)
        self.calibratedTotalTokens = try c.decodeIfPresent(Int64.self, forKey: .calibratedTotalTokens)
        self.resetCount = try c.decodeIfPresent(Int.self, forKey: .resetCount) ?? 0
    }
}

public struct AccountUsageSummary: Codable, Sendable, Equatable, Identifiable {
    public var id: String {
        if !accountKey.isEmpty { return accountKey }
        if let email = accountEmail, !email.isEmpty { return email }
        if let aid = accountId, !aid.isEmpty { return aid }
        return "unattributed"
    }
    public let accountKey: String
    public let accountId: String?
    public let accountEmail: String?
    public let totalTokens: Int64
    public let inputTokens: Int64
    public let outputTokens: Int64
    public let cacheReadTokens: Int64
    public let thinkingTokens: Int64
    public let steps: Int
    public let costUsd: Double
    public let totalQuotaPct: Double
    public let resetCount: Int
    public let switchInCount: Int
    public let switchOutCount: Int
    public let activeDays: Int
    public let models: [AccountModelUsageStats]
    public let buckets: [BucketQuotaUsageStats]

    public init(
        accountKey: String,
        accountId: String? = nil,
        accountEmail: String? = nil,
        totalTokens: Int64 = 0,
        inputTokens: Int64 = 0,
        outputTokens: Int64 = 0,
        cacheReadTokens: Int64 = 0,
        thinkingTokens: Int64 = 0,
        steps: Int = 0,
        costUsd: Double = 0,
        totalQuotaPct: Double = 0,
        resetCount: Int = 0,
        switchInCount: Int = 0,
        switchOutCount: Int = 0,
        activeDays: Int = 0,
        models: [AccountModelUsageStats] = [],
        buckets: [BucketQuotaUsageStats] = []
    ) {
        self.accountKey = accountKey
        self.accountId = accountId
        self.accountEmail = accountEmail
        self.totalTokens = totalTokens
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.cacheReadTokens = cacheReadTokens
        self.thinkingTokens = thinkingTokens
        self.steps = steps
        self.costUsd = costUsd
        self.totalQuotaPct = totalQuotaPct
        self.resetCount = resetCount
        self.switchInCount = switchInCount
        self.switchOutCount = switchOutCount
        self.activeDays = activeDays
        self.models = models
        self.buckets = buckets
    }

    enum CodingKeys: String, CodingKey {
        case steps, models, buckets
        case accountKey = "account_key"
        case accountId = "account_id"
        case accountEmail = "account_email"
        case totalTokens = "total_tokens"
        case inputTokens = "input_tokens"
        case outputTokens = "output_tokens"
        case cacheReadTokens = "cache_read_tokens"
        case thinkingTokens = "thinking_tokens"
        case costUsd = "cost_usd"
        case totalQuotaPct = "total_quota_pct"
        case resetCount = "reset_count"
        case switchInCount = "switch_in_count"
        case switchOutCount = "switch_out_count"
        case activeDays = "active_days"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.accountKey = try c.decodeIfPresent(String.self, forKey: .accountKey) ?? ""
        self.accountId = try c.decodeIfPresent(String.self, forKey: .accountId)
        self.accountEmail = try c.decodeIfPresent(String.self, forKey: .accountEmail)
        self.totalTokens = try c.decodeIfPresent(Int64.self, forKey: .totalTokens) ?? 0
        self.inputTokens = try c.decodeIfPresent(Int64.self, forKey: .inputTokens) ?? 0
        self.outputTokens = try c.decodeIfPresent(Int64.self, forKey: .outputTokens) ?? 0
        self.cacheReadTokens = try c.decodeIfPresent(Int64.self, forKey: .cacheReadTokens) ?? 0
        self.thinkingTokens = try c.decodeIfPresent(Int64.self, forKey: .thinkingTokens) ?? 0
        self.steps = try c.decodeIfPresent(Int.self, forKey: .steps) ?? 0
        self.costUsd = try c.decodeIfPresent(Double.self, forKey: .costUsd) ?? 0
        self.totalQuotaPct = try c.decodeIfPresent(Double.self, forKey: .totalQuotaPct) ?? 0
        self.resetCount = try c.decodeIfPresent(Int.self, forKey: .resetCount) ?? 0
        self.switchInCount = try c.decodeIfPresent(Int.self, forKey: .switchInCount) ?? 0
        self.switchOutCount = try c.decodeIfPresent(Int.self, forKey: .switchOutCount) ?? 0
        self.activeDays = try c.decodeIfPresent(Int.self, forKey: .activeDays) ?? 0
        self.models = try c.decodeIfPresent([AccountModelUsageStats].self, forKey: .models) ?? []
        self.buckets = try c.decodeIfPresent([BucketQuotaUsageStats].self, forKey: .buckets) ?? []
    }
}

public struct DailyAccountUsageRecord: Codable, Sendable, Equatable, Identifiable {
    public var id: String { "\(date)|\(accountKey)" }
    public let date: String
    public let accountKey: String
    public let accountId: String?
    public let accountEmail: String?
    public let totalTokens: Int64
    public let inputTokens: Int64
    public let outputTokens: Int64
    public let cacheReadTokens: Int64
    public let thinkingTokens: Int64
    public let steps: Int
    public let costUsd: Double
    public let models: [String: AccountModelUsageStats]?
    public let buckets: [String: BucketQuotaUsageStats]?
    public let updatedAtMs: Int64?

    public init(
        date: String,
        accountKey: String,
        accountId: String? = nil,
        accountEmail: String? = nil,
        totalTokens: Int64 = 0,
        inputTokens: Int64 = 0,
        outputTokens: Int64 = 0,
        cacheReadTokens: Int64 = 0,
        thinkingTokens: Int64 = 0,
        steps: Int = 0,
        costUsd: Double = 0,
        models: [String: AccountModelUsageStats]? = nil,
        buckets: [String: BucketQuotaUsageStats]? = nil,
        updatedAtMs: Int64? = nil
    ) {
        self.date = date
        self.accountKey = accountKey
        self.accountId = accountId
        self.accountEmail = accountEmail
        self.totalTokens = totalTokens
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.cacheReadTokens = cacheReadTokens
        self.thinkingTokens = thinkingTokens
        self.steps = steps
        self.costUsd = costUsd
        self.models = models
        self.buckets = buckets
        self.updatedAtMs = updatedAtMs
    }

    enum CodingKeys: String, CodingKey {
        case date, steps, models, buckets
        case accountKey = "account_key"
        case accountId = "account_id"
        case accountEmail = "account_email"
        case totalTokens = "total_tokens"
        case inputTokens = "input_tokens"
        case outputTokens = "output_tokens"
        case cacheReadTokens = "cache_read_tokens"
        case thinkingTokens = "thinking_tokens"
        case costUsd = "cost_usd"
        case updatedAtMs = "updated_at_ms"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.date = try c.decodeIfPresent(String.self, forKey: .date) ?? ""
        self.accountKey = try c.decodeIfPresent(String.self, forKey: .accountKey) ?? ""
        self.accountId = try c.decodeIfPresent(String.self, forKey: .accountId)
        self.accountEmail = try c.decodeIfPresent(String.self, forKey: .accountEmail)
        self.totalTokens = try c.decodeIfPresent(Int64.self, forKey: .totalTokens) ?? 0
        self.inputTokens = try c.decodeIfPresent(Int64.self, forKey: .inputTokens) ?? 0
        self.outputTokens = try c.decodeIfPresent(Int64.self, forKey: .outputTokens) ?? 0
        self.cacheReadTokens = try c.decodeIfPresent(Int64.self, forKey: .cacheReadTokens) ?? 0
        self.thinkingTokens = try c.decodeIfPresent(Int64.self, forKey: .thinkingTokens) ?? 0
        self.steps = try c.decodeIfPresent(Int.self, forKey: .steps) ?? 0
        self.costUsd = try c.decodeIfPresent(Double.self, forKey: .costUsd) ?? 0
        self.models = try c.decodeIfPresent([String: AccountModelUsageStats].self, forKey: .models)
        self.buckets = try c.decodeIfPresent([String: BucketQuotaUsageStats].self, forKey: .buckets)
        self.updatedAtMs = try c.decodeIfPresent(Int64.self, forKey: .updatedAtMs)
    }
}

public struct AccountSwitchEvent: Codable, Sendable, Equatable, Identifiable {
    public let id: String
    public let timestampMs: Int64
    public let fromAccountId: String?
    public let fromEmail: String?
    public let toAccountId: String?
    public let toEmail: String?
    public let trigger: String
    public let reason: String?
    public let targetBucket: String?
    public let fromRemainingPct: Double?
    public let toRemainingPct: Double?
    public let switchIndex: Int

    public init(
        id: String,
        timestampMs: Int64,
        fromAccountId: String? = nil,
        fromEmail: String? = nil,
        toAccountId: String? = nil,
        toEmail: String? = nil,
        trigger: String = "manual",
        reason: String? = nil,
        targetBucket: String? = nil,
        fromRemainingPct: Double? = nil,
        toRemainingPct: Double? = nil,
        switchIndex: Int = 0
    ) {
        self.id = id
        self.timestampMs = timestampMs
        self.fromAccountId = fromAccountId
        self.fromEmail = fromEmail
        self.toAccountId = toAccountId
        self.toEmail = toEmail
        self.trigger = trigger
        self.reason = reason
        self.targetBucket = targetBucket
        self.fromRemainingPct = fromRemainingPct
        self.toRemainingPct = toRemainingPct
        self.switchIndex = switchIndex
    }

    public var timestampDate: Date {
        let seconds = timestampMs >= 10_000_000_000 ? Double(timestampMs) / 1000.0 : Double(timestampMs)
        return Date(timeIntervalSince1970: seconds)
    }

    enum CodingKeys: String, CodingKey {
        case id, trigger, reason
        case timestampMs = "timestamp_ms"
        case fromAccountId = "from_account_id"
        case fromEmail = "from_email"
        case toAccountId = "to_account_id"
        case toEmail = "to_email"
        case targetBucket = "target_bucket"
        case fromRemainingPct = "from_remaining_pct"
        case toRemainingPct = "to_remaining_pct"
        case switchIndex = "switch_index"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let ts = try c.decodeIfPresent(Int64.self, forKey: .timestampMs) ?? 0
        let idx = try c.decodeIfPresent(Int.self, forKey: .switchIndex) ?? 0
        let toEm = try c.decodeIfPresent(String.self, forKey: .toEmail)
        let rawId = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
        self.id = rawId.isEmpty ? "sw-\(ts)-\(idx)-\(toEm ?? "")" : rawId
        self.timestampMs = ts
        self.fromAccountId = try c.decodeIfPresent(String.self, forKey: .fromAccountId)
        self.fromEmail = try c.decodeIfPresent(String.self, forKey: .fromEmail)
        self.toAccountId = try c.decodeIfPresent(String.self, forKey: .toAccountId)
        self.toEmail = toEm
        self.trigger = try c.decodeIfPresent(String.self, forKey: .trigger) ?? "manual"
        self.reason = try c.decodeIfPresent(String.self, forKey: .reason)
        self.targetBucket = try c.decodeIfPresent(String.self, forKey: .targetBucket)
        self.fromRemainingPct = try c.decodeIfPresent(Double.self, forKey: .fromRemainingPct)
        self.toRemainingPct = try c.decodeIfPresent(Double.self, forKey: .toRemainingPct)
        self.switchIndex = idx
    }
}

public struct QuotaResetEvent: Codable, Sendable, Equatable, Identifiable {
    public let id: String
    public let timestampMs: Int64
    public let accountId: String?
    public let accountEmail: String?
    public let bucket: String
    public let resetKind: String
    public let beforePct: Double
    public let afterPct: Double
    public let prevResetTime: String?
    public let newResetTime: String?
    public let priorWindowUsedPct: Double
    public let priorWindowTokens: Int64
    public let priorWindowInput: Int64
    public let priorWindowOutput: Int64
    public let priorWindowCache: Int64
    public let priorWindowSteps: Int

    public init(
        id: String,
        timestampMs: Int64,
        accountId: String? = nil,
        accountEmail: String? = nil,
        bucket: String,
        resetKind: String = "scheduled",
        beforePct: Double = 0,
        afterPct: Double = 100,
        prevResetTime: String? = nil,
        newResetTime: String? = nil,
        priorWindowUsedPct: Double = 0,
        priorWindowTokens: Int64 = 0,
        priorWindowInput: Int64 = 0,
        priorWindowOutput: Int64 = 0,
        priorWindowCache: Int64 = 0,
        priorWindowSteps: Int = 0
    ) {
        self.id = id
        self.timestampMs = timestampMs
        self.accountId = accountId
        self.accountEmail = accountEmail
        self.bucket = bucket
        self.resetKind = resetKind
        self.beforePct = beforePct
        self.afterPct = afterPct
        self.prevResetTime = prevResetTime
        self.newResetTime = newResetTime
        self.priorWindowUsedPct = priorWindowUsedPct
        self.priorWindowTokens = priorWindowTokens
        self.priorWindowInput = priorWindowInput
        self.priorWindowOutput = priorWindowOutput
        self.priorWindowCache = priorWindowCache
        self.priorWindowSteps = priorWindowSteps
    }

    public var timestampDate: Date {
        let seconds = timestampMs >= 10_000_000_000 ? Double(timestampMs) / 1000.0 : Double(timestampMs)
        return Date(timeIntervalSince1970: seconds)
    }

    enum CodingKeys: String, CodingKey {
        case id, bucket
        case timestampMs = "timestamp_ms"
        case accountId = "account_id"
        case accountEmail = "account_email"
        case resetKind = "reset_kind"
        case beforePct = "before_pct"
        case afterPct = "after_pct"
        case prevResetTime = "prev_reset_time"
        case newResetTime = "new_reset_time"
        case priorWindowUsedPct = "prior_window_used_pct"
        case priorWindowTokens = "prior_window_tokens"
        case priorWindowInput = "prior_window_input"
        case priorWindowOutput = "prior_window_output"
        case priorWindowCache = "prior_window_cache"
        case priorWindowSteps = "prior_window_steps"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let ts = try c.decodeIfPresent(Int64.self, forKey: .timestampMs) ?? 0
        let bkt = try c.decodeIfPresent(String.self, forKey: .bucket) ?? "unknown"
        let em = try c.decodeIfPresent(String.self, forKey: .accountEmail)
        let rawId = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
        self.id = rawId.isEmpty ? "rst-\(ts)-\(bkt)-\(em ?? "")" : rawId
        self.timestampMs = ts
        self.accountId = try c.decodeIfPresent(String.self, forKey: .accountId)
        self.accountEmail = em
        self.bucket = bkt
        self.resetKind = try c.decodeIfPresent(String.self, forKey: .resetKind) ?? "scheduled"
        self.beforePct = try c.decodeIfPresent(Double.self, forKey: .beforePct) ?? 0
        self.afterPct = try c.decodeIfPresent(Double.self, forKey: .afterPct) ?? 0
        self.prevResetTime = try c.decodeIfPresent(String.self, forKey: .prevResetTime)
        self.newResetTime = try c.decodeIfPresent(String.self, forKey: .newResetTime)
        self.priorWindowUsedPct = try c.decodeIfPresent(Double.self, forKey: .priorWindowUsedPct) ?? 0
        self.priorWindowTokens = try c.decodeIfPresent(Int64.self, forKey: .priorWindowTokens) ?? 0
        self.priorWindowInput = try c.decodeIfPresent(Int64.self, forKey: .priorWindowInput) ?? 0
        self.priorWindowOutput = try c.decodeIfPresent(Int64.self, forKey: .priorWindowOutput) ?? 0
        self.priorWindowCache = try c.decodeIfPresent(Int64.self, forKey: .priorWindowCache) ?? 0
        self.priorWindowSteps = try c.decodeIfPresent(Int.self, forKey: .priorWindowSteps) ?? 0
    }
}

public struct CockpitAnalyticsResponse: Codable, Sendable, Equatable {
    public let range: String
    public let accountFilter: String?
    public let updatedAt: Int64
    public let summary: AnalyticsSummary
    public let switchStats: AccountSwitchStats
    public let resetStats: QuotaResetStats
    public let accounts: [AccountUsageSummary]
    public let buckets: [BucketQuotaUsageStats]
    public let daily: [DailyAccountUsageRecord]
    public let switches: [AccountSwitchEvent]
    public let resets: [QuotaResetEvent]

    public init(
        range: String = "7d",
        accountFilter: String? = nil,
        updatedAt: Int64 = 0,
        summary: AnalyticsSummary = .empty,
        switchStats: AccountSwitchStats = .empty,
        resetStats: QuotaResetStats = .empty,
        accounts: [AccountUsageSummary] = [],
        buckets: [BucketQuotaUsageStats] = [],
        daily: [DailyAccountUsageRecord] = [],
        switches: [AccountSwitchEvent] = [],
        resets: [QuotaResetEvent] = []
    ) {
        self.range = range
        self.accountFilter = accountFilter
        self.updatedAt = updatedAt
        self.summary = summary
        self.switchStats = switchStats
        self.resetStats = resetStats
        self.accounts = accounts
        self.buckets = buckets
        self.daily = daily
        self.switches = switches
        self.resets = resets
    }

    public var updatedAtDate: Date {
        let seconds = updatedAt >= 10_000_000_000 ? Double(updatedAt) / 1000.0 : Double(updatedAt)
        return Date(timeIntervalSince1970: seconds)
    }

    enum CodingKeys: String, CodingKey {
        case range, summary, accounts, buckets, daily, switches, resets
        case accountFilter = "account_filter"
        case updatedAt = "updated_at"
        case switchStats = "switch_stats"
        case resetStats = "reset_stats"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.range = try c.decodeIfPresent(String.self, forKey: .range) ?? "7d"
        self.accountFilter = try c.decodeIfPresent(String.self, forKey: .accountFilter)
        self.updatedAt = try c.decodeIfPresent(Int64.self, forKey: .updatedAt) ?? 0
        self.summary = try c.decodeIfPresent(AnalyticsSummary.self, forKey: .summary) ?? .empty
        self.switchStats = try c.decodeIfPresent(AccountSwitchStats.self, forKey: .switchStats) ?? .empty
        self.resetStats = try c.decodeIfPresent(QuotaResetStats.self, forKey: .resetStats) ?? .empty
        self.accounts = try c.decodeIfPresent([AccountUsageSummary].self, forKey: .accounts) ?? []
        self.buckets = try c.decodeIfPresent([BucketQuotaUsageStats].self, forKey: .buckets) ?? []
        self.daily = try c.decodeIfPresent([DailyAccountUsageRecord].self, forKey: .daily) ?? []
        self.switches = try c.decodeIfPresent([AccountSwitchEvent].self, forKey: .switches) ?? []
        self.resets = try c.decodeIfPresent([QuotaResetEvent].self, forKey: .resets) ?? []
    }
}

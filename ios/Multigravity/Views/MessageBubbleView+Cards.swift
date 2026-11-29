import SwiftUI
import Photos

extension MessageBubbleView {
    @ViewBuilder
    func activeToolBatchCard(count: Int, tools: [String]) -> some View {
        let resolvedFocus: String = {
            if let focus = message.focusText?.trimmingCharacters(in: .whitespacesAndNewlines), !focus.isEmpty {
                return focus
            }
            return String(localized: "Working")
        }()
        let resolvedFallbackTools = !tools.isEmpty ? tools : (count > 0 ? Array(repeating: "tool_call", count: count) : [])
        ActiveFocusToolRowView(
            focusText: resolvedFocus,
            startedAt: message.startedAt,
            thinking: message.thinking,
            thinkingDuration: message.thinkingDuration,
            thinkingBlocks: message.thinkingBlocks,
            toolDetails: message.toolDetails,
            fallbackTools: resolvedFallbackTools,
            isExpandable: true
        )
    }
    
    var errorCard: some View {
        HStack(alignment: .top, spacing: 10) {
            Circle()
                .fill(Color.red.opacity(0.15))
                .frame(width: 28, height: 28)
                .overlay(
                    Image(systemName: "exclamationmark.triangle.fill")
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundColor(.red)
                )
            
            VStack(alignment: .leading, spacing: 6) {
                HStack(spacing: 6) {
                    Text(errorBadgeText)
                        .font(.system(size: 10, weight: .bold, design: .monospaced))
                        .textCase(.uppercase)
                        .padding(.horizontal, 6)
                        .padding(.vertical, 2)
                        .background(Color.red.opacity(0.18))
                        .foregroundColor(.red)
                        .clipShape(Capsule())
                    
                    Text(errorTitleText)
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundColor(.red)
                }
                
                Text(message.content)
                    .font(.system(size: 13, design: .monospaced))
                    .foregroundColor(.primary.opacity(0.9))
                    .lineSpacing(3)
                    .textSelection(.enabled)
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 10)
            .background(Color.red.opacity(0.08))
            .overlay(
                RoundedRectangle(cornerRadius: 14, style: .continuous)
                    .stroke(Color.red.opacity(0.25), lineWidth: 1)
            )
            .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
            
            Spacer(minLength: 20)
        }
    }
    
    private var errorBadgeText: String {
        if let cur = message.attemptCount, let max = message.maxAttempts, max > 0 {
            return String(localized: "error · 尝试 \(cur)/\(max)")
        } else if let cur = message.attemptCount, cur > 1 {
            return String(localized: "error · 重试 \(cur) 次")
        }
        let info = APIClient.parseAttemptError(message.content)
        if info.isAttempt {
            return String(localized: "error · 尝试 \(info.attempt)/\(info.maxAttempts)")
        }
        return "error"
    }

    private var errorTitleText: String {
        let count: Int = {
            if let c = message.attemptCount, c > 0 { return c }
            let info = APIClient.parseAttemptError(message.content)
            return info.isAttempt ? info.attempt : 1
        }()
        if count > 1 {
            return String(localized: "执行遇到错误 (已重试 \(count) 次)")
        }
        return String(localized: "执行遇到错误")
    }

    var rescueOverflowCard: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 8) {
                Circle()
                    .fill(Color.orange.opacity(0.18))
                    .frame(width: 28, height: 28)
                    .overlay(
                        Image(systemName: "exclamationmark.triangle.fill")
                            .font(.system(size: 13, weight: .semibold))
                            .foregroundColor(.orange)
                    )
                VStack(alignment: .leading, spacing: 2) {
                    Text("上下文窗口已触及上限")
                        .font(.system(size: 14, weight: .bold))
                        .foregroundColor(.orange)
                    Text("建议立即压缩历史对话或开启新会话继续工作")
                        .font(.system(size: 12))
                        .foregroundColor(.secondary)
                }
            }

            if !message.content.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                Text(message.content)
                    .font(.system(size: 11, design: .monospaced))
                    .foregroundColor(.secondary)
                    .lineLimit(3)
            }

            HStack(spacing: 8) {
                if let onCompact {
                    Button(action: onCompact) {
                        HStack(spacing: 5) {
                            CompactChevronsIcon(size: 7.5, weight: .bold)
                            Text("一键压缩 /compact")
                                .lineLimit(1)
                                .minimumScaleFactor(0.78)
                        }
                        .font(.system(size: 12, weight: .semibold))
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, 7)
                    }
                    .buttonStyle(.borderedProminent)
                    .tint(.orange)
                }
                if let onStartNewSession {
                    Button(action: onStartNewSession) {
                        Text("开启新会话")
                            .font(.system(size: 12, weight: .semibold))
                            .lineLimit(1)
                            .minimumScaleFactor(0.78)
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, 7)
                    }
                    .buttonStyle(.bordered)
                }
            }
        }
        .padding(14)
        .background(Color.orange.opacity(0.09))
        .overlay(
            RoundedRectangle(cornerRadius: 14, style: .continuous)
                .stroke(Color.orange.opacity(0.35), lineWidth: 1)
        )
        .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
    }
}

// MARK: - Stitched Account-Switch Timeline Divider

struct SystemDividerRowView: View {
    let message: ChatMessage

    @AppStorage("cockpit_email_masked") private var isEmailMasked: Bool = false
    @State private var isSummaryExpanded: Bool = false

    private var trimmedSummary: String {
        (message.handoverSummary ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private var hasSummary: Bool {
        !trimmedSummary.isEmpty
    }

    private var pillLabel: String {
        let rawAccount = (message.handoverAccount ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !rawAccount.isEmpty {
            let displayEmail = isEmailMasked ? Self.maskEmail(rawAccount) : rawAccount
            return String(localized: "已切换至 \(displayEmail) · 已自动压缩上下文")
        }
        let fallback = message.content.trimmingCharacters(in: .whitespacesAndNewlines)
        if !fallback.isEmpty {
            return fallback
        }
        return String(localized: "已切换账号 · 已自动压缩上下文")
    }

    private static func maskEmail(_ email: String) -> String {
        let parts = email.split(separator: "@", maxSplits: 1)
        guard parts.count == 2 else { return email }
        let local = String(parts[0])
        let prefix = local.count <= 2 ? String(local.prefix(1)) : String(local.prefix(2))
        return "\(prefix)***@\(parts[1])"
    }

    private var capsuleContent: some View {
        HStack(spacing: 6) {
            Image(systemName: "arrow.triangle.2.circlepath")
                .font(.system(size: 10.5, weight: .semibold))
                .foregroundColor(.indigo)
            Text(pillLabel)
                .font(.system(size: 11.5, weight: .medium))
                .foregroundColor(.secondary)
                .lineLimit(2)
                .multilineTextAlignment(.center)
            if hasSummary {
                Image(systemName: "chevron.down")
                    .font(.system(size: 9.5, weight: .semibold))
                    .foregroundColor(.secondary.opacity(0.85))
                    .rotationEffect(.degrees(isSummaryExpanded ? 180 : 0))
            }
        }
        .padding(.horizontal, 11)
        .padding(.vertical, 5)
        .background(Color(uiColor: .secondarySystemBackground))
        .clipShape(Capsule())
        .overlay(
            Capsule()
                .stroke(Color.primary.opacity(0.08), lineWidth: 0.7)
        )
    }

    var body: some View {
        VStack(spacing: 8) {
            HStack(spacing: 10) {
                Rectangle()
                    .fill(Color.secondary.opacity(0.22))
                    .frame(height: 0.5)
                if hasSummary {
                    Button {
                        UIImpactFeedbackGenerator(style: .light).impactOccurred()
                        withAnimation(.spring(response: 0.28, dampingFraction: 0.9)) {
                            isSummaryExpanded.toggle()
                        }
                    } label: {
                        capsuleContent
                    }
                    .buttonStyle(.plain)
                    .layoutPriority(1)
                    .accessibilityHint(isSummaryExpanded ? String(localized: "点击折叠交接上下文摘要") : String(localized: "点击展开交接上下文摘要"))
                } else {
                    capsuleContent
                        .layoutPriority(1)
                }
                Rectangle()
                    .fill(Color.secondary.opacity(0.22))
                    .frame(height: 0.5)
            }

            if hasSummary && isSummaryExpanded {
                VStack(alignment: .leading, spacing: 6) {
                    HStack(spacing: 5) {
                        Image(systemName: "doc.text.magnifyingglass")
                            .font(.system(size: 10.5, weight: .semibold))
                            .foregroundColor(.indigo)
                        Text("交接上下文摘要")
                            .font(.system(size: 11, weight: .semibold))
                            .foregroundColor(.secondary)
                        Spacer(minLength: 0)
                    }
                    Text(trimmedSummary)
                        .font(.system(size: 11.5, design: .monospaced))
                        .foregroundColor(.secondary)
                        .lineSpacing(2.5)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                .padding(10)
                .background(Color(uiColor: .secondarySystemBackground).opacity(0.85))
                .overlay(
                    RoundedRectangle(cornerRadius: 10, style: .continuous)
                        .stroke(Color.primary.opacity(0.08), lineWidth: 0.7)
                )
                .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                .transition(.opacity.combined(with: .scale(scale: 0.98, anchor: .top)))
            }
        }
        .padding(.vertical, 6)
    }
}

import SwiftUI
import UIKit

// MARK: - 首页 Codex Relay 列表卡片

public struct CodexRelaySessionCardView: View {
    public let session: CodexRelaySessionSummary
    public var onOpenRelayedCascade: ((String) -> Void)? = nil

    public init(
        session: CodexRelaySessionSummary,
        onOpenRelayedCascade: ((String) -> Void)? = nil
    ) {
        self.session = session
        self.onOpenRelayedCascade = onOpenRelayedCascade
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .top, spacing: 7) {
                Image(systemName: "arrow.triangle.2.circlepath.circle.fill")
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundColor(.teal)
                    .padding(.top, 2)

                Text(session.title)
                    .font(.system(size: 15, weight: .semibold))
                    .foregroundColor(.primary)
                    .lineLimit(1)
                    .truncationMode(.tail)

                Spacer(minLength: 4)

                if let relayedId = session.relayedCascadeId, !relayedId.isEmpty {
                    Button {
                        UIImpactFeedbackGenerator(style: .light).impactOccurred()
                        onOpenRelayedCascade?(relayedId)
                    } label: {
                        HStack(spacing: 3) {
                            Image(systemName: "checkmark.circle.fill")
                                .font(.system(size: 10, weight: .bold))
                            Text("已接力")
                                .font(.system(size: 10.5, weight: .bold))
                        }
                        .foregroundColor(.teal)
                        .padding(.horizontal, 7)
                        .padding(.vertical, 3)
                        .background(Color.teal.opacity(0.14), in: Capsule())
                        .fixedSize()
                    }
                    .buttonStyle(.borderless)
                } else {
                    Text("Codex")
                        .font(.system(size: 10.5, weight: .semibold))
                        .foregroundColor(.secondary)
                        .padding(.horizontal, 6.5)
                        .padding(.vertical, 2.5)
                        .background(Color.secondary.opacity(0.12), in: Capsule())
                        .fixedSize()
                }
            }

            if let preview = session.preview?.trimmingCharacters(in: .whitespacesAndNewlines),
               !preview.isEmpty,
               preview != session.title {
                Text(preview)
                    .font(.system(size: 12.5))
                    .foregroundColor(.secondary)
                    .lineLimit(2)
            }

            HStack(spacing: 6) {
                HStack(spacing: 4) {
                    Image(systemName: "folder")
                        .font(.system(size: 10.5))
                    Text(session.displayWorkspace)
                        .font(.system(size: 11.5, design: .monospaced))
                        .lineLimit(1)
                }
                .foregroundColor(.secondary)

                if let src = session.source, !src.isEmpty {
                    Text("· \(src)")
                        .font(.system(size: 11))
                        .foregroundColor(.secondary.opacity(0.8))
                        .lineLimit(1)
                }

                Spacer(minLength: 6)

                if !session.relativeTimeString.isEmpty {
                    Text(session.relativeTimeString)
                        .font(.system(size: 11.5))
                        .foregroundColor(.secondary)
                        .fixedSize()
                }
            }
        }
        .padding(14)
        .background(Color(uiColor: .secondarySystemBackground))
        .cornerRadius(14)
        .overlay(
            RoundedRectangle(cornerRadius: 14, style: .continuous)
                .stroke(Color.teal.opacity(0.20), lineWidth: 0.8)
        )
    }
}

// MARK: - Codex 对话阅读 & 本地继续 Sheet

public struct CodexRelaySessionSheet: View {
    @Environment(\.dismiss) private var dismiss

    public let session: CodexRelaySessionSummary
    public let onOpenLocalCascade: (String, String, String) -> Void

    @State private var detail: CodexRelaySessionDetailResponse? = nil
    @State private var isLoading: Bool = true
    @State private var loadError: String? = nil
    @State private var followUpPrompt: String = ""
    @State private var isContinuing: Bool = false
    @State private var continueError: String? = nil
    @State private var usePureChatWorkspace: Bool = false

    public init(
        session: CodexRelaySessionSummary,
        onOpenLocalCascade: @escaping (String, String, String) -> Void
    ) {
        self.session = session
        self.onOpenLocalCascade = onOpenLocalCascade
    }

    private var effectiveWorkspaceLabel: String {
        if usePureChatWorkspace {
            return String(localized: "不关联工作区")
        }
        if let cwd = session.cwd, !cwd.isEmpty {
            return session.displayWorkspace
        }
        return String(localized: "不关联工作区")
    }

    public var body: some View {
        NavigationStack {
            VStack(spacing: 0) {
                headerMetaBar

                Divider()

                Group {
                    if isLoading {
                        VStack(spacing: 12) {
                            ProgressView()
                            Text("正在读取 Codex 对话记录...")
                                .font(.system(size: 13))
                                .foregroundColor(.secondary)
                        }
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                    } else if let err = loadError {
                        VStack(spacing: 12) {
                            Image(systemName: "exclamationmark.triangle.fill")
                                .font(.system(size: 32))
                                .foregroundColor(.orange)
                            Text(err)
                                .font(.system(size: 13))
                                .foregroundColor(.secondary)
                                .multilineTextAlignment(.center)
                                .padding(.horizontal, 24)
                            Button("重试") {
                                Task { await loadTranscript() }
                            }
                            .buttonStyle(.bordered)
                        }
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                    } else if let detail, !detail.messages.isEmpty {
                        ScrollViewReader { proxy in
                            ScrollView {
                                LazyVStack(alignment: .leading, spacing: 12) {
                                    if detail.truncated == true {
                                        Text("已显示最近 \(detail.messages.count) / \(detail.totalMessages) 条消息（本地继续时会自动附带原 JSONL 路径供完整检索）")
                                            .font(.system(size: 11.5))
                                            .foregroundColor(.secondary)
                                            .frame(maxWidth: .infinity, alignment: .center)
                                            .padding(.vertical, 6)
                                    }

                                    ForEach(detail.messages) { msg in
                                        messageRow(msg)
                                            .id(msg.id)
                                    }
                                }
                                .padding(.horizontal, 16)
                                .padding(.vertical, 14)
                            }
                            .onAppear {
                                if let lastId = detail.messages.last?.id {
                                    proxy.scrollTo(lastId, anchor: .bottom)
                                }
                            }
                        }
                    } else {
                        ContentUnavailableView {
                            Label("暂无可读对话消息", systemImage: "text.bubble")
                        } description: {
                            Text("该 Codex 会话可能仅包含系统或工具事件，仍可直接接力到本地。")
                        }
                    }
                }

                Divider()

                continueComposerBar
            }
            .navigationTitle("Codex Relay")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button("关闭") {
                        dismiss()
                    }
                }
                if let relayedId = session.relayedCascadeId, !relayedId.isEmpty {
                    ToolbarItem(placement: .topBarTrailing) {
                        Button {
                            dismiss()
                            onOpenLocalCascade(relayedId, session.title, session.displayWorkspace)
                        } label: {
                            Label("打开本地会话", systemImage: "arrow.up.right.square")
                                .font(.system(size: 13, weight: .semibold))
                        }
                    }
                }
            }
        }
        .task {
            await loadTranscript()
        }
    }

    private var headerMetaBar: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(session.title)
                .font(.system(size: 15.5, weight: .semibold))
                .foregroundColor(.primary)
                .lineLimit(2)

            HStack(spacing: 8) {
                if let cwd = session.cwd, !cwd.isEmpty {
                    Label(cwd, systemImage: "folder")
                        .font(.system(size: 11, design: .monospaced))
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                        .truncationMode(.middle)
                }
                Spacer(minLength: 4)
                if let total = detail?.totalMessages {
                    Text("\(total) 条消息")
                        .font(.system(size: 11, weight: .medium))
                        .foregroundColor(.secondary)
                        .fixedSize()
                }
            }

            if let relayedId = session.relayedCascadeId, !relayedId.isEmpty {
                Button {
                    dismiss()
                    onOpenLocalCascade(relayedId, session.title, session.displayWorkspace)
                } label: {
                    HStack(spacing: 6) {
                        Image(systemName: "checkmark.circle.fill")
                            .font(.system(size: 12))
                            .foregroundColor(.teal)
                        Text("此前已接力到本地 Antigravity，点此直接打开")
                            .font(.system(size: 12, weight: .medium))
                            .foregroundColor(.primary)
                        Spacer()
                        Image(systemName: "chevron.right")
                            .font(.system(size: 10, weight: .bold))
                            .foregroundColor(.teal)
                    }
                    .padding(.horizontal, 10)
                    .padding(.vertical, 7)
                    .background(Color.teal.opacity(0.11), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                }
                .buttonStyle(.plain)
            }
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
        .background(Color(uiColor: .secondarySystemBackground).opacity(0.6))
    }

    private func messageRow(_ msg: CodexRelayMessage) -> some View {
        HStack {
            if msg.isUser { Spacer(minLength: 36) }

            VStack(alignment: .leading, spacing: 4) {
                Text(msg.isUser ? String(localized: "你") : "Codex")
                    .font(.system(size: 10.5, weight: .semibold))
                    .foregroundColor(msg.isUser ? .white.opacity(0.82) : .teal)

                Text(msg.text)
                    .font(.system(size: 14))
                    .foregroundColor(msg.isUser ? .white : .primary)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 9)
            .background(
                RoundedRectangle(cornerRadius: 14, style: .continuous)
                    .fill(msg.isUser ? Color.indigo : Color(uiColor: .secondarySystemBackground))
            )

            if !msg.isUser { Spacer(minLength: 24) }
        }
    }

    private var continueComposerBar: some View {
        VStack(alignment: .leading, spacing: 8) {
            if let continueError {
                Text(continueError)
                    .font(.system(size: 12))
                    .foregroundColor(.red)
                    .lineLimit(2)
            }

            HStack(spacing: 8) {
                Button {
                    UIImpactFeedbackGenerator(style: .light).impactOccurred()
                    usePureChatWorkspace.toggle()
                } label: {
                    HStack(spacing: 4) {
                        Image(systemName: usePureChatWorkspace ? "bubble.left" : "folder.fill")
                            .font(.system(size: 11))
                        Text(effectiveWorkspaceLabel)
                            .font(.system(size: 11.5, weight: .medium, design: usePureChatWorkspace ? .default : .monospaced))
                            .lineLimit(1)
                    }
                    .foregroundColor(.teal)
                    .padding(.horizontal, 9)
                    .padding(.vertical, 5)
                    .background(Color.teal.opacity(0.12), in: Capsule())
                }
                .buttonStyle(.plain)
                .disabled((session.cwd ?? "").isEmpty)

                Text("将上下文接力到本机 Antigravity 继续")
                    .font(.system(size: 11.5))
                    .foregroundColor(.secondary)
                    .lineLimit(1)

                Spacer()
            }

            HStack(alignment: .bottom, spacing: 8) {
                TextField("输入继续指令（留空则直接导入上下文）...", text: $followUpPrompt, axis: .vertical)
                    .font(.system(size: 14))
                    .lineLimit(1...4)
                    .padding(.horizontal, 12)
                    .padding(.vertical, 9)
                    .background(Color(uiColor: .secondarySystemBackground), in: RoundedRectangle(cornerRadius: 12, style: .continuous))

                Button {
                    Task { await triggerContinueLocally() }
                } label: {
                    HStack(spacing: 5) {
                        if isContinuing {
                            ProgressView()
                                .controlSize(.mini)
                                .tint(.white)
                        } else {
                            Image(systemName: "arrow.triangle.2.circlepath")
                                .font(.system(size: 12.5, weight: .bold))
                        }
                        Text("本地继续")
                            .font(.system(size: 13.5, weight: .semibold))
                    }
                    .foregroundColor(.white)
                    .padding(.horizontal, 14)
                    .padding(.vertical, 10)
                    .background(Color.teal, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
                }
                .buttonStyle(.plain)
                .disabled(isContinuing)
            }
        }
        .padding(.horizontal, 16)
        .padding(.top, 10)
        .padding(.bottom, 12)
        .background(Color(uiColor: .systemBackground))
    }

    private func loadTranscript() async {
        isLoading = true
        loadError = nil
        do {
            detail = try await CodexRelayStore.shared.fetchDetail(sessionId: session.id)
        } catch {
            loadError = error.localizedDescription
        }
        isLoading = false
    }

    private func triggerContinueLocally() async {
        guard !isContinuing else { return }
        isContinuing = true
        continueError = nil
        UIImpactFeedbackGenerator(style: .medium).impactOccurred()
        do {
            let wsOverride: String? = usePureChatWorkspace ? "file://" : session.cwd
            let resp = try await CodexRelayStore.shared.continueLocally(
                sessionId: session.id,
                prompt: followUpPrompt,
                workspaceUri: wsOverride,
                model: AppSettings.shared.defaultNewSessionModel
            )
            guard let cid = resp.cascadeId, !cid.isEmpty else {
                continueError = resp.error ?? String(localized: "未返回新会话 ID")
                isContinuing = false
                return
            }
            UINotificationFeedbackGenerator().notificationOccurred(.success)
            let resolvedTitle = resp.title ?? "[Codex] \(session.title)"
            let resolvedWS = resp.workspaceName ?? session.displayWorkspace
            isContinuing = false
            dismiss()
            onOpenLocalCascade(cid, resolvedTitle, resolvedWS)
        } catch {
            continueError = error.localizedDescription
            isContinuing = false
        }
    }
}

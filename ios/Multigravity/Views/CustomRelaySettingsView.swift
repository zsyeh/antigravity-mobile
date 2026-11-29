import SwiftUI
import UIKit

// MARK: - 自备 VPS 中继网关配置模型 (/gateway/relay-config)

public struct CustomRelayConfigResponse: Codable, Sendable {
    public let enabled: Bool
    public let mode: String
    public let endpoint: String
    public let publicUrl: String
    public let tokenConfigured: Bool
    public let tokenPreview: String?
    public let disableWeb: Bool
    public let envFilePath: String?
    public let restartRequired: Bool
    public let envOverrideWarning: String?
}

public struct CustomRelayConfigUpdateRequest: Encodable, Sendable {
    public let enabled: Bool
    public let endpoint: String
    public let token: String?
    public let publicUrl: String?
    public let disableWeb: Bool?
}

public struct CustomRelayTestRequest: Encodable, Sendable {
    public let endpoint: String?
}

public struct CustomRelayTestResponse: Codable, Sendable {
    public let ok: Bool
    public let healthUrl: String?
    public let statusCode: Int?
    public let latencyMs: Int64?
    public let service: String?
    public let version: String?
    public let activeTunnels: Int?
    public let error: String?
}

public struct CustomRelayRestartResponse: Codable, Sendable {
    public let status: String?
    public let message: String?
}

// MARK: - 自备 VPS 网关 / 中继配置页 (BYO-Relay)

public struct CustomRelaySettingsView: View {
    @State private var settings = AppSettings.shared
    @State private var isLoading: Bool = true
    @State private var isSaving: Bool = false
    @State private var isTesting: Bool = false
    @State private var isRestarting: Bool = false

    @State private var enabled: Bool = false
    @State private var endpoint: String = ""
    @State private var token: String = ""
    @State private var publicURL: String = ""
    @State private var disableWeb: Bool = false
    @State private var tokenConfigured: Bool = false
    @State private var tokenPreview: String = ""
    @State private var envFilePath: String = "~/.multigravity/.env"
    @State private var restartRequired: Bool = false
    @State private var envOverrideWarning: String? = nil
    @State private var syncToAppRelayURL: Bool = true

    @State private var pasteBuffer: String = ""
    @State private var showPasteImporter: Bool = false
    @State private var statusBanner: (isError: Bool, text: String)? = nil
    @State private var testResult: CustomRelayTestResponse? = nil
    @State private var showVPSGuide: Bool = false
    @State private var copiedToast: String? = nil

    public init() {}

    private var controlHostHint: String {
        if let u = URL(string: endpoint.contains("://") ? endpoint : "wss://\(endpoint)"),
           let host = u.host, !host.isEmpty {
            return host
        }
        return "ctl.example.com"
    }

    private var publicHostHint: String {
        if let u = URL(string: publicURL.contains("://") ? publicURL : "https://\(publicURL)"),
           let host = u.host, !host.isEmpty {
            return host
        }
        return "dev.example.com"
    }

    private var vpsQuickScript: String {
        """
        # 1. 在自备 VPS 上准备 /etc/mgy-relay/relay.env
        SECRET=$(openssl rand -hex 32)
        sudo mkdir -p /opt/mgy-relay /etc/mgy-relay
        sudo tee /etc/mgy-relay/relay.env > /dev/null <<EOF
        MGY_RELAY_SIGNING_SECRET=$SECRET
        MGY_RELAY_CONTROL_HOSTS=\(controlHostHint)
        MGY_RELAY_ALLOWED_SUFFIXES=.\(publicHostHint.split(separator: ".").dropFirst().joined(separator: "."))
        MGY_RELAY_LISTEN=127.0.0.1:8443
        EOF
        sudo chmod 600 /etc/mgy-relay/relay.env

        # 2. Caddyfile (自动 HTTPS)
        # \(controlHostHint), \(publicHostHint) {
        #     reverse_proxy 127.0.0.1:8443
        # }

        # 3. 签发离线 Token（把输出的 3 行直接粘贴回手机 App 即可）
        sudo bash -c 'set -a; source /etc/mgy-relay/relay.env; set +a; \\
          /opt/mgy-relay/mgy-relay token \\
            --domain \(publicHostHint) \\
            --endpoint wss://\(controlHostHint)/_mgy_tunnel'
        """
    }

    public var body: some View {
        Form {
            // 1. 当前状态
            Section {
                HStack(spacing: 12) {
                    ZStack {
                        RoundedRectangle(cornerRadius: 10, style: .continuous)
                            .fill((enabled ? Color.teal : Color.indigo).opacity(0.14))
                            .frame(width: 38, height: 38)
                        Image(systemName: enabled ? "server.rack" : "cloud.fill")
                            .font(.system(size: 16, weight: .semibold))
                            .foregroundColor(enabled ? .teal : .indigo)
                    }

                    VStack(alignment: .leading, spacing: 3) {
                        HStack(spacing: 6) {
                            Text(enabled ? "自建 VPS 中继 (BYO-Relay)" : "默认中继模式")
                                .font(.system(size: 15, weight: .semibold))
                            if restartRequired {
                                Text("待重启生效")
                                    .font(.system(size: 10, weight: .bold))
                                    .foregroundColor(.orange)
                                    .padding(.horizontal, 6)
                                    .padding(.vertical, 2)
                                    .background(Color.orange.opacity(0.14), in: Capsule())
                            }
                        }
                        Text(enabled && !publicURL.isEmpty
                             ? publicURL
                             : String(localized: "强制零知识 E2EE 加密，流量完全经由你的自备 VPS 转发"))
                            .font(.system(size: 12, design: enabled && !publicURL.isEmpty ? .monospaced : .default))
                            .foregroundColor(.secondary)
                            .lineLimit(2)
                    }
                }
                .padding(.vertical, 2)

                if let warn = envOverrideWarning, !warn.isEmpty {
                    HStack(alignment: .top, spacing: 8) {
                        Image(systemName: "exclamationmark.shield.fill")
                            .foregroundColor(.orange)
                            .font(.system(size: 13))
                            .padding(.top, 1)
                        Text(warn)
                            .font(.system(size: 12))
                            .foregroundColor(.orange)
                    }
                }

                if let banner = statusBanner {
                    HStack(spacing: 8) {
                        Image(systemName: banner.isError ? "exclamationmark.triangle.fill" : "checkmark.circle.fill")
                            .foregroundColor(banner.isError ? .orange : .green)
                            .font(.system(size: 13))
                        Text(banner.text)
                            .font(.system(size: 12.5))
                            .foregroundColor(.primary)
                    }
                }
            }

            // 2. 配置开关与一键粘贴导入
            Section {
                Toggle("启用自备 VPS 中继（BYO-Relay）", isOn: $enabled)
                    .tint(.teal)

                if enabled {
                    Button {
                        showPasteImporter.toggle()
                    } label: {
                        HStack {
                            Label("一键粘贴 mgy-relay token 输出", systemImage: "doc.on.clipboard")
                                .font(.system(size: 14, weight: .medium))
                                .foregroundColor(.teal)
                            Spacer()
                            Image(systemName: showPasteImporter ? "chevron.up" : "chevron.down")
                                .font(.system(size: 11, weight: .semibold))
                                .foregroundColor(.secondary)
                        }
                    }

                    if showPasteImporter {
                        VStack(alignment: .leading, spacing: 8) {
                            TextEditor(text: $pasteBuffer)
                                .font(.system(size: 11.5, design: .monospaced))
                                .frame(minHeight: 74, maxHeight: 120)
                                .padding(6)
                                .background(Color(uiColor: .tertiarySystemBackground), in: RoundedRectangle(cornerRadius: 8))

                            HStack {
                                Button("从剪贴板粘贴并解析") {
                                    if let clip = UIPasteboard.general.string {
                                        pasteBuffer = clip
                                    }
                                    parseEnvPasteBlock()
                                }
                                .font(.system(size: 12.5, weight: .semibold))
                                .buttonStyle(.borderedProminent)
                                .tint(.teal)

                                Spacer()

                                if !pasteBuffer.isEmpty {
                                    Button("解析当前内容") {
                                        parseEnvPasteBlock()
                                    }
                                    .font(.system(size: 12.5, weight: .medium))
                                }
                            }
                        }
                        .padding(.vertical, 4)
                    }
                }
            } header: {
                Text("中继模式")
            } footer: {
                Text("开启并保存后，电脑端网关将自动切换为你的 VPS 中继，不再连接官方调度器。")
            }

            // 3. VPS 参数填写
            if enabled {
                Section {
                    VStack(alignment: .leading, spacing: 4) {
                        Text("控制端点 (MGY_CUSTOM_RELAY_ENDPOINT)")
                            .font(.system(size: 11.5, weight: .medium))
                            .foregroundColor(.secondary)
                        TextField("wss://ctl.example.com/_mgy_tunnel", text: $endpoint)
                            .font(.system(size: 13.5, design: .monospaced))
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .keyboardType(.URL)
                    }
                    .padding(.vertical, 2)

                    VStack(alignment: .leading, spacing: 4) {
                        HStack {
                            Text("接入令牌 (MGY_CUSTOM_RELAY_TOKEN)")
                                .font(.system(size: 11.5, weight: .medium))
                                .foregroundColor(.secondary)
                            Spacer()
                            if tokenConfigured && token.isEmpty {
                                Text("已配置 \(tokenPreview)")
                                    .font(.system(size: 10.5, design: .monospaced))
                                    .foregroundColor(.teal)
                            }
                        }
                        SecureField(tokenConfigured ? "留空保持现有令牌不变" : "mgyr1.eyJ...", text: $token)
                            .font(.system(size: 13.5, design: .monospaced))
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                    }
                    .padding(.vertical, 2)

                    VStack(alignment: .leading, spacing: 4) {
                        Text("公网隧道域名 (MGY_CUSTOM_RELAY_PUBLIC_URL)")
                            .font(.system(size: 11.5, weight: .medium))
                            .foregroundColor(.secondary)
                        TextField("https://dev.example.com", text: $publicURL)
                            .font(.system(size: 13.5, design: .monospaced))
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .keyboardType(.URL)
                    }
                    .padding(.vertical, 2)

                    Toggle("同步更新手机端中继地址", isOn: $syncToAppRelayURL)
                        .tint(.teal)

                    Toggle("中继链路禁用 Web 端（仅原生 App）", isOn: $disableWeb)
                        .tint(.indigo)
                } header: {
                    Text("VPS 连接参数")
                } footer: {
                    Text("配置文件路径：\(envFilePath)。「控制域名」与「公网隧道域名」须为两个不同域名。")
                }
            }

            // 4. 测试、保存与重启操作
            Section {
                if enabled {
                    Button {
                        Task { await testVPSConnection() }
                    } label: {
                        HStack {
                            if isTesting {
                                ProgressView().controlSize(.small)
                            } else {
                                Image(systemName: "bolt.horizontal.circle.fill")
                                    .foregroundColor(.teal)
                            }
                            Text("测试 VPS 中继连通性 (/healthz)")
                                .foregroundColor(.primary)
                            Spacer()
                        }
                    }
                    .disabled(isTesting || endpoint.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)

                    if let res = testResult {
                        HStack(spacing: 8) {
                            Image(systemName: res.ok ? "checkmark.seal.fill" : "xmark.octagon.fill")
                                .foregroundColor(res.ok ? .green : .red)
                            VStack(alignment: .leading, spacing: 2) {
                                if res.ok {
                                    Text("连通成功 · \(res.service ?? "mgy-relay") \(res.version ?? "") · \(res.latencyMs ?? 0)ms")
                                        .font(.system(size: 12.5, weight: .semibold))
                                        .foregroundColor(.primary)
                                    Text("当前在线隧道：\(res.activeTunnels ?? 0) · \(res.healthUrl ?? "")")
                                        .font(.system(size: 11, design: .monospaced))
                                        .foregroundColor(.secondary)
                                } else {
                                    Text("连通失败：\(res.error ?? "未知错误")")
                                        .font(.system(size: 12.5))
                                        .foregroundColor(.red)
                                }
                            }
                        }
                    }
                }

                Button {
                    Task { await saveRelayConfig() }
                } label: {
                    HStack {
                        Spacer()
                        if isSaving {
                            ProgressView().controlSize(.small)
                        } else {
                            Text("保存配置到电脑端网关")
                                .fontWeight(.semibold)
                        }
                        Spacer()
                    }
                }
                .disabled(isSaving || isLoading)

                if restartRequired {
                    Button {
                        Task { await restartGateway() }
                    } label: {
                        HStack {
                            Spacer()
                            if isRestarting {
                                ProgressView().controlSize(.small)
                            } else {
                                Label("重启电脑端网关使其生效", systemImage: "arrow.clockwise.circle.fill")
                                    .fontWeight(.semibold)
                                    .foregroundColor(.orange)
                            }
                            Spacer()
                        }
                    }
                    .disabled(isRestarting)
                }
            }

            // 5. 自备 VPS 部署命令速查
            Section {
                DisclosureGroup("自备 VPS 快速部署命令 (mgy-relay)", isExpanded: $showVPSGuide) {
                    VStack(alignment: .leading, spacing: 10) {
                        Text("只需一台 1C512M Linux VPS + 两个域名（控制域名 + 隧道域名），无需 Cloudflare Worker。")
                            .font(.system(size: 12))
                            .foregroundColor(.secondary)

                        ScrollView(.horizontal, showsIndicators: false) {
                            Text(vpsQuickScript)
                                .font(.system(size: 11, design: .monospaced))
                                .textSelection(.enabled)
                                .padding(10)
                        }
                        .background(Color(uiColor: .tertiarySystemBackground), in: RoundedRectangle(cornerRadius: 10))

                        Button {
                            UIPasteboard.general.string = vpsQuickScript
                            UIImpactFeedbackGenerator(style: .light).impactOccurred()
                            copiedToast = String(localized: "已复制 VPS 部署命令")
                            DispatchQueue.main.asyncAfter(deadline: .now() + 2.0) {
                                copiedToast = nil
                            }
                        } label: {
                            Label(copiedToast ?? String(localized: "复制部署命令"), systemImage: copiedToast == nil ? "doc.on.doc" : "checkmark")
                                .font(.system(size: 13, weight: .semibold))
                                .foregroundColor(.teal)
                        }
                    }
                    .padding(.vertical, 4)
                }
            }
        }
        .navigationTitle("自建 VPS 网关")
        .navigationBarTitleDisplayMode(.inline)
        .task {
            await loadRelayConfig()
        }
    }

    private func parseEnvPasteBlock() {
        let lines = pasteBuffer.components(separatedBy: .newlines)
        var found = 0
        for raw in lines {
            let line = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !line.isEmpty, !line.hasPrefix("#") else { continue }
            let clean = line.hasPrefix("export ") ? String(line.dropFirst(7)) : line
            guard let eq = clean.firstIndex(of: "=") else { continue }
            let key = clean[..<eq].trimmingCharacters(in: .whitespaces)
            var val = clean[clean.index(after: eq)...].trimmingCharacters(in: .whitespaces)
            if val.count >= 2, (val.hasPrefix("\"") && val.hasSuffix("\"")) || (val.hasPrefix("'") && val.hasSuffix("'")) {
                val = String(val.dropFirst().dropLast())
            }
            switch key {
            case "MGY_CUSTOM_RELAY_ENDPOINT":
                endpoint = val
                found += 1
            case "MGY_CUSTOM_RELAY_TOKEN":
                token = val
                found += 1
            case "MGY_CUSTOM_RELAY_PUBLIC_URL":
                publicURL = val
                found += 1
            case "MGY_RELAY_DISABLE_WEB":
                disableWeb = ["1", "true", "yes"].contains(val.lowercased())
                found += 1
            default:
                break
            }
        }
        if found > 0 {
            UINotificationFeedbackGenerator().notificationOccurred(.success)
            statusBanner = (false, String(localized: "已成功解析 \(found) 项自建中继参数，请点击保存。"))
            showPasteImporter = false
        } else {
            statusBanner = (true, String(localized: "未识别到 MGY_CUSTOM_RELAY_* 字段，请检查粘贴内容。"))
        }
    }

    private func loadRelayConfig() async {
        guard let url = settings.serverURL else {
            isLoading = false
            return
        }
        isLoading = true
        defer { isLoading = false }
        do {
            let resp = try await APIClient.shared.fetchCustomRelayConfig(baseURL: url)
            enabled = resp.enabled
            endpoint = resp.endpoint
            publicURL = resp.publicUrl
            tokenConfigured = resp.tokenConfigured
            tokenPreview = resp.tokenPreview ?? ""
            disableWeb = resp.disableWeb
            if let path = resp.envFilePath, !path.isEmpty {
                envFilePath = path
            }
            restartRequired = resp.restartRequired
            envOverrideWarning = resp.envOverrideWarning
        } catch {
            statusBanner = (true, String(localized: "读取网关配置失败：\(error.localizedDescription)"))
        }
    }

    private func testVPSConnection() async {
        guard let url = settings.serverURL else { return }
        isTesting = true
        testResult = nil
        defer { isTesting = false }
        do {
            testResult = try await APIClient.shared.testCustomRelayConfig(endpoint: endpoint, baseURL: url)
        } catch {
            testResult = CustomRelayTestResponse(
                ok: false,
                healthUrl: nil,
                statusCode: nil,
                latencyMs: nil,
                service: nil,
                version: nil,
                activeTunnels: nil,
                error: error.localizedDescription
            )
        }
    }

    private func saveRelayConfig() async {
        guard let url = settings.serverURL else { return }
        isSaving = true
        statusBanner = nil
        defer { isSaving = false }
        do {
            let resp = try await APIClient.shared.saveCustomRelayConfig(
                enabled: enabled,
                endpoint: endpoint,
                token: token.isEmpty ? nil : token,
                publicURL: publicURL.isEmpty ? nil : publicURL,
                disableWeb: disableWeb,
                baseURL: url
            )
            enabled = resp.enabled
            endpoint = resp.endpoint
            publicURL = resp.publicUrl
            token = ""
            tokenConfigured = resp.tokenConfigured
            tokenPreview = resp.tokenPreview ?? ""
            disableWeb = resp.disableWeb
            restartRequired = resp.restartRequired
            envOverrideWarning = resp.envOverrideWarning

            if syncToAppRelayURL && resp.enabled && !resp.publicUrl.isEmpty {
                settings.relayServerURL = resp.publicUrl
                settings.primaryCloudURL = resp.publicUrl
            }
            UINotificationFeedbackGenerator().notificationOccurred(.success)
            statusBanner = (false, String(localized: "配置已写入电脑端 .env，重启网关后即刻生效。"))
        } catch {
            UINotificationFeedbackGenerator().notificationOccurred(.error)
            statusBanner = (true, error.localizedDescription)
        }
    }

    private func restartGateway() async {
        guard let url = settings.serverURL else { return }
        isRestarting = true
        defer { isRestarting = false }
        do {
            let resp = try await APIClient.shared.restartGatewayForRelayConfig(baseURL: url)
            restartRequired = false
            statusBanner = (false, resp.message ?? String(localized: "电脑端网关正在重启，约 3-5 秒后自动重连..."))
            Task {
                try? await Task.sleep(nanoseconds: 4_000_000_000)
                await ConnectionManager.shared.probeEndpoints()
            }
        } catch {
            statusBanner = (true, String(localized: "触发重启失败：\(error.localizedDescription)"))
        }
    }
}

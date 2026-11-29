import Foundation

/// Answers requests aimed at `DemoGateway.baseURL` locally (demo mode). Any other request is
/// declined in `canInit` so it flows through the normal network stack untouched.
final class DemoURLProtocol: URLProtocol, @unchecked Sendable {
    override class func canInit(with request: URLRequest) -> Bool {
        guard DemoGateway.isEnabled, let url = request.url else { return false }
        return url.host == DemoGateway.host && url.port == DemoGateway.port
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let req = request
        let body = Self.bodyData(for: req)
        let result = DemoRouter.handle(request: req, body: body)
        guard let url = req.url else {
            client?.urlProtocolDidFinishLoading(self)
            return
        }
        let response = HTTPURLResponse(
            url: url,
            statusCode: result.status,
            httpVersion: "HTTP/1.1",
            headerFields: [
                "Content-Type": result.contentType,
                "Content-Length": "\(result.body.count)"
            ]
        )!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: result.body)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}

    /// URLSession drops `httpBody` on requests passed into `URLProtocol` when `httpBodyStream` is used.
    private static func bodyData(for request: URLRequest) -> Data {
        if let body = request.httpBody { return body }
        guard let stream = request.httpBodyStream else { return Data() }
        stream.open()
        defer { stream.close() }
        var data = Data()
        let bufSize = 16 * 1024
        let buf = UnsafeMutablePointer<UInt8>.allocate(capacity: bufSize)
        defer { buf.deallocate() }
        while stream.hasBytesAvailable {
            let n = stream.read(buf, maxLength: bufSize)
            if n <= 0 { break }
            data.append(buf, count: n)
        }
        return data
    }
}

private enum DemoRouter {
    struct Result {
        var status: Int = 200
        var contentType: String = "application/json"
        var body: Data
    }

    static func json(_ object: Any, status: Int = 200) -> Result {
        let data = (try? JSONSerialization.data(withJSONObject: object, options: [])) ?? Data("{}".utf8)
        return Result(status: status, contentType: "application/json", body: data)
    }

    static func rawJSON(_ data: Data, status: Int = 200) -> Result {
        Result(status: status, contentType: "application/json", body: data)
    }

    static func bodyJSON(_ body: Data) -> [String: Any] {
        (try? JSONSerialization.jsonObject(with: body) as? [String: Any]) ?? [:]
    }

    static func handle(request: URLRequest, body: Data) -> Result {
        guard let url = request.url else { return json(["error": "invalid url"], status: 400) }
        let path = url.path
        let method = (request.httpMethod ?? "GET").uppercased()
        let query = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []
        let param: (String) -> String? = { name in query.first(where: { $0.name == name })?.value }
        let gw = DemoGateway.shared

        // LanguageServer ConnectRPC endpoints
        let rpcPrefixes = [
            "/api/exa.language_server_pb.LanguageServerService/",
            "/exa.language_server_pb.LanguageServerService/"
        ]
        for rpcPrefix in rpcPrefixes where path.hasPrefix(rpcPrefix) {
            let rpc = String(path.dropFirst(rpcPrefix.count))
            return handleRPC(rpc: rpc, request: request, body: body, gw: gw)
        }

        // REST Gateway & Cockpit endpoints
        switch (method, path) {
        case ("GET", "/gateway/status"):
            return json(gw.statusPayload())
        case ("GET", "/gateway/models"):
            return rawJSON(gw.modelsPayload())
        case ("GET", "/gateway/model-preferences"):
            return rawJSON(gw.modelPreferencesPayload())
        case ("PUT", "/gateway/model-preferences"), ("POST", "/gateway/model-preferences"):
            return rawJSON(gw.saveModelPreferences(data: body))
        case ("DELETE", "/gateway/model-preferences"):
            return rawJSON(gw.resetModelPreferences())
        case ("POST", "/gateway/slash-commands"):
            return json(gw.slashCommandsPayload())
        case ("GET", "/gateway/projects"):
            return json(gw.projectsPayload())
        case ("POST", "/gateway/projects/alias"):
            let obj = bodyJSON(body)
            let p = (obj["path"] as? String) ?? ""
            let alias = (obj["alias"] as? String) ?? ""
            gw.updateProjectAlias(path: p, alias: alias)
            return json(["ok": true])
        case ("POST", "/gateway/projects/create"):
            let obj = bodyJSON(body)
            let p = (obj["path"] as? String) ?? ""
            let name = obj["name"] as? String
            return json(gw.createProject(path: p, name: name))
        case ("GET", "/gateway/fs/dirs"):
            let p = param("path")
            return json(gw.listLocalDirs(path: p))
        case ("POST", "/gateway/fs/mkdir"):
            let obj = bodyJSON(body)
            return json(gw.createLocalDir(
                parentPath: obj["parentPath"] as? String,
                name: obj["name"] as? String,
                path: obj["path"] as? String
            ))
        case ("POST", "/gateway/projects/clone"):
            let obj = bodyJSON(body)
            let slug = (obj["repoSlug"] as? String) ?? (obj["repoUrl"] as? String) ?? ""
            return json(gw.cloneGitHubRepo(
                repoSlug: slug,
                parentDir: obj["parentDir"] as? String,
                folderName: obj["folderName"] as? String
            ))
        case ("POST", "/gateway/projects/clone/cancel"):
            return json(["ok": true, "status": "cancelled"])

        case ("POST", "/gateway/cascade/interaction"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? (obj["trajectoryId"] as? String) ?? ""
            let step = (obj["stepIndex"] as? Int) ?? 0
            let allow = obj["allow"] as? Bool
            let optionId = (obj["optionId"] as? String) ?? (obj["selectedOptionId"] as? String)
            let writeIn = obj["writeInResponse"] as? String
            let skipped = (obj["skipped"] as? Bool) ?? false
            let answers = (obj["questionResponses"] as? [[String: Any]]) ?? (obj["answers"] as? [[String: Any]])
            gw.respond(
                cascadeId: id,
                stepIndex: step,
                allow: allow,
                optionId: optionId,
                writeInResponse: writeIn,
                skipped: skipped,
                answers: answers
            )
            return json(["ok": true])

        case ("POST", "/gateway/cascade/task/stop"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            let taskId = (obj["taskId"] as? String) ?? ""
            gw.stopTask(cascadeId: id, taskId: taskId)
            return json(["ok": true])

        case ("POST", "/gateway/subagent/stop"):
            let obj = bodyJSON(body)
            let convId = (obj["conversationId"] as? String) ?? ""
            gw.stopSubagent(conversationId: convId)
            return json(["ok": true])

        case ("POST", "/gateway/cascade/new"):
            let obj = bodyJSON(body)
            let workspace = (obj["workspace"] as? String) ?? (obj["workspaceUri"] as? String)
            let model = obj["model"] as? String
            let prompt = (obj["prompt"] as? String) ?? ""
            let cmid = request.value(forHTTPHeaderField: "X-Client-Message-Id")
            let id = gw.createConversation(workspace: workspace, model: model)
            if !prompt.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                gw.send(cascadeId: id, text: prompt, clientMessageId: cmid)
            }
            return json(["cascadeId": id])

        case ("GET", "/gateway/cascade/messages"):
            let id = param("cascadeId") ?? ""
            let limit = Int(param("limit") ?? "") ?? 20
            let offset = param("offset").flatMap(Int.init)
            if let payload = gw.messagesPayload(cascadeId: id, limit: limit, offset: offset) {
                return json(payload)
            }
            return json(["error": "not found"], status: 404)

        case ("POST", "/gateway/cascade/changes"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            return json(gw.changesPayload(cascadeId: id))

        case ("POST", "/gateway/cascade/chapters"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            let ranges = (obj["ranges"] as? [[String: Any]]) ?? []
            return json(gw.chaptersPayload(cascadeId: id, ranges: ranges))

        case ("POST", "/gateway/cascade/revert/preview"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            let stepIndex = (obj["stepIndex"] as? Int) ?? 0
            return json(gw.revertPreviewPayload(cascadeId: id, stepIndex: stepIndex))

        case ("POST", "/gateway/cascade/revert/execute"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            let stepIndex = (obj["stepIndex"] as? Int) ?? 0
            let conversationOnly = (obj["conversationOnly"] as? Bool) ?? false
            return json(gw.revertExecute(cascadeId: id, stepIndex: stepIndex, conversationOnly: conversationOnly))

        case ("POST", "/gateway/git/status"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            if let st = gw.gitStatusPayload(cascadeId: id) {
                return json(st)
            }
            return json(["error": "not a git workspace"], status: 404)

        case ("POST", "/gateway/git/commit"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            let msg = (obj["message"] as? String) ?? "chore: demo commit"
            let paths = (obj["paths"] as? [String]) ?? []
            let push = (obj["push"] as? Bool) ?? false
            return json(gw.gitCommit(cascadeId: id, message: msg, paths: paths, push: push))

        case ("POST", "/gateway/git/push"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            return json(gw.gitPush(cascadeId: id))

        case ("GET", "/gateway/swarm"):
            let id = param("cascadeId") ?? ""
            return json(gw.swarmSnapshotPayload(cascadeId: id))

        case ("POST", "/gateway/swarm/feedback"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            let feedback = (obj["feedback"] as? String) ?? ""
            return json(gw.sendSwarmFeedback(cascadeId: id, feedback: feedback))

        case ("POST", "/gateway/swarm/nudge"):
            let obj = bodyJSON(body)
            let id = (obj["cascadeId"] as? String) ?? ""
            let workerName = (obj["workerName"] as? String) ?? ""
            return json(gw.nudgeSwarmMember(cascadeId: id, workerName: workerName))

        case ("GET", "/gateway/plugins"):
            return json(gw.pluginsPayload())

        case ("POST", "/gateway/plugins/install"):
            let obj = bodyJSON(body)
            let pluginId = (obj["pluginId"] as? String) ?? ""
            return json(gw.installPlugin(pluginId: pluginId))

        case ("GET", "/gateway/automations"):
            return json(gw.automationsPayload())

        case ("POST", "/gateway/automations/manage"):
            let obj = bodyJSON(body)
            let sidecarId = (obj["sidecarId"] as? String) ?? ""
            let action = (obj["action"] as? String) ?? ""
            return json(gw.manageAutomation(sidecarId: sidecarId, action: action))

        case ("POST", "/gateway/automations/create"):
            let obj = bodyJSON(body)
            let name = (obj["name"] as? String) ?? ""
            let cron = (obj["cron"] as? String) ?? (obj["schedule"] as? String) ?? "0 9 * * *"
            let prompt = (obj["prompt"] as? String) ?? ""
            let model = obj["model"] as? String
            let projectId = obj["projectId"] as? String
            return json(gw.createAutomation(name: name, cron: cron, prompt: prompt, model: model, projectId: projectId))

        case ("POST", "/gateway/automations/update"):
            let obj = bodyJSON(body)
            let sidecarId = (obj["sidecarId"] as? String) ?? ""
            return json(gw.updateAutomation(
                sidecarId: sidecarId,
                name: obj["name"] as? String,
                description: obj["description"] as? String,
                cron: obj["cron"] as? String,
                model: obj["model"] as? String,
                prompt: obj["prompt"] as? String,
                projectId: obj["projectId"] as? String
            ))

        case ("POST", "/gateway/automations/delete"):
            let obj = bodyJSON(body)
            let sidecarId = (obj["sidecarId"] as? String) ?? ""
            return json(gw.deleteAutomation(sidecarId: sidecarId))

        case ("GET", "/gateway/automations/logs"):
            let sid = URLComponents(url: url, resolvingAgainstBaseURL: false)?
                .queryItems?
                .first(where: { $0.name == "sidecarId" })?
                .value ?? "demo-schedule"
            return json([
                "sidecarId": sid,
                "filename": "sidecar.log",
                "files": ["sidecar.log"],
                "logs": "=== sidecar \"\(sid)\" started ===\n[schedule] Scheduler active\n[schedule] Next execution scheduled",
                "truncated": false
            ])

        case ("GET", "/gateway/workflow-templates"):
            return rawJSON(gw.workflowTemplatesPayload())

        case ("PUT", "/gateway/workflow-templates"):
            return rawJSON(gw.saveWorkflowTemplates(data: body))

        case ("DELETE", "/gateway/workflow-templates"):
            return rawJSON(gw.resetWorkflowTemplates())

        case ("GET", "/gateway/launchpad-shortcuts"):
            return rawJSON(gw.launchpadShortcutsPayload())

        case ("PUT", "/gateway/launchpad-shortcuts"), ("POST", "/gateway/launchpad-shortcuts"):
            return rawJSON(gw.saveLaunchpadShortcuts(data: body))

        case ("DELETE", "/gateway/launchpad-shortcuts"):
            return rawJSON(gw.resetLaunchpadShortcuts())

        case ("GET", "/gateway/folders"):
            return rawJSON(gw.conversationFoldersPayload())

        case ("PUT", "/gateway/folders"), ("POST", "/gateway/folders"):
            return rawJSON(gw.saveConversationFolders(data: body))

        case ("DELETE", "/gateway/folders"):
            return rawJSON(gw.resetConversationFolders())

        case ("GET", "/gateway/codex-relay/sessions"):
            return json(["available": true, "sessions": [], "relayedCascadeIds": []])

        case ("GET", "/gateway/codex-relay/session"):
            return json(["error": "demo mode has no local codex sessions"], status: 404)

        case ("GET", "/gateway/relay-config"):
            return json(["enabled": false, "mode": "official", "endpoint": "", "publicUrl": "", "tokenConfigured": false, "disableWeb": false, "restartRequired": false])

        case ("POST", "/gateway/tasks/background"):
            return json(gw.globalBackgroundTasksPayload())

        case ("POST", "/gateway/tasks/background/log"):
            let obj = bodyJSON(body)
            let convId = (obj["conversationId"] as? String) ?? ""
            let taskId = (obj["taskId"] as? String) ?? ""
            return json(gw.backgroundTaskLogPayload(conversationId: convId, taskId: taskId))

        case ("GET", "/api/v1/cockpit/quotas"):
            return json(gw.quotasPayload())

        case ("POST", "/api/v1/cockpit/refresh"):
            gw.refreshQuotas()
            return json(gw.quotasPayload())

        case ("POST", "/api/v1/cockpit/switch"):
            let obj = bodyJSON(body)
            let target = (obj["account_id"] as? String) ?? (obj["email"] as? String) ?? ""
            gw.switchAccount(to: target)
            return json(["ok": true])

        case ("GET", "/api/v1/cockpit/tokens/history"):
            return rawJSON(gw.tokenHistoryPayload())

        case ("GET", "/api/v1/cockpit/auto-switch"), ("POST", "/api/v1/cockpit/auto-switch"):
            return json([
                "config": [
                    "enabled": false,
                    "target_bucket": "gemini_5h",
                    "threshold_percent": 10,
                    "wait_until_idle": true,
                    "strategy": "highest_quota",
                    "candidates": [],
                    "debounce_sec": 15,
                    "cooldown_sec": 180
                ],
                "status": ["state": "disabled"],
                "cockpit_installed": true
            ])

        case ("GET", "/api/v1/cockpit/analytics"):
            let range = param("range") ?? "7d"
            let account = param("account")
            let limit = Int(param("limit") ?? "") ?? 50
            return json(demoCockpitAnalyticsPayload(range: range, accountFilter: account, limit: limit))

        case ("GET", "/api/v1/version"):
            return json(["version": "2.35.0-demo", "gateway": "multigravity-demo"])

        case ("POST", "/api/v1/attachments"):
            let headerName = request.value(forHTTPHeaderField: "X-File-Name")?.removingPercentEncoding
            if let headerName, !headerName.isEmpty {
                let (status, payload) = gw.storeUpload(name: headerName, data: body)
                return json(payload, status: status)
            }
            let (mpName, fileBytes) = extractMultipartFile(contentType: request.value(forHTTPHeaderField: "Content-Type"), body: body)
            let savedName = mpName ?? "upload-\(UUID().uuidString.prefix(6)).bin"
            let (status, payload) = gw.storeUpload(name: savedName, data: fileBytes)
            return json(payload, status: status)

        case ("GET", "/api/v1/files/raw"), ("GET", "/api/v1/files/content"):
            let p = param("uri") ?? param("path") ?? ""
            guard let file = gw.fileData(forPath: p) else { return json(["error": "file not found"], status: 404) }
            if path == "/api/v1/files/content" {
                let text = String(data: file.data, encoding: .utf8) ?? ""
                let isPlan = p.contains("implementation_plan.md") || p.hasSuffix("plan.md")
                return json(["uri": p, "filename": file.name, "content": text, "user_facing": true, "request_feedback": isPlan])
            }
            return Result(contentType: DemoGateway.mime(for: file.name), body: file.data)

        default:
            return json([:])
        }
    }

    private static func handleRPC(rpc: String, request: URLRequest, body: Data, gw: DemoGateway) -> Result {
        let obj = bodyJSON(body)
        switch rpc {
        case "GetAllCascadeTrajectories":
            return json(gw.trajectoriesPayload())

        case "SendUserCascadeMessage":
            let id = (obj["cascadeId"] as? String) ?? ""
            let cmid = request.value(forHTTPHeaderField: "X-Client-Message-Id")
            let items = obj["items"] as? [[String: Any]] ?? []
            let artifactComments = obj["artifactComments"] as? [[String: Any]] ?? []
            var slashCommands: [[String: Any]] = []
            var textParts: [String] = []
            for item in items {
                if let inner = item["item"] as? [String: Any],
                   let sc = inner["slashCommand"] as? [String: Any],
                   let info = sc["info"] as? [String: Any],
                   let name = (info["name"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines),
                   !name.isEmpty {
                    let isSystem = SlashCommandIconCatalog.defaultSystemIcons[name] != nil
                    slashCommands.append([
                        "name": name,
                        "icon": SlashCommandIconCatalog.defaultSystemIcons[name] ?? "code_blocks",
                        "kind": isSystem ? "system" : "skill"
                    ])
                    textParts.append("/\(name)")
                } else if let slashName = (item["slashCommand"] as? String) ?? (item["commandName"] as? String), !slashName.isEmpty {
                    slashCommands.append([
                        "name": slashName,
                        "icon": SlashCommandIconCatalog.defaultSystemIcons[slashName] ?? "code_blocks",
                        "kind": SlashCommandIconCatalog.defaultSystemIcons[slashName] != nil ? "system" : "skill"
                    ])
                    textParts.append("/\(slashName)")
                } else if let cmdDict = item["slashCommand"] as? [String: Any], let name = cmdDict["name"] as? String {
                    slashCommands.append(["name": name, "icon": cmdDict["icon"] ?? "code_blocks", "kind": cmdDict["kind"] ?? "system"])
                    textParts.append("/\(name)")
                }
                if let t = item["text"] as? String {
                    textParts.append(t)
                }
            }
            let text = textParts.joined(separator: "")
            var media = (obj["media"] as? [[String: Any]])?.compactMap { $0["inlineData"] as? String } ?? []
            if media.isEmpty, let imgs = obj["images"] as? [[String: Any]] {
                media = imgs.compactMap { $0["base64Data"] as? String }
            }
            let attachmentIds = (obj["attachments"] as? [[String: Any]])?.compactMap { $0["id"] as? String } ?? []
            let deliveryStrategy = obj["deliveryStrategy"] as? Int
            let isArtifactApproval = text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && !artifactComments.isEmpty
            if let err = gw.send(
                cascadeId: id,
                text: text,
                clientMessageId: cmid,
                media: media.isEmpty ? nil : media,
                attachmentIds: attachmentIds,
                deliveryStrategy: deliveryStrategy,
                slashCommands: slashCommands.isEmpty ? nil : slashCommands,
                isArtifactApproval: isArtifactApproval
            ) {
                return json(["error": err, "message": err], status: 400)
            }
            return json([:])

        case "UpdateConversationAnnotations":
            let id = (obj["cascadeId"] as? String) ?? ""
            let ann = obj["annotations"] as? [String: Any]
            gw.updateAnnotations(
                cascadeId: id,
                title: ann?["title"] as? String,
                markedAsUnread: ann?["markedAsUnread"] as? Bool,
                pinned: ann?["pinned"] as? Bool
            )
            return json([:])

        case "DeleteAgentMessage":
            let id = (obj["recipient"] as? String) ?? ""
            let msgId = (obj["messageId"] as? String) ?? ""
            gw.deleteQueuedMessage(cascadeId: id, messageId: msgId)
            return json([:])

        case "DeleteCascadeTrajectory":
            let id = (obj["cascadeId"] as? String) ?? ""
            gw.deleteConversation(cascadeId: id)
            return json([:])

        case "CancelCascadeInvocation":
            let id = (obj["cascadeId"] as? String) ?? ""
            let killBg = (obj["killBackgroundTasks"] as? Bool) ?? false
            gw.stop(cascadeId: id, killBackgroundTasks: killBg)
            return json([:])

        case "JetboxWriteState":
            let cid = request.value(forHTTPHeaderField: "X-Cascade-Id")
            let appState = obj["appState"] as? [String: Any]
            let modelEnum = (appState?["lastSelectedAgentModel"] as? String) ?? ""
            if !modelEnum.isEmpty {
                gw.switchModel(cascadeId: cid, modelEnum: modelEnum)
            }
            return json([:])

        case "SearchConversations":
            let query = (obj["query"] as? String) ?? ""
            return json(gw.searchConversationsPayload(query: query))

        case "ConvertTrajectoryToMarkdown":
            let id = (obj["conversationId"] as? String) ?? (obj["cascadeId"] as? String) ?? ""
            return json(gw.exportMarkdownPayload(cascadeId: id))

        case "GetMcpServerStates":
            return rawJSON(gw.mcpStatesPayload())

        case "GetAllSkills":
            return rawJSON(gw.skillsPayload())

        default:
            return json([:])
        }
    }

    private static func extractMultipartFile(contentType: String?, body: Data) -> (String?, Data) {
        guard let ct = contentType,
              let range = ct.range(of: "boundary="),
              let sep = "\r\n\r\n".data(using: .utf8) else {
            return (nil, body)
        }
        let boundary = "--" + ct[range.upperBound...].trimmingCharacters(in: CharacterSet(charactersIn: "\" ;"))
        guard let bData = boundary.data(using: .utf8),
              let firstBoundary = body.range(of: bData),
              let headerEnd = body.range(of: sep, in: firstBoundary.upperBound..<body.endIndex) else {
            return (nil, body)
        }
        let headerStr = String(data: body[firstBoundary.upperBound..<headerEnd.lowerBound], encoding: .utf8) ?? ""
        var filename: String? = nil
        if let fRange = headerStr.range(of: "filename=\"") {
            let tail = headerStr[fRange.upperBound...]
            if let endQuote = tail.firstIndex(of: "\"") {
                filename = String(tail[..<endQuote])
            }
        }
        let nextBoundary = body.range(of: bData, in: headerEnd.upperBound..<body.endIndex)?.lowerBound ?? body.endIndex
        let fileEnd = max(headerEnd.upperBound, nextBoundary - 2)
        return (filename, Data(body[headerEnd.upperBound..<fileEnd]))
    }

    private static func demoCockpitAnalyticsPayload(range: String, accountFilter: String?, limit: Int) -> [String: Any] {
        let nowMs = Int64(Date().timeIntervalSince1970 * 1000)
        let hourMs: Int64 = 3_600_000
        let dayMs: Int64 = 86_400_000

        let scale: Double
        let activeDays: Int
        let rangeSwitches: Int
        let rangeResets: Int
        switch range {
        case "today":
            scale = 0.22
            activeDays = 1
            rangeSwitches = 2
            rangeResets = 2
        case "30d":
            scale = 3.4
            activeDays = 24
            rangeSwitches = 11
            rangeResets = 9
        case "all":
            scale = 5.2
            activeDays = 41
            rangeSwitches = 14
            rangeResets = 11
        default: // "7d"
            scale = 1.0
            activeDays = 7
            rangeSwitches = 5
            rangeResets = 5
        }

        func scaledInt(_ base: Int64) -> Int64 { max(0, Int64((Double(base) * scale).rounded())) }
        func scaledPct(_ base: Double) -> Double { ((base * scale) * 10.0).rounded() / 10.0 }
        func scaledDouble(_ base: Double) -> Double { ((base * scale) * 100.0).rounded() / 100.0 }

        let g5hTok = scaledInt(18_420_000)
        let g5hPct = scaledPct(64.5)
        let gWkTok = scaledInt(26_900_000)
        let gWkPct = scaledPct(28.4)
        let c5hTok = scaledInt(14_650_000)
        let c5hPct = scaledPct(78.2)
        let cWkTok = scaledInt(19_800_000)
        let cWkPct = scaledPct(34.6)
        let argTok = scaledInt(4_850_000)
        let argPct = scaledPct(22.0)

        let totalTokens = g5hTok + c5hTok + argTok
        let inputTokens = Int64(Double(totalTokens) * 0.22)
        let cacheReadTokens = Int64(Double(totalTokens) * 0.64)
        let outputTokens = Int64(Double(totalTokens) * 0.11)
        let thinkingTokens = max(0, totalTokens - inputTokens - cacheReadTokens - outputTokens)
        let totalSteps = max(12, Int((468.0 * scale).rounded()))
        let totalCostUsd = scaledDouble(42.85)
        let totalQuotaPct = ((g5hPct + gWkPct + c5hPct + cWkPct + argPct) * 10.0).rounded() / 10.0

        let globalBuckets: [[String: Any]] = [
            [
                "bucket": "gemini_5h",
                "pool": "gemini",
                "quota_pct_consumed": g5hPct,
                "tokens_consumed": g5hTok,
                "input_tokens": Int64(Double(g5hTok) * 0.21),
                "output_tokens": Int64(Double(g5hTok) * 0.11),
                "cache_read_tokens": Int64(Double(g5hTok) * 0.65),
                "thinking_tokens": Int64(Double(g5hTok) * 0.03),
                "steps": max(4, Int((186.0 * scale).rounded())),
                "tokens_per_1pct": Int64(285_600),
                "calibrated_total_tokens": Int64(28_560_000),
                "reset_count": max(1, Int((3.0 * min(scale, 3.0)).rounded()))
            ],
            [
                "bucket": "gemini_weekly",
                "pool": "gemini",
                "quota_pct_consumed": gWkPct,
                "tokens_consumed": gWkTok,
                "input_tokens": Int64(Double(gWkTok) * 0.21),
                "output_tokens": Int64(Double(gWkTok) * 0.11),
                "cache_read_tokens": Int64(Double(gWkTok) * 0.65),
                "thinking_tokens": Int64(Double(gWkTok) * 0.03),
                "steps": max(4, Int((214.0 * scale).rounded())),
                "tokens_per_1pct": Int64(947_200),
                "calibrated_total_tokens": Int64(94_720_000),
                "reset_count": range == "today" ? 0 : 1
            ],
            [
                "bucket": "claude_5h",
                "pool": "claude",
                "quota_pct_consumed": c5hPct,
                "tokens_consumed": c5hTok,
                "input_tokens": Int64(Double(c5hTok) * 0.23),
                "output_tokens": Int64(Double(c5hTok) * 0.12),
                "cache_read_tokens": Int64(Double(c5hTok) * 0.62),
                "thinking_tokens": Int64(Double(c5hTok) * 0.03),
                "steps": max(4, Int((172.0 * scale).rounded())),
                "tokens_per_1pct": Int64(187_300),
                "calibrated_total_tokens": Int64(18_730_000),
                "reset_count": max(1, Int((2.0 * min(scale, 3.0)).rounded()))
            ],
            [
                "bucket": "claude_weekly",
                "pool": "claude",
                "quota_pct_consumed": cWkPct,
                "tokens_consumed": cWkTok,
                "input_tokens": Int64(Double(cWkTok) * 0.23),
                "output_tokens": Int64(Double(cWkTok) * 0.12),
                "cache_read_tokens": Int64(Double(cWkTok) * 0.62),
                "thinking_tokens": Int64(Double(cWkTok) * 0.03),
                "steps": max(4, Int((198.0 * scale).rounded())),
                "tokens_per_1pct": Int64(572_200),
                "calibrated_total_tokens": Int64(57_220_000),
                "reset_count": range == "today" ? 0 : 1
            ],
            [
                "bucket": "gemini_4_argon",
                "pool": "argon",
                "quota_pct_consumed": argPct,
                "tokens_consumed": argTok,
                "input_tokens": Int64(Double(argTok) * 0.20),
                "output_tokens": Int64(Double(argTok) * 0.10),
                "cache_read_tokens": Int64(Double(argTok) * 0.66),
                "thinking_tokens": Int64(Double(argTok) * 0.04),
                "steps": max(2, Int((46.0 * scale).rounded())),
                "tokens_per_1pct": Int64(220_500),
                "calibrated_total_tokens": Int64(22_050_000),
                "reset_count": range == "today" ? 0 : 1
            ]
        ]

        let accUltraTok = Int64(Double(totalTokens) * 0.62)
        let accProTok = Int64(Double(totalTokens) * 0.31)
        let accFreeTok = max(0, totalTokens - accUltraTok - accProTok)

        func modelDict(_ name: String, _ pool: String, _ tokens: Int64, _ stepsCount: Int, _ cost: Double) -> [String: Any] {
            let inp = Int64(Double(tokens) * 0.21)
            let out = Int64(Double(tokens) * 0.11)
            let cache = Int64(Double(tokens) * 0.65)
            let think = max(0, tokens - inp - out - cache)
            return [
                "model": name,
                "pool": pool,
                "total_tokens": tokens,
                "input_tokens": inp,
                "output_tokens": out,
                "cache_read_tokens": cache,
                "thinking_tokens": think,
                "steps": max(1, stepsCount),
                "cost_usd": cost
            ]
        }

        func accountBucketDict(_ bucket: String, _ pool: String, _ pct: Double, _ tokens: Int64, _ per1: Int64, _ resets: Int) -> [String: Any] {
            [
                "bucket": bucket,
                "pool": pool,
                "quota_pct_consumed": pct,
                "tokens_consumed": tokens,
                "tokens_per_1pct": per1,
                "reset_count": resets
            ]
        }

        let ultraModels: [[String: Any]] = [
            modelDict("gemini-4-neon-high", "gemini", Int64(Double(accUltraTok) * 0.48), Int(Double(totalSteps) * 0.28), scaledDouble(11.20)),
            modelDict("claude-opus-4-6-thinking", "claude", Int64(Double(accUltraTok) * 0.36), Int(Double(totalSteps) * 0.22), scaledDouble(12.10)),
            modelDict("gemini-4-argon", "argon", Int64(Double(accUltraTok) * 0.16), Int(Double(totalSteps) * 0.10), scaledDouble(3.10))
        ]
        let ultraBuckets: [[String: Any]] = [
            accountBucketDict("gemini_5h", "gemini", scaledPct(38.2), Int64(Double(g5hTok) * 0.62), 298_400, max(1, rangeResets - 3)),
            accountBucketDict("claude_5h", "claude", scaledPct(44.6), Int64(Double(c5hTok) * 0.58), 190_500, 1)
        ]
        let ultraAccount: [String: Any] = [
            "account_key": "alex@antigravity.dev",
            "account_id": "acc-ultra",
            "account_email": "alex@antigravity.dev",
            "total_tokens": accUltraTok,
            "input_tokens": Int64(Double(accUltraTok) * 0.21),
            "output_tokens": Int64(Double(accUltraTok) * 0.11),
            "cache_read_tokens": Int64(Double(accUltraTok) * 0.65),
            "thinking_tokens": Int64(Double(accUltraTok) * 0.03),
            "steps": max(6, Int(Double(totalSteps) * 0.60)),
            "cost_usd": scaledDouble(26.40),
            "total_quota_pct": ((totalQuotaPct * 0.56) * 10.0).rounded() / 10.0,
            "reset_count": max(1, rangeResets - 2),
            "switch_in_count": max(1, Int((Double(rangeSwitches) * 0.5).rounded())),
            "switch_out_count": max(1, Int((Double(rangeSwitches) * 0.4).rounded())),
            "active_days": activeDays,
            "models": ultraModels,
            "buckets": ultraBuckets
        ]

        let proModels: [[String: Any]] = [
            modelDict("claude-sonnet-4-6", "claude", Int64(Double(accProTok) * 0.62), Int(Double(totalSteps) * 0.20), scaledDouble(8.90)),
            modelDict("gemini-3.5-pro", "gemini", Int64(Double(accProTok) * 0.38), Int(Double(totalSteps) * 0.12), scaledDouble(4.95))
        ]
        let proBuckets: [[String: Any]] = [
            accountBucketDict("claude_5h", "claude", scaledPct(33.6), Int64(Double(c5hTok) * 0.42), 183_100, 1),
            accountBucketDict("gemini_5h", "gemini", scaledPct(26.3), Int64(Double(g5hTok) * 0.38), 266_200, 1)
        ]
        let proAccount: [String: Any] = [
            "account_key": "alex-work@antigravity.dev",
            "account_id": "acc-pro",
            "account_email": "alex-work@antigravity.dev",
            "total_tokens": accProTok,
            "input_tokens": Int64(Double(accProTok) * 0.23),
            "output_tokens": Int64(Double(accProTok) * 0.12),
            "cache_read_tokens": Int64(Double(accProTok) * 0.62),
            "thinking_tokens": Int64(Double(accProTok) * 0.03),
            "steps": max(4, Int(Double(totalSteps) * 0.32)),
            "cost_usd": scaledDouble(13.85),
            "total_quota_pct": ((totalQuotaPct * 0.34) * 10.0).rounded() / 10.0,
            "reset_count": 2,
            "switch_in_count": max(1, Int((Double(rangeSwitches) * 0.4).rounded())),
            "switch_out_count": max(1, Int((Double(rangeSwitches) * 0.4).rounded())),
            "active_days": max(1, activeDays - 1),
            "models": proModels,
            "buckets": proBuckets
        ]

        let freeModels: [[String: Any]] = [
            modelDict("gemini-3.5-flash", "gemini", accFreeTok, Int(Double(totalSteps) * 0.08), scaledDouble(2.60))
        ]
        let freeBuckets: [[String: Any]] = [
            accountBucketDict("gemini_weekly", "gemini", scaledPct(14.5), accFreeTok, 182_000, 0)
        ]
        let freeAccount: [String: Any] = [
            "account_key": "alex-lab@antigravity.dev",
            "account_id": "acc-free",
            "account_email": "alex-lab@antigravity.dev",
            "total_tokens": accFreeTok,
            "input_tokens": Int64(Double(accFreeTok) * 0.24),
            "output_tokens": Int64(Double(accFreeTok) * 0.13),
            "cache_read_tokens": Int64(Double(accFreeTok) * 0.60),
            "thinking_tokens": Int64(Double(accFreeTok) * 0.03),
            "steps": max(2, Int(Double(totalSteps) * 0.08)),
            "cost_usd": scaledDouble(2.60),
            "total_quota_pct": ((totalQuotaPct * 0.10) * 10.0).rounded() / 10.0,
            "reset_count": 0,
            "switch_in_count": 1,
            "switch_out_count": 1,
            "active_days": max(1, min(activeDays, 3)),
            "models": freeModels,
            "buckets": freeBuckets
        ]

        let accountsList: [[String: Any]] = [ultraAccount, proAccount, freeAccount]

        let allSwitches: [[String: Any]] = [
            [
                "id": "demo-sw-14",
                "timestamp_ms": nowMs - 2 * hourMs,
                "from_account_id": "acc-pro",
                "from_email": "alex-work@antigravity.dev",
                "to_account_id": "acc-ultra",
                "to_email": "alex@antigravity.dev",
                "trigger": "auto",
                "reason": "Claude 5h 剩余 8.4% 低于阈值 10%，空闲后自动切换至最高余额账号",
                "target_bucket": "claude_5h",
                "from_remaining_pct": 8.4,
                "to_remaining_pct": 94.2,
                "switch_index": 14
            ],
            [
                "id": "demo-sw-13",
                "timestamp_ms": nowMs - 7 * hourMs,
                "from_account_id": "acc-ultra",
                "from_email": "alex@antigravity.dev",
                "to_account_id": "acc-pro",
                "to_email": "alex-work@antigravity.dev",
                "trigger": "manual",
                "reason": "移动端手动切换备用账号",
                "target_bucket": "gemini_5h",
                "from_remaining_pct": 21.6,
                "to_remaining_pct": 86.0,
                "switch_index": 13
            ],
            [
                "id": "demo-sw-12",
                "timestamp_ms": nowMs - 1 * dayMs - 3 * hourMs,
                "from_account_id": "acc-free",
                "from_email": "alex-lab@antigravity.dev",
                "to_account_id": "acc-ultra",
                "to_email": "alex@antigravity.dev",
                "trigger": "external",
                "reason": "检测到桌面端 Cockpit 切换当前账号",
                "target_bucket": "gemini_weekly",
                "from_remaining_pct": 31.0,
                "to_remaining_pct": 91.5,
                "switch_index": 12
            ],
            [
                "id": "demo-sw-11",
                "timestamp_ms": nowMs - 2 * dayMs - 5 * hourMs,
                "from_account_id": "acc-ultra",
                "from_email": "alex@antigravity.dev",
                "to_account_id": "acc-free",
                "to_email": "alex-lab@antigravity.dev",
                "trigger": "manual",
                "reason": "切至实验号跑批量脚本",
                "from_remaining_pct": 63.0,
                "to_remaining_pct": 88.5,
                "switch_index": 11
            ],
            [
                "id": "demo-sw-10",
                "timestamp_ms": nowMs - 4 * dayMs - 2 * hourMs,
                "from_account_id": "acc-pro",
                "from_email": "alex-work@antigravity.dev",
                "to_account_id": "acc-ultra",
                "to_email": "alex@antigravity.dev",
                "trigger": "auto",
                "reason": "Gemini 5h 低于 10% 阈值自动切号",
                "target_bucket": "gemini_5h",
                "from_remaining_pct": 6.2,
                "to_remaining_pct": 98.0,
                "switch_index": 10
            ]
        ]

        let allResets: [[String: Any]] = [
            [
                "id": "demo-rst-11",
                "timestamp_ms": nowMs - 3 * hourMs,
                "account_id": "acc-ultra",
                "account_email": "alex@antigravity.dev",
                "bucket": "gemini_5h",
                "reset_kind": "scheduled",
                "before_pct": 14.2,
                "after_pct": 100.0,
                "prior_window_used_pct": 85.8,
                "prior_window_tokens": Int64(24_510_000),
                "prior_window_input": Int64(5_210_000),
                "prior_window_output": Int64(2_690_000),
                "prior_window_cache": Int64(15_940_000),
                "prior_window_steps": 112
            ],
            [
                "id": "demo-rst-10",
                "timestamp_ms": nowMs - 6 * hourMs,
                "account_id": "acc-pro",
                "account_email": "alex-work@antigravity.dev",
                "bucket": "claude_5h",
                "reset_kind": "bonus_early",
                "before_pct": 19.5,
                "after_pct": 100.0,
                "prior_window_used_pct": 80.5,
                "prior_window_tokens": Int64(15_080_000),
                "prior_window_input": Int64(3_420_000),
                "prior_window_output": Int64(1_810_000),
                "prior_window_cache": Int64(9_350_000),
                "prior_window_steps": 84
            ],
            [
                "id": "demo-rst-9",
                "timestamp_ms": nowMs - 1 * dayMs - 4 * hourMs,
                "account_id": "acc-ultra",
                "account_email": "alex@antigravity.dev",
                "bucket": "claude_5h",
                "reset_kind": "rebound",
                "before_pct": 52.0,
                "after_pct": 74.5,
                "prior_window_used_pct": 48.0,
                "prior_window_tokens": Int64(9_120_000),
                "prior_window_input": Int64(2_040_000),
                "prior_window_output": Int64(1_120_000),
                "prior_window_cache": Int64(5_680_000),
                "prior_window_steps": 49
            ],
            [
                "id": "demo-rst-8",
                "timestamp_ms": nowMs - 3 * dayMs - 1 * hourMs,
                "account_id": "acc-ultra",
                "account_email": "alex@antigravity.dev",
                "bucket": "gemini_weekly",
                "reset_kind": "scheduled",
                "before_pct": 26.8,
                "after_pct": 100.0,
                "prior_window_used_pct": 73.2,
                "prior_window_tokens": Int64(69_340_000),
                "prior_window_input": Int64(14_600_000),
                "prior_window_output": Int64(7_620_000),
                "prior_window_cache": Int64(45_070_000),
                "prior_window_steps": 318
            ],
            [
                "id": "demo-rst-7",
                "timestamp_ms": nowMs - 5 * dayMs - 6 * hourMs,
                "account_id": "acc-pro",
                "account_email": "alex-work@antigravity.dev",
                "bucket": "gemini_4_argon",
                "reset_kind": "scheduled",
                "before_pct": 11.0,
                "after_pct": 100.0,
                "prior_window_used_pct": 89.0,
                "prior_window_tokens": Int64(19_620_000),
                "prior_window_input": Int64(3_920_000),
                "prior_window_output": Int64(1_960_000),
                "prior_window_cache": Int64(12_950_000),
                "prior_window_steps": 92
            ]
        ]

        let visibleSwitches = Array((range == "today" ? Array(allSwitches.prefix(2)) : allSwitches).prefix(max(1, limit)))
        let visibleResets = Array((range == "today" ? Array(allResets.prefix(2)) : allResets).prefix(max(1, limit)))

        var payload: [String: Any] = [
            "range": range,
            "updated_at": nowMs,
            "summary": [
                "total_tokens": totalTokens,
                "input_tokens": inputTokens,
                "output_tokens": outputTokens,
                "cache_read_tokens": cacheReadTokens,
                "thinking_tokens": thinkingTokens,
                "total_steps": totalSteps,
                "total_cost_usd": totalCostUsd,
                "total_quota_pct": totalQuotaPct,
                "account_count": accountsList.count,
                "active_days": activeDays,
                "total_switches": rangeSwitches,
                "total_resets": rangeResets
            ],
            "switch_stats": [
                "total_count": 14,
                "manual_count": 6,
                "auto_count": 6,
                "external_count": 2,
                "range_count": rangeSwitches,
                "last_switch_at": nowMs - 2 * hourMs,
                "last_from_email": "alex-work@antigravity.dev",
                "last_to_email": "alex@antigravity.dev"
            ],
            "reset_stats": [
                "total_count": 11,
                "scheduled_count": 7,
                "bonus_count": 2,
                "rebound_count": 2,
                "range_count": rangeResets,
                "last_reset_at": nowMs - 3 * hourMs
            ],
            "accounts": accountsList,
            "buckets": globalBuckets,
            "daily": [],
            "switches": visibleSwitches,
            "resets": visibleResets
        ]
        if let accountFilter, !accountFilter.isEmpty {
            payload["account_filter"] = accountFilter
        }
        return payload
    }
}

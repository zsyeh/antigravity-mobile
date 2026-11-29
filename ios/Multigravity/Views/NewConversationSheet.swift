import SwiftUI

public struct NewConversationSheet: View {
    @Environment(\.dismiss) private var dismiss
    
    public var activeFolder: ConversationFolder?
    public var onSelectProject: ((ProjectItem) -> Void)?
    public var onStartChatInFolder: ((ConversationFolder) -> Void)?
    public var onCategoryCreated: ((ConversationFolder, Bool) -> Void)?
    public var onCreated: ((String, ConversationItem) -> Void)?
    
    @State private var folderStore = ConversationFolderStore.shared
    @State private var projects: [ProjectItem]
    @State private var isLoading: Bool
    @State private var errorMessage: String? = nil
    @State private var editingAliasProject: ProjectItem? = nil
    @State private var aliasInputText: String = ""
    @State private var showClonePage: Bool = false
    @State private var showAddWorkspacePage: Bool = false
    @State private var isCreatingWorktree: Bool = false
    @State private var showInlineCategoryCreator: Bool = false
    @State private var newCategoryName: String = ""
    @State private var newCategoryColor: String = "indigo"
    @State private var newCategoryIcon: String = "folder.fill"
    @State private var showWorkspacesSection: Bool = false
    @FocusState private var isCategoryNameFocused: Bool
    
    public init(
        activeFolder: ConversationFolder? = nil,
        onSelectProject: ((ProjectItem) -> Void)? = nil,
        onStartChatInFolder: ((ConversationFolder) -> Void)? = nil,
        onCategoryCreated: ((ConversationFolder, Bool) -> Void)? = nil,
        onCreated: ((String, ConversationItem) -> Void)? = nil
    ) {
        self.activeFolder = activeFolder
        self.onSelectProject = onSelectProject
        self.onStartChatInFolder = onStartChatInFolder
        self.onCategoryCreated = onCategoryCreated
        self.onCreated = onCreated
        let cached = ProjectCacheManager.shared.loadProjects()
        _projects = State(initialValue: cached)
        _isLoading = State(initialValue: cached.isEmpty)
        _showWorkspacesSection = State(initialValue: ConversationFolderStore.shared.folders.isEmpty)
    }
    
    private var workspaceProjects: [ProjectItem] {
        projects.filter { !$0.isPureChat }
    }

    private var pureChatSessionCount: Int {
        projects.first(where: { $0.isPureChat })?.sessionCount ?? 0
    }

    public var body: some View {
        NavigationStack {
            VStack(spacing: 0) {
                // Header description
                HStack(spacing: 8) {
                    Text("新建对话或管理虚拟分类（无需绑定 Linux 本地文件夹）")
                        .font(.system(size: 12.5, weight: .medium))
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                        .minimumScaleFactor(0.85)
                    Spacer(minLength: 4)
                    if !folderStore.folders.isEmpty {
                        Text("\(folderStore.folders.count) 个分类")
                            .font(.system(size: 12))
                            .foregroundColor(.secondary)
                            .lineLimit(1)
                            .fixedSize(horizontal: true, vertical: false)
                    }
                }
                .padding(.horizontal, 20)
                .padding(.top, 14)
                .padding(.bottom, 8)
                
                if let err = errorMessage {
                    HStack(spacing: 8) {
                        Image(systemName: "exclamationmark.triangle.fill")
                            .foregroundColor(.orange)
                            .font(.system(size: 13))
                        Text(err)
                            .font(.system(size: 12.5))
                            .foregroundColor(.primary)
                            .lineLimit(2)
                        Spacer()
                    }
                    .padding(.horizontal, 14)
                    .padding(.vertical, 8)
                    .background(Color.orange.opacity(0.12))
                    .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                    .padding(.horizontal, 16)
                    .padding(.bottom, 6)
                }
                
                // Vertical cards list
                ScrollView(.vertical, showsIndicators: true) {
                    LazyVStack(spacing: 10) {
                        // 1. 当前分类快捷新建对话（如果在某个自定义分类下点击 +）
                        if let currentFolder = activeFolder {
                            activeFolderChatCard(currentFolder)
                        }

                        // 2. 顶部核心动作：新建纯对话 + 新建虚拟分类
                        chatCard
                        createCategoryCard

                        if showInlineCategoryCreator {
                            inlineCategoryCreatorPanel
                                .transition(.opacity.combined(with: .move(edge: .top)))
                        }

                        // 3. 在已有分类下新建对话（完全虚拟分类，不依赖 Linux 文件夹）
                        let otherFolders = folderStore.folders.filter { $0.id != activeFolder?.id }
                        if !otherFolders.isEmpty {
                            sectionHeader(
                                title: String(localized: "在已有分类下新建对话"),
                                subtitle: String(localized: "点击分类直接发起该分类下的新对话")
                            )
                            ForEach(otherFolders) { folder in
                                categoryNewChatCard(for: folder)
                            }
                        }

                        // 4. 关联宿主机代码工作区（可选折叠区块，不再强耦合为分类方式）
                        Button {
                            UIImpactFeedbackGenerator(style: .light).impactOccurred()
                            withAnimation(.spring(response: 0.28, dampingFraction: 0.86)) {
                                showWorkspacesSection.toggle()
                            }
                        } label: {
                            HStack(spacing: 8) {
                                Image(systemName: "terminal")
                                    .font(.system(size: 12.5, weight: .semibold))
                                    .foregroundColor(.secondary)
                                Text("关联宿主机代码工作区（可选）")
                                    .font(.system(size: 13, weight: .semibold))
                                    .foregroundColor(.secondary)
                                if !workspaceProjects.isEmpty {
                                    Text("\(workspaceProjects.count)")
                                        .font(.system(size: 11, weight: .semibold))
                                        .foregroundColor(.secondary)
                                        .padding(.horizontal, 6)
                                        .padding(.vertical, 1.5)
                                        .background(Color.secondary.opacity(0.12), in: Capsule())
                                }
                                Spacer()
                                Image(systemName: showWorkspacesSection ? "chevron.up" : "chevron.down")
                                    .font(.system(size: 11.5, weight: .semibold))
                                    .foregroundColor(.secondary)
                            }
                            .padding(.horizontal, 6)
                            .padding(.top, 10)
                            .padding(.bottom, 2)
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)

                        if showWorkspacesSection {
                            if isLoading && workspaceProjects.isEmpty {
                                VStack(spacing: 12) {
                                    ProgressView()
                                        .scaleEffect(1.0)
                                    Text("正在拉取工作区列表...")
                                        .font(.system(size: 12.5))
                                        .foregroundColor(.secondary)
                                }
                                .frame(maxWidth: .infinity)
                                .padding(.vertical, 20)
                            } else {
                                ForEach(workspaceProjects) { project in
                                    projectCard(for: project)
                                }
                            }

                            RemoteSSHSectionView {
                                Task {
                                    await refreshProjectsInBackground()
                                }
                            }
                        }
                    }
                    .padding(.horizontal, 16)
                    .padding(.top, 4)
                    .padding(.bottom, 24)
                }
            }
            .navigationTitle("新建对话 / 分类")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button {
                        showClonePage = true
                    } label: {
                        Image("file_icon_github")
                            .renderingMode(.template)
                            .resizable()
                            .aspectRatio(contentMode: .fit)
                            .frame(width: 25, height: 25)
                    }
                    .disabled(isCreatingWorktree)
                    .accessibilityLabel("克隆 GitHub 仓库")
                }

                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        showAddWorkspacePage = true
                    } label: {
                        if isCreatingWorktree {
                            ProgressView()
                                .scaleEffect(0.8)
                        } else {
                            Image(systemName: "plus")
                                .font(.system(size: 16, weight: .semibold))
                        }
                    }
                    .disabled(isCreatingWorktree)
                    .accessibilityLabel("添加本地工作区")
                }
            }
            .navigationDestination(isPresented: $showClonePage) {
                CloneGitHubRepoView(
                    onProjectReady: { created in
                        handleNewProjectRegistered(created)
                    },
                    onStartConversation: { project in
                        selectProject(for: project)
                    }
                )
            }
            .navigationDestination(isPresented: $showAddWorkspacePage) {
                AddLocalWorkspaceView(
                    onProjectReady: { created in
                        handleNewProjectRegistered(created)
                    },
                    onStartConversation: { project in
                        selectProject(for: project)
                    }
                )
            }
            .presentationDragIndicator(.visible)
        }
        .presentationDragIndicator(.visible)
        .task {
            await refreshProjectsInBackground()
        }
        .alert("设置工作区备注", isPresented: Binding(
            get: { editingAliasProject != nil },
            set: { if !$0 { editingAliasProject = nil } }
        )) {
            TextField("输入中文备注（留空恢复默认）", text: $aliasInputText)
            Button("取消", role: .cancel) { editingAliasProject = nil }
            Button("保存") {
                if let project = editingAliasProject {
                    saveAlias(aliasInputText, for: project)
                }
                editingAliasProject = nil
            }
        } message: {
            Text("原文件夹：\(editingAliasProject?.name ?? "")")
        }
    }
    
    private func sectionHeader(title: String, subtitle: String? = nil) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(title)
                .font(.system(size: 13, weight: .semibold))
                .foregroundColor(.secondary)
            if let subtitle, !subtitle.isEmpty {
                Text(subtitle)
                    .font(.system(size: 11.5))
                    .foregroundColor(.secondary.opacity(0.8))
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 4)
        .padding(.top, 8)
        .padding(.bottom, 2)
    }

    private func activeFolderChatCard(_ folder: ConversationFolder) -> some View {
        Button {
            startChat(in: folder)
        } label: {
            HStack(spacing: 14) {
                ZStack {
                    Circle()
                        .fill(folder.tintColor.opacity(0.18))
                        .frame(width: 42, height: 42)
                    Image(systemName: folder.resolvedIcon)
                        .font(.system(size: 16, weight: .semibold))
                        .foregroundColor(folder.tintColor)
                }

                VStack(alignment: .leading, spacing: 3) {
                    HStack(spacing: 6) {
                        Text("在「\(folder.name)」中新建对话")
                            .font(.system(size: 15.5, weight: .semibold))
                            .foregroundColor(.primary)
                            .lineLimit(1)
                        Text("当前分类")
                            .font(.system(size: 10.5, weight: .bold))
                            .foregroundColor(.white)
                            .padding(.horizontal, 6.5)
                            .padding(.vertical, 2)
                            .background(folder.tintColor, in: Capsule())
                            .fixedSize()
                    }
                    Text("直接发起新对话并自动归入此分类，无需绑定本地目录")
                        .font(.system(size: 11.5))
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                }

                Spacer()

                Image(systemName: "plus.circle.fill")
                    .font(.system(size: 20, weight: .semibold))
                    .foregroundColor(folder.tintColor)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 12)
            .background(folder.tintColor.opacity(0.08))
            .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 14, style: .continuous)
                    .stroke(folder.tintColor.opacity(0.35), lineWidth: 1.2)
            )
        }
        .buttonStyle(.plain)
    }

    private var createCategoryCard: some View {
        Button {
            UIImpactFeedbackGenerator(style: .light).impactOccurred()
            withAnimation(.spring(response: 0.28, dampingFraction: 0.85)) {
                showInlineCategoryCreator.toggle()
            }
            if showInlineCategoryCreator {
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.1) {
                    isCategoryNameFocused = true
                }
            }
        } label: {
            HStack(spacing: 14) {
                ZStack {
                    Circle()
                        .fill(Color.teal.opacity(0.14))
                        .frame(width: 42, height: 42)
                    Image(systemName: "folder.badge.plus")
                        .font(.system(size: 16, weight: .semibold))
                        .foregroundColor(.teal)
                }

                VStack(alignment: .leading, spacing: 3) {
                    Text("新建分类")
                        .font(.system(size: 15.5, weight: .semibold))
                        .foregroundColor(.primary)
                    Text("创建独立虚拟分类（如：考研、日常、灵感），不依赖宿主机文件夹")
                        .font(.system(size: 11.5))
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                }

                Spacer()

                Image(systemName: showInlineCategoryCreator ? "chevron.up" : "plus")
                    .font(.system(size: 13, weight: .semibold))
                    .foregroundColor(.teal)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 12)
            .background(Color(uiColor: .secondarySystemBackground))
            .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 14, style: .continuous)
                    .stroke(Color.teal.opacity(showInlineCategoryCreator ? 0.4 : 0.2), lineWidth: 1)
            )
        }
        .buttonStyle(.plain)
    }

    private var inlineCategoryCreatorPanel: some View {
        let tint = ConversationFolderStyle.color(for: newCategoryColor)
        let trimmed = newCategoryName.trimmingCharacters(in: .whitespacesAndNewlines)
        return VStack(alignment: .leading, spacing: 12) {
            HStack(spacing: 10) {
                Image(systemName: newCategoryIcon)
                    .font(.system(size: 15, weight: .semibold))
                    .foregroundColor(tint)
                    .frame(width: 28, height: 28)
                    .background(tint.opacity(0.14), in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                TextField("输入分类名称（例如：工作、学习、日常）", text: $newCategoryName)
                    .font(.system(size: 14.5))
                    .focused($isCategoryNameFocused)
                    .textInputAutocapitalization(.never)
                    .submitLabel(.done)
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 9)
            .background(Color(uiColor: .tertiarySystemBackground), in: RoundedRectangle(cornerRadius: 10, style: .continuous))

            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: 10) {
                    ForEach(ConversationFolderStyle.colorOptions) { opt in
                        Button {
                            UIImpactFeedbackGenerator(style: .light).impactOccurred()
                            newCategoryColor = opt.key
                        } label: {
                            ZStack {
                                Circle()
                                    .fill(opt.color)
                                    .frame(width: 24, height: 24)
                                if newCategoryColor == opt.key {
                                    Image(systemName: "checkmark")
                                        .font(.system(size: 10.5, weight: .bold))
                                        .foregroundColor(.white)
                                }
                            }
                            .padding(2)
                            .overlay(
                                Circle()
                                    .stroke(newCategoryColor == opt.key ? opt.color : Color.clear, lineWidth: 1.8)
                            )
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(.vertical, 2)
            }

            HStack(spacing: 10) {
                Button {
                    createInlineCategory(startChatImmediately: false)
                } label: {
                    Text("仅创建分类")
                        .font(.system(size: 13.5, weight: .semibold))
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, 9)
                }
                .buttonStyle(.bordered)
                .tint(tint)
                .disabled(trimmed.isEmpty || folderStore.folders.count >= ConversationFolderStore.maxFolders)

                Button {
                    createInlineCategory(startChatImmediately: true)
                } label: {
                    Text("创建并新建对话")
                        .font(.system(size: 13.5, weight: .semibold))
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, 9)
                }
                .buttonStyle(.borderedProminent)
                .tint(tint)
                .disabled(trimmed.isEmpty || folderStore.folders.count >= ConversationFolderStore.maxFolders)
            }
        }
        .padding(14)
        .background(Color(uiColor: .secondarySystemBackground))
        .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 14, style: .continuous)
                .stroke(tint.opacity(0.28), lineWidth: 1)
        )
    }

    private func categoryNewChatCard(for folder: ConversationFolder) -> some View {
        Button {
            startChat(in: folder)
        } label: {
            HStack(spacing: 12) {
                ZStack {
                    Circle()
                        .fill(folder.tintColor.opacity(0.14))
                        .frame(width: 38, height: 38)
                    Image(systemName: folder.resolvedIcon)
                        .font(.system(size: 15, weight: .semibold))
                        .foregroundColor(folder.tintColor)
                }

                VStack(alignment: .leading, spacing: 2) {
                    Text(folder.name)
                        .font(.system(size: 15, weight: .semibold))
                        .foregroundColor(.primary)
                        .lineLimit(1)
                    Text(folder.conversationIds.isEmpty ? "在此分类下新建对话" : "\(folder.conversationIds.count) 条会话 · 点击新建对话")
                        .font(.system(size: 11.5))
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                }

                Spacer()

                HStack(spacing: 4) {
                    Image(systemName: "plus")
                        .font(.system(size: 11, weight: .bold))
                    Text("新对话")
                        .font(.system(size: 12, weight: .semibold))
                }
                .foregroundColor(folder.tintColor)
                .padding(.horizontal, 9)
                .padding(.vertical, 5)
                .background(folder.tintColor.opacity(0.12), in: Capsule())
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 10)
            .background(Color(uiColor: .secondarySystemBackground))
            .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
        }
        .buttonStyle(.plain)
    }

    private func createInlineCategory(startChatImmediately: Bool) {
        let trimmed = newCategoryName.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        UIImpactFeedbackGenerator(style: .medium).impactOccurred()
        guard let created = folderStore.createFolder(
            name: trimmed,
            icon: newCategoryIcon,
            color: newCategoryColor
        ) else { return }
        newCategoryName = ""
        showInlineCategoryCreator = false
        dismiss()
        if let onCategoryCreated {
            onCategoryCreated(created, startChatImmediately)
        } else if startChatImmediately {
            onStartChatInFolder?(created)
        }
    }

    private func startChat(in folder: ConversationFolder) {
        UIImpactFeedbackGenerator(style: .medium).impactOccurred()
        dismiss()
        if let onStartChatInFolder {
            onStartChatInFolder(folder)
        } else {
            onSelectProject?(.pureChat)
        }
    }

    private var chatCard: some View {
        Button {
            selectProject(for: .pureChat)
        } label: {
            HStack(spacing: 14) {
                ZStack {
                    Circle()
                        .fill(Color.indigo.opacity(0.14))
                        .frame(width: 42, height: 42)
                    Image(systemName: "bubble.left.and.bubble.right.fill")
                        .font(.system(size: 16, weight: .semibold))
                        .foregroundColor(.indigo)
                }
                
                VStack(alignment: .leading, spacing: 3) {
                    HStack(spacing: 6) {
                        Text("Chat")
                            .font(.system(size: 15.5, weight: .semibold))
                            .foregroundColor(.primary)
                            .lineLimit(1)
                        
                        if pureChatSessionCount > 0 {
                            Text("\(pureChatSessionCount) 会话")
                                .font(.system(size: 10.5, weight: .semibold))
                                .foregroundColor(.indigo)
                                .padding(.horizontal, 6)
                                .padding(.vertical, 2)
                                .background(Color.indigo.opacity(0.12))
                                .clipShape(Capsule())
                                .lineLimit(1)
                                .fixedSize(horizontal: true, vertical: false)
                                .layoutPriority(1)
                        } else {
                            Text("新对话")
                                .font(.system(size: 10.5, weight: .semibold))
                                .foregroundColor(.indigo)
                                .padding(.horizontal, 6)
                                .padding(.vertical, 2)
                                .background(Color.indigo.opacity(0.12))
                                .clipShape(Capsule())
                                .lineLimit(1)
                                .fixedSize(horizontal: true, vertical: false)
                                .layoutPriority(1)
                        }
                    }
                    
                    Text("不关联任何工作区")
                        .font(.system(size: 11.5))
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                }
                
                Spacer()
                
                Image(systemName: "chevron.right")
                    .font(.system(size: 12.5, weight: .semibold))
                    .foregroundColor(Color(uiColor: .tertiaryLabel))
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 12)
            .background(Color(uiColor: .secondarySystemBackground))
            .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 14, style: .continuous)
                    .stroke(Color.indigo.opacity(0.2), lineWidth: 1)
            )
        }
        .buttonStyle(.plain)
    }
    
    private func projectCard(for project: ProjectItem) -> some View {
        HStack(spacing: 14) {
                ZStack {
                    Circle()
                        .fill(Color.accentColor.opacity(0.12))
                        .frame(width: 42, height: 42)
                    Image(systemName: project.isWorkspace ? "briefcase.fill" : "folder.fill")
                        .font(.system(size: 17))
                        .foregroundColor(.accentColor)
                }
                
                VStack(alignment: .leading, spacing: 3) {
                    HStack(spacing: 6) {
                        Text(project.displayName)
                            .font(.system(size: 15.5, weight: .semibold))
                            .foregroundColor(.primary)
                            .lineLimit(1)
                            .truncationMode(.tail)
                        
                        if project.sessionCount > 0 {
                            Text("\(project.sessionCount) 会话")
                                .font(.system(size: 10.5, weight: .semibold))
                                .foregroundColor(.secondary)
                                .padding(.horizontal, 6)
                                .padding(.vertical, 2)
                                .background(Color.secondary.opacity(0.12))
                                .clipShape(Capsule())
                                .lineLimit(1)
                                .fixedSize(horizontal: true, vertical: false)
                                .layoutPriority(1)
                        }
                    }
                    
                    Text(project.hasCustomAlias ? "\(project.name) · \(project.path)" : project.path)
                        .font(.system(size: 11, design: .monospaced))
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                }
                
                Spacer()
                
                Image(systemName: "chevron.right")
                    .font(.system(size: 12.5, weight: .semibold))
                    .foregroundColor(Color(uiColor: .tertiaryLabel))
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 12)
            .background(Color(uiColor: .secondarySystemBackground))
            .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
            .contentShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
            .onTapGesture {
                selectProject(for: project)
            }
            .contextMenu {
                Button {
                    startWorktreeSession(for: project)
                } label: {
                    Label("在独立 Worktree 开启会话", systemImage: "arrow.triangle.branch")
                }

                Button {
                    aliasInputText = project.alias ?? AppSettings.shared.workspaceNote(for: project.path.isEmpty ? project.uri : project.path)
                    editingAliasProject = project
                } label: {
                    Label("设置工作区备注", systemImage: "pencil")
                }
            }
    }

    private func startWorktreeSession(for project: ProjectItem) {
        guard let url = AppSettings.shared.gatewayURL, !isCreatingWorktree else { return }
        let wsPath = project.path.isEmpty ? project.uri : project.path
        let repoUri = project.uri.isEmpty ? (wsPath.hasPrefix("/") ? "file://\(wsPath)" : wsPath) : project.uri
        isCreatingWorktree = true
        UIImpactFeedbackGenerator(style: .medium).impactOccurred()
        Task {
            defer { isCreatingWorktree = false }
            do {
                let resp = try await APIClient.shared.createWorktreeSession(
                    repoUri: repoUri,
                    workspacePath: wsPath,
                    startSession: true,
                    baseURL: url
                )
                if let cid = resp.cascadeId, !cid.isEmpty {
                    dismiss()
                    NotificationCenter.default.post(name: .openConversationById, object: cid)
                } else if let err = resp.error, !err.isEmpty {
                    errorMessage = err
                } else {
                    await refreshProjectsInBackground()
                }
            } catch {
                errorMessage = String(localized: "创建 Worktree 失败: \(error.localizedDescription)")
            }
        }
    }

    private func handleNewProjectRegistered(_ created: ProjectItem) {
        withAnimation(.easeInOut(duration: 0.2)) {
            projects.removeAll {
                $0.id == created.id ||
                $0.uri == created.uri ||
                (!created.path.isEmpty && $0.path == created.path)
            }
            projects.insert(created, at: 0)
        }
        ProjectCacheManager.shared.saveProjects(projects)
        Task {
            await refreshProjectsInBackground()
        }
    }
    
    private func saveAlias(_ text: String, for project: ProjectItem) {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        let newAlias: String? = trimmed.isEmpty ? nil : trimmed
        let targetPath = project.path.isEmpty ? project.uri : project.path
        AppSettings.shared.setWorkspaceNote(trimmed, for: targetPath)
        
        // Optimistic local update + cache
        projects = projects.map { item in
            var copy = item
            let itemPath = item.path.isEmpty ? item.uri : item.path
            if itemPath == targetPath || item.id == project.id {
                copy.alias = newAlias
            }
            return copy
        }
        ProjectCacheManager.shared.saveProjects(projects)
        
        guard let url = AppSettings.shared.gatewayURL else { return }
        Task {
            do {
                try await APIClient.shared.updateProjectAlias(path: targetPath, alias: trimmed, baseURL: url)
            } catch {
                errorMessage = String(localized: "同步工作区备注失败: \(error.localizedDescription)")
            }
        }
    }
    
    private func selectProject(for project: ProjectItem) {
        UIImpactFeedbackGenerator(style: .medium).impactOccurred()
        dismiss()
        onSelectProject?(project)
    }
    
    /// Asynchronously refreshes the project list in background without blocking the UI
    private func refreshProjectsInBackground() async {
        guard let url = AppSettings.shared.gatewayURL else {
            if projects.isEmpty {
                errorMessage = String(localized: "请先在设置中配置有效网关地址")
                isLoading = false
            }
            return
        }
        
        do {
            let fetched = try await APIClient.shared.fetchProjects(baseURL: url)
            if !fetched.isEmpty {
                if fetched != projects {
                    withAnimation(.easeInOut(duration: 0.2)) {
                        self.projects = fetched
                    }
                }
                ProjectCacheManager.shared.saveProjects(fetched)
            }
            isLoading = false
            errorMessage = nil
        } catch {
            if projects.isEmpty {
                errorMessage = String(localized: "拉取项目列表失败: \(error.localizedDescription)")
            }
            isLoading = false
        }
    }
}

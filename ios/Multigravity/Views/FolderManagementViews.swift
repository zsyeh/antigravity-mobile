import SwiftUI
import UIKit

// MARK: - 顶部横向文件夹标签栏（类似 Telegram，常驻「全部 / 自定义文件夹 / 工作区」）

public struct ConversationFolderBarView: View {
    public let selectedFilter: ConversationListViewModel.WorkspaceFilter?
    public let allStats: ConversationListViewModel.FolderTabStats
    public let customFolders: [ConversationFolder]
    public let workspaceOptions: [ConversationListViewModel.WorkspaceFilterOption]
    public let statsProvider: (ConversationListViewModel.WorkspaceFilter) -> ConversationListViewModel.FolderTabStats
    public let onSelect: (ConversationListViewModel.WorkspaceFilter?) -> Void
    public let onManageFolders: () -> Void
    public let onEditCustomFolder: (ConversationFolder) -> Void
    public let onDeleteCustomFolder: (ConversationFolder) -> Void
    public let onCreateFolderFromWorkspace: (String) -> Void
    public let onNewChatInCustomFolder: ((ConversationFolder) -> Void)?

    @Environment(\.colorScheme) private var colorScheme

    public init(
        selectedFilter: ConversationListViewModel.WorkspaceFilter?,
        allStats: ConversationListViewModel.FolderTabStats,
        customFolders: [ConversationFolder],
        workspaceOptions: [ConversationListViewModel.WorkspaceFilterOption],
        statsProvider: @escaping (ConversationListViewModel.WorkspaceFilter) -> ConversationListViewModel.FolderTabStats,
        onSelect: @escaping (ConversationListViewModel.WorkspaceFilter?) -> Void,
        onManageFolders: @escaping () -> Void,
        onEditCustomFolder: @escaping (ConversationFolder) -> Void,
        onDeleteCustomFolder: @escaping (ConversationFolder) -> Void,
        onCreateFolderFromWorkspace: @escaping (String) -> Void,
        onNewChatInCustomFolder: ((ConversationFolder) -> Void)? = nil
    ) {
        self.selectedFilter = selectedFilter
        self.allStats = allStats
        self.customFolders = customFolders
        self.workspaceOptions = workspaceOptions
        self.statsProvider = statsProvider
        self.onSelect = onSelect
        self.onManageFolders = onManageFolders
        self.onEditCustomFolder = onEditCustomFolder
        self.onDeleteCustomFolder = onDeleteCustomFolder
        self.onCreateFolderFromWorkspace = onCreateFolderFromWorkspace
        self.onNewChatInCustomFolder = onNewChatInCustomFolder
    }

    private func scrollAnchorID(for filter: ConversationListViewModel.WorkspaceFilter?) -> String {
        guard let filter else { return "__all__" }
        switch filter {
        case .codexRelay:
            return "__codex_relay__"
        case .starred:
            return "__starred__"
        case .ungrouped:
            return "__ungrouped__"
        case .workspace(let name):
            return "ws:\(name)"
        case .customFolder(let id):
            return "fld:\(id)"
        case .archived:
            return "__archived__"
        }
    }

    public var body: some View {
        HStack(spacing: 0) {
            ScrollViewReader { proxy in
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: 7) {
                        // 1. 全部
                        folderPill(
                            id: "__all__",
                            title: String(localized: "全部"),
                            icon: "tray.full.fill",
                            tint: .indigo,
                            isMonospaced: false,
                            isScheduledTask: false,
                            isSelected: selectedFilter == nil,
                            stats: allStats
                        ) {
                            onSelect(nil)
                        }

                        // 2. Codex Relay（本机 Codex 对话读取与接力）
                        folderPill(
                            id: "__codex_relay__",
                            title: "Codex Relay",
                            icon: "arrow.triangle.2.circlepath.circle.fill",
                            tint: .teal,
                            isMonospaced: false,
                            isScheduledTask: false,
                            isSelected: selectedFilter == .codexRelay,
                            stats: statsProvider(.codexRelay)
                        ) {
                            onSelect(.codexRelay)
                        }

                        // 3. 自定义分类（用户可排序、配色、改图标，完全独立于宿主机目录）
                        ForEach(customFolders) { folder in
                            let filter = ConversationListViewModel.WorkspaceFilter.customFolder(folder.id)
                            let stats = statsProvider(filter)
                            folderPill(
                                id: "fld:\(folder.id)",
                                title: folder.name,
                                icon: folder.resolvedIcon,
                                tint: folder.tintColor,
                                isMonospaced: false,
                                isScheduledTask: false,
                                isSelected: selectedFilter == filter,
                                stats: stats
                            ) {
                                onSelect(filter)
                            }
                            .contextMenu {
                                if let onNewChatInCustomFolder {
                                    Button {
                                        onNewChatInCustomFolder(folder)
                                    } label: {
                                        Label("在此分类新建对话", systemImage: "square.and.pencil")
                                    }
                                }
                                Button {
                                    onEditCustomFolder(folder)
                                } label: {
                                    Label("编辑分类", systemImage: "pencil")
                                }
                                Button(role: .destructive) {
                                    onDeleteCustomFolder(folder)
                                } label: {
                                    Label("删除分类", systemImage: "trash")
                                }
                            }
                        }

                        // 4. 分隔线（自定义分类与自动工作区之间）
                        if !workspaceOptions.isEmpty {
                            RoundedRectangle(cornerRadius: 1)
                                .fill(Color.primary.opacity(0.14))
                                .frame(width: 1, height: 16)
                                .padding(.horizontal, 2)
                        }

                        // 5. 自动工作区 / 星标 / 未分组 / 归档（不再展示不自然的 Chat 文件夹）
                        ForEach(workspaceOptions) { opt in
                            let filter = opt.filter
                            let stats = statsProvider(filter)
                            let iconName: String = {
                                switch filter {
                                case .starred: return "star.fill"
                                case .ungrouped: return "tray"
                                case .archived: return "archivebox.fill"
                                case .codexRelay: return "arrow.triangle.2.circlepath.circle.fill"
                                case .workspace, .customFolder: return "folder.fill"
                                }
                            }()
                            let tint: Color = {
                                switch filter {
                                case .starred: return .orange
                                case .ungrouped: return .secondary
                                case .archived: return .secondary
                                case .codexRelay: return .teal
                                default: return .indigo
                                }
                            }()
                            let isMono: Bool = {
                                if case .workspace = filter { return true }
                                return false
                            }()

                            folderPill(
                                id: opt.id,
                                title: filter.displayName,
                                icon: iconName,
                                tint: tint,
                                isMonospaced: isMono,
                                isScheduledTask: opt.isScheduledTask,
                                isSelected: selectedFilter == filter,
                                stats: stats
                            ) {
                                onSelect(filter)
                            }
                            .contextMenu {
                                if case .workspace(let wsName) = filter {
                                    Button {
                                        onCreateFolderFromWorkspace(wsName)
                                    } label: {
                                        Label("以此工作区创建自定义文件夹", systemImage: "folder.badge.plus")
                                    }
                                }
                            }
                        }
                    }
                    .padding(.leading, 16)
                    .padding(.trailing, 8)
                    .padding(.vertical, 3)
                }
                .onChange(of: selectedFilter) { _, newValue in
                    let targetId = scrollAnchorID(for: newValue)
                    withAnimation(.easeInOut(duration: 0.22)) {
                        proxy.scrollTo(targetId, anchor: .center)
                    }
                }
            }

            // 固定右侧管理按钮：始终一键新建/排序/管理文件夹
            Button {
                UIImpactFeedbackGenerator(style: .light).impactOccurred()
                onManageFolders()
            } label: {
                Image(systemName: customFolders.isEmpty ? "folder.badge.plus" : "folder.badge.gearshape")
                    .font(.system(size: 13.5, weight: .semibold))
                    .foregroundColor(.indigo)
                    .frame(width: 32, height: 30)
                    .background(Color(uiColor: .secondarySystemBackground))
                    .clipShape(Capsule())
                    .overlay(
                        Capsule()
                            .stroke(Color.indigo.opacity(0.24), lineWidth: 0.8)
                    )
            }
            .buttonStyle(.plain)
            .padding(.leading, 4)
            .padding(.trailing, 16)
            .accessibilityLabel(String(localized: "管理文件夹"))
        }
    }

    @ViewBuilder
    private func folderPill(
        id: String,
        title: String,
        icon: String,
        tint: Color,
        isMonospaced: Bool,
        isScheduledTask: Bool,
        isSelected: Bool,
        stats: ConversationListViewModel.FolderTabStats,
        action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            HStack(spacing: 5) {
                Image(systemName: icon)
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundColor(isSelected ? .white : tint)

                Text(title)
                    .font(.system(size: 12.5, weight: isSelected ? .semibold : .medium, design: isMonospaced ? .monospaced : .default))
                    .foregroundColor(isSelected ? .white : .primary)
                    .lineLimit(1)

                if isScheduledTask {
                    Image(systemName: "alarm")
                        .font(.system(size: 10, weight: .semibold))
                        .foregroundColor(isSelected ? .white.opacity(0.85) : .secondary)
                }

                // 优先级徽标：待审批 > 未读数 > 运行中绿点
                if stats.pendingActionCount > 0 {
                    Text(stats.pendingActionCount > 99 ? "99+" : "\(stats.pendingActionCount)")
                        .font(.system(size: 10, weight: .bold))
                        .foregroundColor(.white)
                        .padding(.horizontal, 5)
                        .padding(.vertical, 1)
                        .background(Color.orange, in: Capsule())
                        .fixedSize()
                } else if stats.unreadCount > 0 {
                    Text(stats.unreadCount > 99 ? "99+" : "\(stats.unreadCount)")
                        .font(.system(size: 10, weight: .bold))
                        .foregroundColor(isSelected ? tint : .white)
                        .padding(.horizontal, 5)
                        .padding(.vertical, 1)
                        .background(isSelected ? Color.white.opacity(0.92) : Color.blue, in: Capsule())
                        .fixedSize()
                } else if stats.workingCount > 0 {
                    Circle()
                        .fill(isSelected ? Color.white.opacity(0.9) : Color.green)
                        .frame(width: 5.5, height: 5.5)
                        .fixedSize()
                }
            }
            .padding(.horizontal, 11)
            .padding(.vertical, 6.5)
            .background(
                Capsule()
                    .fill(isSelected ? tint : Color(uiColor: .secondarySystemBackground))
            )
            .overlay(
                Capsule()
                    .stroke(
                        isSelected
                            ? Color.clear
                            : (stats.pendingActionCount > 0
                                ? Color.orange.opacity(0.45)
                                : Color.primary.opacity(colorScheme == .dark ? 0.10 : 0.08)),
                        lineWidth: 0.8
                    )
            )
            .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .id(id)
    }
}

// MARK: - 文件夹管理 Sheet（新建 / 排序 / 编辑 / 删除）

public struct FolderManagerSheet: View {
    @Environment(\.dismiss) private var dismiss

    public let conversations: [ConversationItem]
    public let availableWorkspaces: [String]
    public var onSelectFolder: ((ConversationFolder) -> Void)? = nil

    @State private var folderStore = ConversationFolderStore.shared
    @State private var showCreateEditor = false
    @State private var presetWorkspaceForCreate: String? = nil
    @State private var editingFolder: ConversationFolder? = nil
    @State private var editMode: EditMode = .inactive

    public init(
        conversations: [ConversationItem],
        availableWorkspaces: [String],
        onSelectFolder: ((ConversationFolder) -> Void)? = nil
    ) {
        self.conversations = conversations
        self.availableWorkspaces = availableWorkspaces
        self.onSelectFolder = onSelectFolder
    }

    private func summaryText(for folder: ConversationFolder) -> String {
        let matchedCount = conversations.filter { folder.matches($0) }.count
        var parts: [String] = [String(localized: "\(matchedCount) 个会话")]
        if !folder.workspaces.isEmpty {
            let wsLabel = folder.workspaces.prefix(2).joined(separator: "、")
            let suffix = folder.workspaces.count > 2 ? " 等" : ""
            parts.append(String(localized: "自动收录 \(wsLabel)\(suffix)"))
        }
        if folder.includePureChat {
            parts.append(String(localized: "含 Chat"))
        }
        return parts.joined(separator: " · ")
    }

    public var body: some View {
        NavigationStack {
            List {
                Section {
                    if folderStore.folders.isEmpty {
                        VStack(spacing: 12) {
                            Image(systemName: "folder.badge.plus")
                                .font(.system(size: 32))
                                .foregroundColor(.indigo)
                            Text("创建你的第一个文件夹")
                                .font(.system(size: 15.5, weight: .semibold))
                            Text("自定义文件夹可手动归类任意会话，也可自动收录一个或多个工作区，配置同步到你的网关。")
                                .font(.system(size: 12.5))
                                .foregroundColor(.secondary)
                                .multilineTextAlignment(.center)
                            Button {
                                presetWorkspaceForCreate = nil
                                showCreateEditor = true
                            } label: {
                                Label("新建文件夹", systemImage: "plus")
                                    .font(.system(size: 14, weight: .semibold))
                            }
                            .buttonStyle(.borderedProminent)
                            .tint(.indigo)
                            .padding(.top, 2)
                        }
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, 18)
                    } else {
                        ForEach(folderStore.folders) { folder in
                            Button {
                                editingFolder = folder
                            } label: {
                                HStack(spacing: 12) {
                                    ZStack {
                                        RoundedRectangle(cornerRadius: 9, style: .continuous)
                                            .fill(folder.tintColor.opacity(0.15))
                                            .frame(width: 34, height: 34)
                                        Image(systemName: folder.resolvedIcon)
                                            .font(.system(size: 15, weight: .semibold))
                                            .foregroundColor(folder.tintColor)
                                    }

                                    VStack(alignment: .leading, spacing: 3) {
                                        Text(folder.name)
                                            .font(.system(size: 15, weight: .semibold))
                                            .foregroundColor(.primary)
                                            .lineLimit(1)
                                        Text(summaryText(for: folder))
                                            .font(.system(size: 12))
                                            .foregroundColor(.secondary)
                                            .lineLimit(1)
                                    }

                                    Spacer(minLength: 6)

                                    Image(systemName: "chevron.right")
                                        .font(.system(size: 12, weight: .semibold))
                                        .foregroundColor(Color(uiColor: .tertiaryLabel))
                                }
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                            .swipeActions(edge: .trailing, allowsFullSwipe: true) {
                                Button(role: .destructive) {
                                    folderStore.deleteFolder(id: folder.id)
                                } label: {
                                    Label("删除", systemImage: "trash")
                                }
                            }
                        }
                        .onMove { source, destination in
                            folderStore.moveFolders(fromOffsets: source, toOffset: destination)
                        }
                        .onDelete { offsets in
                            let ids = offsets.map { folderStore.folders[$0].id }
                            for id in ids {
                                folderStore.deleteFolder(id: id)
                            }
                        }
                    }
                } header: {
                    Text("自定义文件夹")
                } footer: {
                    if !folderStore.folders.isEmpty {
                        Text("点击文件夹可编辑图标、配色、自动收录规则和包含的会话；长按首页标签或点击左上角可调整顺序。")
                    }
                }

                if !availableWorkspaces.isEmpty {
                    Section {
                        ForEach(availableWorkspaces, id: \.self) { wsName in
                            let wsCount = conversations.filter { !$0.isPureChat && !$0.isArchived && $0.workspaceName == wsName }.count
                            HStack(spacing: 11) {
                                Image(systemName: "folder.fill")
                                    .font(.system(size: 14))
                                    .foregroundColor(.indigo)
                                    .frame(width: 24)
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(wsName)
                                        .font(.system(size: 14, weight: .medium, design: .monospaced))
                                        .lineLimit(1)
                                    Text("\(wsCount) 个会话")
                                        .font(.system(size: 11.5))
                                        .foregroundColor(.secondary)
                                }
                                Spacer()
                                Button {
                                    presetWorkspaceForCreate = wsName
                                    showCreateEditor = true
                                } label: {
                                    Text("建分组")
                                        .font(.system(size: 12, weight: .semibold))
                                        .foregroundColor(.indigo)
                                        .padding(.horizontal, 10)
                                        .padding(.vertical, 5)
                                        .background(Color.indigo.opacity(0.12), in: Capsule())
                                }
                                .buttonStyle(.plain)
                            }
                        }
                    } header: {
                        Text("自动工作区")
                    } footer: {
                        Text("所有工作区默认已展示在首页顶部标签栏中。你也可以将其纳入自定义文件夹，与其他会话合并管理。")
                    }
                }
            }
            .environment(\.editMode, $editMode)
            .navigationTitle("文件夹管理")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    if folderStore.folders.count > 1 {
                        Button(editMode == .active ? String(localized: "完成排序") : String(localized: "排序")) {
                            withAnimation {
                                editMode = (editMode == .active) ? .inactive : .active
                            }
                        }
                    }
                }
                ToolbarItemGroup(placement: .topBarTrailing) {
                    Button {
                        presetWorkspaceForCreate = nil
                        showCreateEditor = true
                    } label: {
                        Image(systemName: "plus")
                            .font(.system(size: 15, weight: .semibold))
                    }
                    .disabled(folderStore.folders.count >= ConversationFolderStore.maxFolders)
                    .accessibilityLabel(String(localized: "新建文件夹"))

                    Button("完成") {
                        dismiss()
                    }
                    .fontWeight(.semibold)
                }
            }
            .sheet(isPresented: $showCreateEditor) {
                FolderEditorSheet(
                    editingFolder: nil,
                    conversations: conversations,
                    availableWorkspaces: availableWorkspaces,
                    presetWorkspace: presetWorkspaceForCreate,
                    onSaved: { saved in
                        onSelectFolder?(saved)
                    }
                )
            }
            .sheet(item: $editingFolder) { folder in
                FolderEditorSheet(
                    editingFolder: folder,
                    conversations: conversations,
                    availableWorkspaces: availableWorkspaces,
                    onSaved: nil
                )
            }
        }
        .task {
            await folderStore.refresh()
        }
    }
}

// MARK: - 文件夹创建 / 编辑 Sheet

public struct FolderEditorSheet: View {
    @Environment(\.dismiss) private var dismiss

    public let editingFolder: ConversationFolder?
    public let conversations: [ConversationItem]
    public let availableWorkspaces: [String]
    public let presetWorkspace: String?
    public let presetConversationId: String?
    public var onSaved: ((ConversationFolder) -> Void)?

    @State private var folderStore = ConversationFolderStore.shared
    @State private var name: String
    @State private var selectedIcon: String
    @State private var selectedColor: String
    @State private var selectedWorkspaces: Set<String>
    @State private var includePureChat: Bool
    @State private var selectedConversationIds: Set<String>
    @State private var searchQuery: String = ""
    @State private var showDeleteConfirm: Bool = false
    @State private var showWorkspaceRules: Bool

    public init(
        editingFolder: ConversationFolder?,
        conversations: [ConversationItem],
        availableWorkspaces: [String],
        presetWorkspace: String? = nil,
        presetConversationId: String? = nil,
        onSaved: ((ConversationFolder) -> Void)? = nil
    ) {
        self.editingFolder = editingFolder
        self.conversations = conversations
        self.availableWorkspaces = availableWorkspaces
        self.presetWorkspace = presetWorkspace
        self.presetConversationId = presetConversationId
        self.onSaved = onSaved

        if let folder = editingFolder {
            _name = State(initialValue: folder.name)
            _selectedIcon = State(initialValue: folder.resolvedIcon)
            _selectedColor = State(initialValue: folder.color)
            _selectedWorkspaces = State(initialValue: Set(folder.workspaces))
            _includePureChat = State(initialValue: folder.includePureChat)
            _selectedConversationIds = State(initialValue: Set(folder.conversationIds))
            _showWorkspaceRules = State(initialValue: !folder.workspaces.isEmpty || folder.includePureChat)
        } else {
            _name = State(initialValue: presetWorkspace ?? "")
            _selectedIcon = State(initialValue: "folder.fill")
            _selectedColor = State(initialValue: "indigo")
            _selectedWorkspaces = State(initialValue: presetWorkspace.map { [$0] } ?? [])
            _includePureChat = State(initialValue: false)
            _selectedConversationIds = State(initialValue: presetConversationId.map { [$0] } ?? [])
            _showWorkspaceRules = State(initialValue: presetWorkspace != nil)
        }
    }

    private var activeTint: Color {
        ConversationFolderStyle.color(for: selectedColor)
    }

    private var canSave: Bool {
        !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private var filteredConversations: [ConversationItem] {
        let active = conversations.filter { !$0.isArchived && !$0.isSubagent }
        let q = searchQuery.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let base: [ConversationItem]
        if q.isEmpty {
            base = active
        } else {
            base = active.filter {
                $0.title.lowercased().contains(q) ||
                $0.workspaceName.lowercased().contains(q)
            }
        }
        return base.sorted { lhs, rhs in
            let lSel = selectedConversationIds.contains(lhs.id)
            let rSel = selectedConversationIds.contains(rhs.id)
            if lSel != rSel { return lSel && !rSel }
            return lhs.effectiveLastModified > rhs.effectiveLastModified
        }
    }

    private func isMatchedByRule(_ item: ConversationItem) -> Bool {
        if includePureChat && item.isPureChat { return true }
        if !item.isPureChat && selectedWorkspaces.contains(item.workspaceName) { return true }
        return false
    }

    private func save() {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        let orderedWs = availableWorkspaces.filter { selectedWorkspaces.contains($0) }
            + selectedWorkspaces.filter { !availableWorkspaces.contains($0) }.sorted()
        let orderedConvIds = conversations.map(\.id).filter { selectedConversationIds.contains($0) }
            + selectedConversationIds.filter { id in !conversations.contains(where: { $0.id == id }) }.sorted()

        UIImpactFeedbackGenerator(style: .medium).impactOccurred()
        if var existing = editingFolder {
            existing.name = trimmed
            existing.icon = selectedIcon
            existing.color = selectedColor
            existing.workspaces = orderedWs
            existing.includePureChat = includePureChat
            existing.conversationIds = orderedConvIds
            folderStore.updateFolder(existing)
            onSaved?(existing)
        } else if let created = folderStore.createFolder(
            name: trimmed,
            icon: selectedIcon,
            color: selectedColor,
            conversationIds: orderedConvIds,
            workspaces: orderedWs,
            includePureChat: includePureChat
        ) {
            onSaved?(created)
        }
        dismiss()
    }

    public var body: some View {
        NavigationStack {
            Form {
                // 顶部标签效果预览
                Section {
                    HStack(spacing: 10) {
                        Spacer()
                        HStack(spacing: 5) {
                            Image(systemName: selectedIcon)
                                .font(.system(size: 11.5, weight: .semibold))
                                .foregroundColor(.white)
                            Text(name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? String(localized: "文件夹名称") : name)
                                .font(.system(size: 13, weight: .semibold))
                                .foregroundColor(.white)
                                .lineLimit(1)
                        }
                        .padding(.horizontal, 12)
                        .padding(.vertical, 7)
                        .background(activeTint, in: Capsule())

                        HStack(spacing: 5) {
                            Image(systemName: selectedIcon)
                                .font(.system(size: 11.5, weight: .semibold))
                                .foregroundColor(activeTint)
                            Text(name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? String(localized: "未选中预览") : name)
                                .font(.system(size: 13, weight: .medium))
                                .foregroundColor(.primary)
                                .lineLimit(1)
                        }
                        .padding(.horizontal, 12)
                        .padding(.vertical, 7)
                        .background(Color(uiColor: .secondarySystemBackground), in: Capsule())
                        Spacer()
                    }
                    .padding(.vertical, 6)
                    .listRowBackground(Color.clear)
                }

                // 名称、配色与图标
                Section("基本信息") {
                    TextField("例如：考研复习、主力项目、日常问答", text: $name)
                        .textInputAutocapitalization(.never)

                    // 配色选择
                    ScrollView(.horizontal, showsIndicators: false) {
                        HStack(spacing: 12) {
                            ForEach(ConversationFolderStyle.colorOptions) { opt in
                                Button {
                                    UIImpactFeedbackGenerator(style: .light).impactOccurred()
                                    selectedColor = opt.key
                                } label: {
                                    ZStack {
                                        Circle()
                                            .fill(opt.color)
                                            .frame(width: 28, height: 28)
                                        if selectedColor == opt.key {
                                            Image(systemName: "checkmark")
                                                .font(.system(size: 12, weight: .bold))
                                                .foregroundColor(.white)
                                        }
                                    }
                                    .padding(2)
                                    .overlay(
                                        Circle()
                                            .stroke(selectedColor == opt.key ? opt.color : Color.clear, lineWidth: 2)
                                    )
                                }
                                .buttonStyle(.plain)
                                .accessibilityLabel(opt.label)
                            }
                        }
                        .padding(.vertical, 4)
                    }

                    // 图标选择
                    LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 8), count: 8), spacing: 10) {
                        ForEach(ConversationFolderStyle.iconOptions) { opt in
                            let isChosen = selectedIcon == opt.symbol
                            Button {
                                UIImpactFeedbackGenerator(style: .light).impactOccurred()
                                selectedIcon = opt.symbol
                            } label: {
                                Image(systemName: opt.symbol)
                                    .font(.system(size: 15, weight: .semibold))
                                    .foregroundColor(isChosen ? .white : activeTint)
                                    .frame(width: 34, height: 34)
                                    .background(
                                        RoundedRectangle(cornerRadius: 9, style: .continuous)
                                            .fill(isChosen ? activeTint : activeTint.opacity(0.12))
                                    )
                            }
                            .buttonStyle(.plain)
                            .accessibilityLabel(opt.label)
                        }
                    }
                    .padding(.vertical, 4)
                }

                // 自动收录规则（可选高级功能，默认折叠，分类完全独立于宿主机目录）
                Section {
                    DisclosureGroup(isExpanded: $showWorkspaceRules) {
                        Toggle(isOn: $includePureChat) {
                            Label("自动收录纯对话 (Chat)", systemImage: "bubble.left.fill")
                                .font(.system(size: 14))
                        }
                        .tint(activeTint)

                        ForEach(availableWorkspaces, id: \.self) { wsName in
                            let isIncluded = selectedWorkspaces.contains(wsName)
                            Button {
                                UIImpactFeedbackGenerator(style: .light).impactOccurred()
                                if isIncluded {
                                    selectedWorkspaces.remove(wsName)
                                } else {
                                    selectedWorkspaces.insert(wsName)
                                }
                            } label: {
                                HStack(spacing: 10) {
                                    Image(systemName: "folder.fill")
                                        .font(.system(size: 13))
                                        .foregroundColor(isIncluded ? activeTint : .secondary)
                                    Text(wsName)
                                        .font(.system(size: 14, design: .monospaced))
                                        .foregroundColor(.primary)
                                        .lineLimit(1)
                                    Spacer()
                                    Image(systemName: isIncluded ? "checkmark.circle.fill" : "circle")
                                        .font(.system(size: 18))
                                        .foregroundColor(isIncluded ? activeTint : Color(uiColor: .tertiaryLabel))
                                }
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                        }
                    } label: {
                        HStack(spacing: 8) {
                            Image(systemName: "wand.and.stars")
                                .font(.system(size: 13.5, weight: .semibold))
                                .foregroundColor(activeTint)
                            Text("按宿主机工作区自动收录（可选）")
                                .font(.system(size: 14, weight: .medium))
                            Spacer()
                            let ruleCount = selectedWorkspaces.count + (includePureChat ? 1 : 0)
                            if ruleCount > 0 {
                                Text("\(ruleCount) 条")
                                    .font(.system(size: 11.5, weight: .semibold))
                                    .foregroundColor(activeTint)
                            }
                        }
                    }
                } footer: {
                    Text("分类独立存在，无需依赖 Linux 本地文件夹；如希望某个工作区的会话自动归入，可展开上方高级规则。")
                }

                // 手动勾选会话
                Section {
                    HStack(spacing: 8) {
                        Image(systemName: "magnifyingglass")
                            .font(.system(size: 13))
                            .foregroundColor(.secondary)
                        TextField("搜索会话标题或工作区...", text: $searchQuery)
                            .font(.system(size: 14))
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                        if !searchQuery.isEmpty {
                            Button {
                                searchQuery = ""
                            } label: {
                                Image(systemName: "xmark.circle.fill")
                                    .font(.system(size: 14))
                                    .foregroundColor(.secondary)
                            }
                            .buttonStyle(.plain)
                        }
                    }

                    if filteredConversations.isEmpty {
                        Text("暂无可选会话")
                            .font(.system(size: 13))
                            .foregroundColor(.secondary)
                            .frame(maxWidth: .infinity, alignment: .center)
                            .padding(.vertical, 8)
                    } else {
                        ForEach(filteredConversations) { item in
                            let isExplicit = selectedConversationIds.contains(item.id)
                            let isAuto = !isExplicit && isMatchedByRule(item)
                            Button {
                                UIImpactFeedbackGenerator(style: .light).impactOccurred()
                                if isExplicit {
                                    selectedConversationIds.remove(item.id)
                                } else {
                                    selectedConversationIds.insert(item.id)
                                }
                            } label: {
                                HStack(spacing: 10) {
                                    Image(systemName: isExplicit ? "checkmark.circle.fill" : (isAuto ? "checkmark.circle" : "circle"))
                                        .font(.system(size: 18))
                                        .foregroundColor(isExplicit ? activeTint : (isAuto ? activeTint.opacity(0.6) : Color(uiColor: .tertiaryLabel)))

                                    VStack(alignment: .leading, spacing: 2) {
                                        Text(item.title)
                                            .font(.system(size: 14, weight: .medium))
                                            .foregroundColor(.primary)
                                            .lineLimit(1)
                                        HStack(spacing: 6) {
                                            Text(item.isPureChat ? String(localized: "Chat") : item.workspaceName)
                                                .font(.system(size: 11.5, design: item.isPureChat ? .default : .monospaced))
                                                .foregroundColor(.secondary)
                                                .lineLimit(1)
                                            if isAuto {
                                                Text("规则自动收录")
                                                    .font(.system(size: 10, weight: .semibold))
                                                    .foregroundColor(activeTint)
                                                    .padding(.horizontal, 5)
                                                    .padding(.vertical, 1)
                                                    .background(activeTint.opacity(0.12), in: Capsule())
                                            }
                                        }
                                    }
                                    Spacer()
                                }
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                        }
                    }
                } header: {
                    HStack {
                        Text("手动归类会话")
                        Spacer()
                        if !selectedConversationIds.isEmpty {
                            Text("已选 \(selectedConversationIds.count)")
                                .font(.system(size: 11.5, weight: .semibold))
                                .foregroundColor(activeTint)
                        }
                    }
                }

                if editingFolder != nil {
                    Section {
                        Button(role: .destructive) {
                            showDeleteConfirm = true
                        } label: {
                            HStack {
                                Spacer()
                                Label("删除此文件夹", systemImage: "trash")
                                    .font(.system(size: 15, weight: .semibold))
                                Spacer()
                            }
                        }
                    }
                }
            }
            .navigationTitle(editingFolder == nil ? String(localized: "新建文件夹") : String(localized: "编辑文件夹"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button("取消") {
                        dismiss()
                    }
                }
                ToolbarItem(placement: .topBarTrailing) {
                    Button("保存") {
                        save()
                    }
                    .fontWeight(.semibold)
                    .disabled(!canSave)
                }
            }
            .confirmationDialog(
                "确定删除此文件夹吗？\n删除后仅移除分组，不会删除任何会话记录。",
                isPresented: $showDeleteConfirm,
                titleVisibility: .visible
            ) {
                Button("删除文件夹", role: .destructive) {
                    if let folder = editingFolder {
                        folderStore.deleteFolder(id: folder.id)
                    }
                    dismiss()
                }
                Button("取消", role: .cancel) {}
            }
        }
    }
}

// MARK: - 单条会话快速归类到文件夹 Sheet（长按会话菜单进入）

public struct ConversationFolderPickerSheet: View {
    @Environment(\.dismiss) private var dismiss

    public let conversation: ConversationItem
    public let allConversations: [ConversationItem]
    public let availableWorkspaces: [String]

    @State private var folderStore = ConversationFolderStore.shared
    @State private var showCreateFolder = false

    public init(
        conversation: ConversationItem,
        allConversations: [ConversationItem],
        availableWorkspaces: [String]
    ) {
        self.conversation = conversation
        self.allConversations = allConversations
        self.availableWorkspaces = availableWorkspaces
    }

    public var body: some View {
        NavigationStack {
            List {
                Section {
                    HStack(spacing: 10) {
                        Image(systemName: conversation.isPureChat ? "bubble.left.fill" : "folder.fill")
                            .font(.system(size: 14))
                            .foregroundColor(.indigo)
                        VStack(alignment: .leading, spacing: 2) {
                            Text(conversation.title)
                                .font(.system(size: 14.5, weight: .semibold))
                                .lineLimit(2)
                            Text(conversation.isPureChat ? String(localized: "Chat") : conversation.workspaceName)
                                .font(.system(size: 12, design: conversation.isPureChat ? .default : .monospaced))
                                .foregroundColor(.secondary)
                        }
                    }
                    .padding(.vertical, 2)
                }

                Section("选择归属文件夹") {
                    if folderStore.folders.isEmpty {
                        Text("还没有自定义文件夹，点击下方新建并归入。")
                            .font(.system(size: 13))
                            .foregroundColor(.secondary)
                            .padding(.vertical, 6)
                    } else {
                        ForEach(folderStore.folders) { folder in
                            let isExplicit = folder.explicitlyContains(conversation.id)
                            let isRuleOnly = folder.matchesByRuleOnly(conversation)
                            Button {
                                UIImpactFeedbackGenerator(style: .light).impactOccurred()
                                folderStore.toggleConversation(conversation.id, inFolder: folder.id)
                            } label: {
                                HStack(spacing: 12) {
                                    ZStack {
                                        RoundedRectangle(cornerRadius: 8, style: .continuous)
                                            .fill(folder.tintColor.opacity(0.15))
                                            .frame(width: 30, height: 30)
                                        Image(systemName: folder.resolvedIcon)
                                            .font(.system(size: 13.5, weight: .semibold))
                                            .foregroundColor(folder.tintColor)
                                    }

                                    VStack(alignment: .leading, spacing: 2) {
                                        Text(folder.name)
                                            .font(.system(size: 15, weight: .medium))
                                            .foregroundColor(.primary)
                                            .lineLimit(1)
                                        if isRuleOnly {
                                            Text("已通过工作区规则自动收录")
                                                .font(.system(size: 11))
                                                .foregroundColor(folder.tintColor)
                                        }
                                    }

                                    Spacer()

                                    Image(systemName: isExplicit ? "checkmark.circle.fill" : (isRuleOnly ? "checkmark.circle" : "circle"))
                                        .font(.system(size: 20))
                                        .foregroundColor(isExplicit ? folder.tintColor : (isRuleOnly ? folder.tintColor.opacity(0.6) : Color(uiColor: .tertiaryLabel)))
                                }
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                        }
                    }

                    Button {
                        showCreateFolder = true
                    } label: {
                        Label("新建文件夹并归入", systemImage: "folder.badge.plus")
                            .font(.system(size: 14.5, weight: .semibold))
                            .foregroundColor(.indigo)
                    }
                }
            }
            .navigationTitle("归类到文件夹")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("完成") {
                        dismiss()
                    }
                    .fontWeight(.semibold)
                }
            }
            .sheet(isPresented: $showCreateFolder) {
                FolderEditorSheet(
                    editingFolder: nil,
                    conversations: allConversations,
                    availableWorkspaces: availableWorkspaces,
                    presetConversationId: conversation.id,
                    onSaved: nil
                )
            }
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
    }
}

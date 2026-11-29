// Multigravity Web UI: Custom Folders, Codex Relay, and Custom VPS Relay Settings
(function () {
  "use strict";

  const FOLDER_COLORS = [
    { id: "indigo", hex: "#5e5ce6", label: "靛蓝" },
    { id: "blue", hex: "#0a84ff", label: "蔚蓝" },
    { id: "teal", hex: "#5ac8fa", label: "青色" },
    { id: "emerald", hex: "#30d158", label: "翠绿" },
    { id: "amber", hex: "#ff9f0a", label: "琥珀" },
    { id: "coral", hex: "#ff453a", label: "珊瑚" },
    { id: "purple", hex: "#bf5af2", label: "紫罗兰" },
    { id: "pink", hex: "#ff375f", label: "玫红" },
    { id: "slate", hex: "#8e8e93", label: "石板灰" },
  ];

  const ACTIVE_TAB_STORAGE_KEY = "mgy_web_active_folder_tab";

  function esc(str) {
    if (typeof escapeHtml === "function") return escapeHtml(str == null ? "" : String(str));
    return String(str == null ? "" : str)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function colorHex(colorId) {
    const found = FOLDER_COLORS.find((c) => c.id === colorId);
    return found ? found.hex : "#5e5ce6";
  }

  function toast(msg, duration) {
    if (typeof showToast === "function") {
      showToast(msg, duration);
    }
  }

  function haptic(kind) {
    if (typeof triggerHaptic === "function") triggerHaptic(kind || "light");
  }

  function relTime(iso) {
    if (!iso) return "";
    if (typeof formatRelativeTime === "function") return formatRelativeTime(iso);
    const ts = Date.parse(iso);
    if (Number.isNaN(ts)) return "";
    const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (diffSec < 60) return "刚刚";
    if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m`;
    if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h`;
    return `${Math.floor(diffSec / 86400)}d`;
  }

  function genId(prefix) {
    if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
      return `${prefix}-${crypto.randomUUID()}`;
    }
    return `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
  }

  function extractWorkspaceName(item) {
    if (!item) return "";
    if (item.workspaceName) return String(item.workspaceName).trim();
    const uri = item.workspaceUris?.[0] || item.workspaces?.[0]?.workspaceFolderAbsoluteUri || "";
    if (!uri) return "";
    const cleaned = String(uri).replace(/^file:\/\//i, "").replace(/\/+$/, "");
    const parts = cleaned.split("/").filter(Boolean);
    return parts.length ? parts[parts.length - 1] : "";
  }

  function isPureChatItem(item) {
    if (!item) return false;
    const wsName = extractWorkspaceName(item);
    return !wsName || wsName.toLowerCase() === "chat" || wsName === "outside-of-project";
  }

  function conversationTitle(item) {
    if (!item) return "未命名会话";
    if (typeof formatConversationTitle === "function") {
      return formatConversationTitle(item.annotations, item.summary, "未命名会话");
    }
    return item.annotations?.title || item.summary || "未命名会话";
  }

  const state = {
    initialized: false,
    foldersLoaded: false,
    foldersState: {
      version: 1,
      revision: 0,
      updatedAt: "",
      folders: [],
    },
    activeTab: "all", // "all" | "starred" | "archived" | "codex_relay" | "folder:<id>"
    lastTrajectoriesArr: [],
    codex: {
      available: false,
      codexDir: "",
      sessions: [],
      relayedCascadeIds: [],
      loaded: false,
      loading: false,
      error: "",
      selectedWorkspace: "__all__",
    },
    codexModal: {
      sessionId: "",
      detail: null,
      loading: false,
      error: "",
      continuing: false,
      idempotencyKey: "",
    },
    relayConfig: null,
    relayLoading: false,
    relayTestResult: null,
    relayStatusMsg: "",
    relayStatusKind: "",
  };

  try {
    const savedTab = localStorage.getItem(ACTIVE_TAB_STORAGE_KEY);
    if (savedTab && typeof savedTab === "string") {
      state.activeTab = savedTab;
    }
  } catch (_) {}

  function saveActiveTab(tab) {
    state.activeTab = tab;
    try {
      localStorage.setItem(ACTIVE_TAB_STORAGE_KEY, tab);
    } catch (_) {}
  }

  function getActiveFolder() {
    if (!state.activeTab || !state.activeTab.startsWith("folder:")) return null;
    const id = state.activeTab.slice(7);
    return (state.foldersState.folders || []).find((f) => f.id === id) || null;
  }

  function matchesFolder(item, folder) {
    if (!item || !folder) return false;
    if (item.annotations?.archived) return false;
    const ids = Array.isArray(folder.conversationIds) ? folder.conversationIds : [];
    if (ids.includes(item.id)) return true;
    const wsList = Array.isArray(folder.workspaces) ? folder.workspaces : [];
    if (wsList.length > 0) {
      const wsName = extractWorkspaceName(item).toLowerCase();
      if (wsName && wsList.some((w) => String(w || "").trim().toLowerCase() === wsName)) {
        return true;
      }
    }
    if (folder.includePureChat && isPureChatItem(item)) {
      return true;
    }
    return false;
  }

  function countForFolder(folder, items) {
    if (!Array.isArray(items)) return 0;
    let n = 0;
    for (const it of items) {
      if (matchesFolder(it, folder)) n++;
    }
    return n;
  }

  // --- API: Folders ---

  async function fetchFolders({ rerender = true } = {}) {
    try {
      const resp = await fetch("/gateway/folders");
      if (!resp.ok) return null;
      const data = await resp.json();
      if (data && Array.isArray(data.folders)) {
        state.foldersState = {
          version: data.version || 1,
          revision: typeof data.revision === "number" ? data.revision : 0,
          updatedAt: data.updatedAt || "",
          folders: data.folders,
        };
        state.foldersLoaded = true;
        // If active folder was deleted remotely, fall back to "all"
        if (state.activeTab.startsWith("folder:") && !getActiveFolder()) {
          saveActiveTab("all");
        }
        if (rerender && typeof renderConversationList === "function" && typeof currentTrajectories === "object") {
          renderConversationList(currentTrajectories || {}, { forceReorder: false });
        } else if (rerender) {
          renderFolderBar(state.lastTrajectoriesArr);
        }
        return state.foldersState;
      }
    } catch (err) {
      console.warn("[FoldersRelay] fetchFolders failed:", err);
    }
    return null;
  }

  async function patchFolders(payload, retryOnConflict = true) {
    const body = {
      ...payload,
      expectedRevision: state.foldersState.revision,
    };
    const resp = await fetch("/gateway/folders", {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    const data = await resp.json().catch(() => ({}));
    if (resp.status === 409 && data && data.state) {
      state.foldersState = {
        version: data.state.version || 1,
        revision: typeof data.state.revision === "number" ? data.state.revision : 0,
        updatedAt: data.state.updatedAt || "",
        folders: Array.isArray(data.state.folders) ? data.state.folders : [],
      };
      if (retryOnConflict) {
        return patchFolders(payload, false);
      }
      throw new Error("分类配置在另一设备已更新，请重试");
    }
    if (!resp.ok) {
      throw new Error(data.error || `HTTP ${resp.status}`);
    }
    if (data && Array.isArray(data.folders)) {
      state.foldersState = {
        version: data.version || 1,
        revision: typeof data.revision === "number" ? data.revision : 0,
        updatedAt: data.updatedAt || "",
        folders: data.folders,
      };
    }
    if (state.activeTab.startsWith("folder:") && !getActiveFolder()) {
      saveActiveTab("all");
    }
    if (typeof renderConversationList === "function" && typeof currentTrajectories === "object") {
      renderConversationList(currentTrajectories || {}, { forceReorder: true });
    } else {
      renderFolderBar(state.lastTrajectoriesArr);
    }
    return state.foldersState;
  }

  async function addConversationToFolder(folderId, conversationId) {
    if (!folderId || !conversationId) return;
    try {
      await patchFolders({
        action: "add_conversation",
        folderId,
        conversationId,
      });
    } catch (err) {
      console.warn("[FoldersRelay] addConversationToFolder failed:", err);
    }
  }

  async function removeConversationFromFolder(folderId, conversationId) {
    if (!folderId || !conversationId) return;
    try {
      await patchFolders({
        action: "remove_conversation",
        folderId,
        conversationId,
      });
    } catch (err) {
      console.warn("[FoldersRelay] removeConversationFromFolder failed:", err);
    }
  }

  function onFoldersChangedEvent(frame) {
    if (frame && typeof frame.revision === "number" && frame.revision === state.foldersState.revision) {
      return;
    }
    fetchFolders({ rerender: true });
  }

  // --- API: Codex Relay ---

  async function fetchCodexSessions({ force = false, rerender = true } = {}) {
    if (state.codex.loading) return;
    if (state.codex.loaded && !force) return;
    state.codex.loading = true;
    state.codex.error = "";
    try {
      const resp = await fetch("/gateway/codex-relay/sessions?limit=120");
      if (!resp.ok) {
        if (resp.status === 404) {
          state.codex.available = false;
          state.codex.loaded = true;
          return;
        }
        throw new Error(`HTTP ${resp.status}`);
      }
      const data = await resp.json();
      state.codex.available = Boolean(data.available) || (Array.isArray(data.sessions) && data.sessions.length > 0);
      state.codex.codexDir = data.codexDir || "";
      state.codex.sessions = Array.isArray(data.sessions) ? data.sessions : [];
      state.codex.relayedCascadeIds = Array.isArray(data.relayedCascadeIds) ? data.relayedCascadeIds : [];
      state.codex.loaded = true;
    } catch (err) {
      state.codex.error = err?.message || "加载 Codex 会话失败";
    } finally {
      state.codex.loading = false;
      if (rerender) {
        renderFolderBar(state.lastTrajectoriesArr);
        if (state.activeTab === "codex_relay") {
          const listEl = document.getElementById("conversations-list");
          const query = (document.getElementById("conv-search")?.value || "").toLowerCase().trim();
          if (listEl) renderCodexRelayList(listEl, query);
        }
      }
    }
  }

  // --- Folder Tab Bar (#folder-bar) ---

  function ensureFolderBarEl() {
    let bar = document.getElementById("folder-bar");
    if (bar) return bar;
    const convView = document.getElementById("view-conversations");
    const pullBar = document.getElementById("pull-refresh-bar");
    if (!convView) return null;
    bar = document.createElement("div");
    bar.id = "folder-bar";
    bar.className = "folder-bar";
    bar.setAttribute("role", "tablist");
    bar.setAttribute("aria-label", "会话分类");
    if (pullBar && pullBar.parentNode === convView) {
      convView.insertBefore(bar, pullBar);
    } else {
      convView.appendChild(bar);
    }
    return bar;
  }

  function setActiveTab(tabId, { skipRender = false } = {}) {
    haptic("selection");
    saveActiveTab(tabId);
    if (typeof window.__syncNavFilterFlags === "function") {
      window.__syncNavFilterFlags(tabId === "starred", tabId === "archived");
    }
    if (tabId === "codex_relay") {
      fetchCodexSessions({ force: !state.codex.loaded, rerender: true });
    }
    if (!skipRender && typeof renderConversationList === "function") {
      renderConversationList(typeof currentTrajectories === "object" ? currentTrajectories : {}, { forceReorder: true });
    }
  }

  function syncFromNavFlags(isStarredOnly, isArchivedOnly) {
    if (isArchivedOnly) {
      if (state.activeTab !== "archived") saveActiveTab("archived");
    } else if (isStarredOnly) {
      if (state.activeTab !== "starred") saveActiveTab("starred");
    } else if (state.activeTab === "starred" || state.activeTab === "archived") {
      saveActiveTab("all");
    }
  }

  function renderFolderBar(allNonSubagents) {
    if (Array.isArray(allNonSubagents)) {
      state.lastTrajectoriesArr = allNonSubagents;
    }
    const items = state.lastTrajectoriesArr || [];
    const bar = ensureFolderBarEl();
    if (!bar) return;

    const activeCount = items.filter((it) => !it.annotations?.archived).length;
    const starredCount = items.filter((it) => !it.annotations?.archived && Boolean(it.annotations?.starred)).length;
    const archivedCount = items.filter((it) => Boolean(it.annotations?.archived)).length;

    // Validate active tab
    if (state.activeTab === "starred" && starredCount === 0) saveActiveTab("all");
    if (state.activeTab === "archived" && archivedCount === 0) saveActiveTab("all");
    if (state.activeTab.startsWith("folder:") && !getActiveFolder()) saveActiveTab("all");
    if (state.activeTab === "codex_relay" && state.codex.loaded && !state.codex.available && state.codex.sessions.length === 0) {
      saveActiveTab("all");
    }

    const pills = [];
    pills.push(`
      <button type="button" class="folder-pill${state.activeTab === "all" ? " active" : ""}" data-folder-tab="all" role="tab" aria-selected="${state.activeTab === "all"}">
        <span>全部</span>
        <span class="folder-pill-count">${activeCount}</span>
      </button>
    `);

    for (const folder of state.foldersState.folders || []) {
      const tabKey = `folder:${folder.id}`;
      const isAct = state.activeTab === tabKey;
      const cnt = countForFolder(folder, items);
      pills.push(`
        <button type="button" class="folder-pill${isAct ? " active" : ""}" data-folder-tab="${esc(tabKey)}" role="tab" aria-selected="${isAct}">
          <span class="folder-color-dot" style="background:${colorHex(folder.color)};"></span>
          <span class="folder-pill-name" data-i18n-skip="1">${esc(folder.name)}</span>
          <span class="folder-pill-count">${cnt}</span>
        </button>
      `);
    }

    if (state.codex.available || state.codex.sessions.length > 0 || state.activeTab === "codex_relay") {
      const isAct = state.activeTab === "codex_relay";
      const cnt = state.codex.sessions.length;
      pills.push(`
        <button type="button" class="folder-pill folder-pill-codex${isAct ? " active" : ""}" data-folder-tab="codex_relay" role="tab" aria-selected="${isAct}">
          <span class="folder-codex-icon" aria-hidden="true">⇄</span>
          <span>Codex Relay</span>
          ${state.codex.loaded ? `<span class="folder-pill-count">${cnt}</span>` : ""}
        </button>
      `);
    }

    if (starredCount > 0 || state.activeTab === "starred") {
      const isAct = state.activeTab === "starred";
      pills.push(`
        <button type="button" class="folder-pill folder-pill-starred${isAct ? " active" : ""}" data-folder-tab="starred" role="tab" aria-selected="${isAct}">
          <span class="folder-star-glyph">★</span>
          <span>已星标</span>
          <span class="folder-pill-count">${starredCount}</span>
        </button>
      `);
    }

    if (archivedCount > 0 || state.activeTab === "archived") {
      const isAct = state.activeTab === "archived";
      pills.push(`
        <button type="button" class="folder-pill${isAct ? " active" : ""}" data-folder-tab="archived" role="tab" aria-selected="${isAct}">
          <span>已归档</span>
          <span class="folder-pill-count">${archivedCount}</span>
        </button>
      `);
    }

    pills.push(`
      <button type="button" class="folder-pill folder-pill-action" data-folder-action="new" title="新建分类">
        <span>+ 新建分类</span>
      </button>
    `);

    if ((state.foldersState.folders || []).length > 0) {
      pills.push(`
        <button type="button" class="folder-pill folder-pill-action" data-folder-action="manage" title="管理分类">
          <span>管理</span>
        </button>
      `);
    }

    bar.innerHTML = `<div class="folder-bar-track">${pills.join("")}</div>`;

    if (!bar.dataset.bound) {
      bar.dataset.bound = "1";
      bar.addEventListener("click", (e) => {
        const tabBtn = e.target.closest("[data-folder-tab]");
        if (tabBtn) {
          const target = tabBtn.getAttribute("data-folder-tab");
          if (target) setActiveTab(target);
          return;
        }
        const actBtn = e.target.closest("[data-folder-action]");
        if (actBtn) {
          const act = actBtn.getAttribute("data-folder-action");
          haptic("light");
          if (act === "new") openFolderEditor(null);
          else if (act === "manage") openFolderManager();
        }
      });
    }
  }

  // --- Codex Relay List View ---

  function renderCodexRelayList(listEl, query) {
    if (!listEl) return;
    if (state.codex.loading && !state.codex.loaded) {
      listEl.innerHTML = `
        <div class="loading-state">
          <div class="ios-spinner"></div>
          <p>正在扫描本机 Codex 会话...</p>
        </div>
      `;
      return;
    }

    if (state.codex.error && state.codex.sessions.length === 0) {
      listEl.innerHTML = `
        <div class="loading-state">
          <p>${esc(state.codex.error)}</p>
          <button type="button" class="fr-inline-btn" id="btn-codex-retry">重试</button>
        </div>
      `;
      document.getElementById("btn-codex-retry")?.addEventListener("click", () => {
        fetchCodexSessions({ force: true, rerender: true });
      });
      return;
    }

    const sessions = state.codex.sessions || [];
    const wsSet = new Set();
    for (const s of sessions) {
      const wn = (s.workspaceName || "").trim();
      if (wn) wsSet.add(wn);
    }
    const workspaces = Array.from(wsSet).sort((a, b) => a.localeCompare(b));
    if (state.codex.selectedWorkspace !== "__all__" && !wsSet.has(state.codex.selectedWorkspace)) {
      state.codex.selectedWorkspace = "__all__";
    }

    const q = (query || "").toLowerCase().trim();
    const filtered = sessions.filter((s) => {
      if (state.codex.selectedWorkspace !== "__all__" && (s.workspaceName || "").trim() !== state.codex.selectedWorkspace) {
        return false;
      }
      if (!q) return true;
      return (
        (s.title || "").toLowerCase().includes(q) ||
        (s.preview || "").toLowerCase().includes(q) ||
        (s.workspaceName || "").toLowerCase().includes(q) ||
        (s.cwd || "").toLowerCase().includes(q) ||
        (s.id || "").toLowerCase().includes(q)
      );
    });

    const wsBarHtml = `
      <div class="codex-relay-toolbar">
        <div class="codex-ws-pills">
          <button type="button" class="codex-ws-pill${state.codex.selectedWorkspace === "__all__" ? " active" : ""}" data-codex-ws="__all__">全部工作区 (${sessions.length})</button>
          ${workspaces
            .map(
              (w) =>
                `<button type="button" class="codex-ws-pill${state.codex.selectedWorkspace === w ? " active" : ""}" data-codex-ws="${esc(w)}" data-i18n-skip="1">${esc(w)}</button>`
            )
            .join("")}
        </div>
        <button type="button" class="codex-refresh-btn" id="btn-codex-refresh" title="刷新 Codex 会话">↻</button>
      </div>
    `;

    if (filtered.length === 0) {
      listEl.innerHTML =
        wsBarHtml +
        `<div class="loading-state"><p>${sessions.length === 0 ? "未发现可接力的本机 Codex 会话" : "当前筛选下暂无匹配会话"}</p></div>`;
    } else {
      const cardsHtml = filtered
        .map((s) => {
          const title = s.title || s.preview || "Codex 会话";
          const preview = s.preview && s.preview !== title ? s.preview : "";
          const ws = s.workspaceName || (s.cwd ? s.cwd.split("/").filter(Boolean).pop() : "") || "Codex";
          const timeText = relTime(s.updatedAt || s.createdAt);
          const relayedBadge = s.relayedCascadeId
            ? `<span class="codex-relayed-badge" data-open-relayed="${esc(s.relayedCascadeId)}" title="打开已接力会话">已接力 ↗</span>`
            : "";
          return `
            <div class="codex-session-card" data-codex-session-id="${esc(s.id)}" role="button" tabindex="0">
              <div class="codex-card-top">
                <div class="codex-card-title" data-i18n-skip="1">${esc(title)}</div>
                ${relayedBadge}
              </div>
              ${preview ? `<div class="codex-card-preview" data-i18n-skip="1">${esc(preview)}</div>` : ""}
              <div class="codex-card-meta">
                <span class="codex-card-ws" title="${esc(s.cwd || ws)}" data-i18n-skip="1">📁 ${esc(ws)}</span>
                <span class="codex-card-time">${esc(timeText)}</span>
              </div>
            </div>
          `;
        })
        .join("");
      listEl.innerHTML = wsBarHtml + `<div class="codex-sessions-list">${cardsHtml}</div>`;
    }

    listEl.querySelectorAll("[data-codex-ws]").forEach((btn) => {
      btn.addEventListener("click", (e) => {
        e.stopPropagation();
        haptic("selection");
        state.codex.selectedWorkspace = btn.getAttribute("data-codex-ws") || "__all__";
        renderCodexRelayList(listEl, query);
      });
    });

    document.getElementById("btn-codex-refresh")?.addEventListener("click", (e) => {
      e.stopPropagation();
      haptic("light");
      fetchCodexSessions({ force: true, rerender: true });
    });

    listEl.querySelectorAll("[data-open-relayed]").forEach((badge) => {
      badge.addEventListener("click", (e) => {
        e.stopPropagation();
        const cid = badge.getAttribute("data-open-relayed");
        if (cid && typeof navigateTo === "function") {
          haptic("selection");
          navigateTo("#/chat/" + encodeURIComponent(cid));
        }
      });
    });

    listEl.querySelectorAll(".codex-session-card").forEach((card) => {
      card.addEventListener("click", () => {
        const sid = card.getAttribute("data-codex-session-id");
        if (sid) openCodexRelayModal(sid);
      });
    });
  }

  // --- Codex Relay Preview & Continue Modal ---

  function ensureCodexModal() {
    let overlay = document.getElementById("sheet-codex-relay");
    if (overlay) return overlay;
    overlay = document.createElement("div");
    overlay.id = "sheet-codex-relay";
    overlay.className = "ios-sheet-overlay hidden";
    overlay.innerHTML = `
      <div class="ios-sheet-card tall-sheet-card codex-relay-sheet-card">
        <div class="sheet-grabber"></div>
        <div class="sheet-header">
          <div style="width:44px;"></div>
          <div class="sheet-title-group">
            <h2 id="codex-modal-title" class="sheet-title">Codex 会话预览</h2>
            <span id="codex-modal-subtitle" class="sheet-subtitle"></span>
          </div>
          <button type="button" id="btn-codex-modal-close" class="sheet-header-btn primary">完成</button>
        </div>
        <div id="codex-modal-banner" class="codex-modal-banner hidden"></div>
        <div id="codex-modal-transcript" class="sheet-body codex-modal-transcript"></div>
        <div class="codex-modal-composer">
          <textarea id="codex-continue-prompt" class="codex-continue-input" rows="2" placeholder="输入续写指令（留空则直接接力上下文继续）..."></textarea>
          <div class="codex-modal-composer-foot">
            <span id="codex-continue-status" class="codex-continue-status"></span>
            <button type="button" id="btn-codex-continue" class="fr-primary-btn">本地继续</button>
          </div>
        </div>
      </div>
    `;
    document.body.appendChild(overlay);

    const close = () => closeCodexRelayModal();
    overlay.addEventListener("click", (e) => {
      if (e.target === overlay) close();
    });
    overlay.querySelector("#btn-codex-modal-close")?.addEventListener("click", close);
    overlay.querySelector("#btn-codex-continue")?.addEventListener("click", submitCodexContinue);
    if (typeof enableSheetPullToDismiss === "function") {
      enableSheetPullToDismiss(overlay, close);
    }
    return overlay;
  }

  function closeCodexRelayModal() {
    const overlay = document.getElementById("sheet-codex-relay");
    if (overlay) overlay.classList.add("hidden");
    state.codexModal.continuing = false;
  }

  async function openCodexRelayModal(sessionId) {
    haptic("light");
    const overlay = ensureCodexModal();
    const summary = (state.codex.sessions || []).find((s) => s.id === sessionId) || null;
    state.codexModal = {
      sessionId,
      detail: null,
      loading: true,
      error: "",
      continuing: false,
      idempotencyKey: genId("codex-continue"),
    };

    const titleEl = document.getElementById("codex-modal-title");
    const subEl = document.getElementById("codex-modal-subtitle");
    const bannerEl = document.getElementById("codex-modal-banner");
    const bodyEl = document.getElementById("codex-modal-transcript");
    const promptEl = document.getElementById("codex-continue-prompt");
    const statusEl = document.getElementById("codex-continue-status");
    const continueBtn = document.getElementById("btn-codex-continue");

    if (titleEl) titleEl.textContent = summary?.title || "Codex 会话预览";
    if (subEl) subEl.textContent = summary?.cwd || summary?.workspaceName || sessionId;
    if (promptEl) promptEl.value = "";
    if (statusEl) statusEl.textContent = "";
    if (continueBtn) {
      continueBtn.disabled = false;
      continueBtn.textContent = "本地继续";
    }
    if (bannerEl) bannerEl.classList.add("hidden");
    if (bodyEl) {
      bodyEl.innerHTML = `<div class="loading-state"><div class="ios-spinner"></div><p>正在读取 Codex 对话记录...</p></div>`;
    }
    overlay.classList.remove("hidden");

    try {
      const resp = await fetch(`/gateway/codex-relay/session?id=${encodeURIComponent(sessionId)}&limit=120`);
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
      state.codexModal.detail = data;
      state.codexModal.loading = false;
      renderCodexModalDetail(data);
    } catch (err) {
      state.codexModal.loading = false;
      state.codexModal.error = err?.message || "加载会话详情失败";
      if (bodyEl) {
        bodyEl.innerHTML = `<div class="loading-state"><p>${esc(state.codexModal.error)}</p></div>`;
      }
    }
  }

  function renderCodexModalDetail(detail) {
    const sess = detail?.session || {};
    const titleEl = document.getElementById("codex-modal-title");
    const subEl = document.getElementById("codex-modal-subtitle");
    const bannerEl = document.getElementById("codex-modal-banner");
    const bodyEl = document.getElementById("codex-modal-transcript");

    if (titleEl && sess.title) titleEl.textContent = sess.title;
    if (subEl) {
      const parts = [];
      if (sess.workspaceName || sess.cwd) parts.push(sess.workspaceName || sess.cwd);
      if (typeof detail.totalMessages === "number") {
        parts.push(`${detail.totalMessages} 条消息${detail.truncated ? "（已截取最近记录）" : ""}`);
      }
      subEl.textContent = parts.join(" · ");
    }

    if (bannerEl) {
      if (sess.relayedCascadeId) {
        bannerEl.classList.remove("hidden");
        bannerEl.innerHTML = `
          <span>此会话已接力到 Antigravity</span>
          <button type="button" class="fr-inline-btn" id="btn-codex-jump-existing">打开已有对话 ↗</button>
        `;
        document.getElementById("btn-codex-jump-existing")?.addEventListener("click", () => {
          closeCodexRelayModal();
          if (typeof navigateTo === "function") {
            navigateTo("#/chat/" + encodeURIComponent(sess.relayedCascadeId));
          }
        });
      } else {
        bannerEl.classList.add("hidden");
      }
    }

    if (!bodyEl) return;
    const msgs = Array.isArray(detail?.messages) ? detail.messages : [];
    if (msgs.length === 0) {
      bodyEl.innerHTML = `<div class="loading-state"><p>暂无可显示的对话内容</p></div>`;
      return;
    }

    bodyEl.innerHTML = msgs
      .map((m) => {
        const isUser = m.role === "user";
        const ts = m.timestamp ? relTime(m.timestamp) : "";
        return `
          <div class="codex-turn ${isUser ? "is-user" : "is-assistant"}">
            <div class="codex-turn-head">
              <span class="codex-turn-role">${isUser ? "User" : "Codex"}</span>
              ${ts ? `<span class="codex-turn-time">${esc(ts)}</span>` : ""}
            </div>
            <div class="codex-turn-body" data-i18n-skip="1">${esc(m.text || "")}</div>
          </div>
        `;
      })
      .join("");
    bodyEl.scrollTop = bodyEl.scrollHeight;
  }

  async function submitCodexContinue() {
    if (state.codexModal.continuing || !state.codexModal.sessionId) return;
    const btn = document.getElementById("btn-codex-continue");
    const statusEl = document.getElementById("codex-continue-status");
    const promptEl = document.getElementById("codex-continue-prompt");
    const promptText = (promptEl?.value || "").trim();
    const sess = state.codexModal.detail?.session || (state.codex.sessions || []).find((s) => s.id === state.codexModal.sessionId) || {};

    state.codexModal.continuing = true;
    if (btn) {
      btn.disabled = true;
      btn.textContent = "接力创建中...";
    }
    if (statusEl) {
      statusEl.textContent = "正在导入上下文到本机 Antigravity...";
      statusEl.className = "codex-continue-status";
    }

    try {
      const payload = {
        sessionId: state.codexModal.sessionId,
        prompt: promptText,
        model: typeof activeModel !== "undefined" && activeModel ? activeModel : undefined,
      };
      if (sess.cwd) {
        payload.workspaceUri = sess.cwd.startsWith("file://") ? sess.cwd : `file://${sess.cwd}`;
      }
      const resp = await fetch("/gateway/codex-relay/continue", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Idempotency-Key": state.codexModal.idempotencyKey || genId("codex-continue"),
        },
        body: JSON.stringify(payload),
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok || !data.cascadeId) {
        throw new Error(data.error || `HTTP ${resp.status}`);
      }

      const newId = data.cascadeId;
      if (typeof currentTrajectories === "object" && currentTrajectories) {
        currentTrajectories[newId] = {
          id: newId,
          annotations: { title: data.title || sess.title || "Codex 接力会话" },
          workspaceName: data.workspaceName || sess.workspaceName || "",
          status: "CASCADE_RUN_STATUS_RUNNING",
          stepCount: 1,
          lastModifiedTime: new Date().toISOString(),
        };
      }

      haptic("success");
      closeCodexRelayModal();
      fetchCodexSessions({ force: true, rerender: false });
      if (typeof loadConversations === "function") loadConversations(true);
      if (typeof navigateTo === "function") {
        navigateTo("#/chat/" + encodeURIComponent(newId));
      }
    } catch (err) {
      state.codexModal.continuing = false;
      if (btn) {
        btn.disabled = false;
        btn.textContent = "本地继续";
      }
      if (statusEl) {
        statusEl.textContent = err?.message || "接力失败，请重试";
        statusEl.className = "codex-continue-status is-error";
      }
    }
  }

  // --- Folder Manager & Editor Modal ---

  function ensureFolderModal() {
    let overlay = document.getElementById("sheet-folder-modal");
    if (overlay) return overlay;
    overlay = document.createElement("div");
    overlay.id = "sheet-folder-modal";
    overlay.className = "ios-sheet-overlay hidden";
    overlay.innerHTML = `<div class="ios-sheet-card tall-sheet-card folder-modal-card" id="folder-modal-card"></div>`;
    document.body.appendChild(overlay);
    overlay.addEventListener("click", (e) => {
      if (e.target === overlay) closeFolderModal();
    });
    if (typeof enableSheetPullToDismiss === "function") {
      enableSheetPullToDismiss(overlay, closeFolderModal);
    }
    return overlay;
  }

  function closeFolderModal() {
    const overlay = document.getElementById("sheet-folder-modal");
    if (overlay) overlay.classList.add("hidden");
  }

  function openFolderManager() {
    const overlay = ensureFolderModal();
    const card = document.getElementById("folder-modal-card");
    if (!card) return;

    const folders = state.foldersState.folders || [];
    const items = state.lastTrajectoriesArr || [];

    const rowsHtml = folders.length === 0
      ? `<div class="loading-state" style="padding:28px 0;"><p>还没有自定义分类，点击上方按钮创建</p></div>`
      : folders
          .map((f, idx) => {
            const cnt = countForFolder(f, items);
            return `
              <div class="folder-mgr-row" data-folder-id="${esc(f.id)}">
                <div class="folder-mgr-info">
                  <span class="folder-color-dot lg" style="background:${colorHex(f.color)};"></span>
                  <div class="folder-mgr-text">
                    <div class="folder-mgr-name" data-i18n-skip="1">${esc(f.name)}</div>
                    <div class="folder-mgr-sub">${cnt} 个会话${f.includePureChat ? " · 含纯对话" : ""}</div>
                  </div>
                </div>
                <div class="folder-mgr-actions">
                  <button type="button" class="folder-icon-btn" data-mgr-up="${idx}" ${idx === 0 ? "disabled" : ""} title="上移">↑</button>
                  <button type="button" class="folder-icon-btn" data-mgr-down="${idx}" ${idx === folders.length - 1 ? "disabled" : ""} title="下移">↓</button>
                  <button type="button" class="folder-icon-btn" data-mgr-edit="${esc(f.id)}" title="编辑">编辑</button>
                  <button type="button" class="folder-icon-btn destructive" data-mgr-del="${esc(f.id)}" title="删除">删除</button>
                </div>
              </div>
            `;
          })
          .join("");

    card.innerHTML = `
      <div class="sheet-grabber"></div>
      <div class="sheet-header">
        <button type="button" class="sheet-header-btn primary" id="btn-folder-mgr-add">+ 新建</button>
        <h2 class="sheet-title">管理分类</h2>
        <button type="button" class="sheet-header-btn primary" id="btn-folder-mgr-close">完成</button>
      </div>
      <div class="sheet-body folder-modal-body">
        <div class="ios-grouped-section folder-mgr-list">
          ${rowsHtml}
        </div>
        <div class="settings-note" style="margin:8px 4px;">分类通过网关 <code>/gateway/folders</code> 跨设备实时同步，无需创建系统工作区目录。</div>
      </div>
    `;

    overlay.classList.remove("hidden");

    card.querySelector("#btn-folder-mgr-close")?.addEventListener("click", closeFolderModal);
    card.querySelector("#btn-folder-mgr-add")?.addEventListener("click", () => openFolderEditor(null));

    card.querySelectorAll("[data-mgr-edit]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const fid = btn.getAttribute("data-mgr-edit");
        const found = (state.foldersState.folders || []).find((f) => f.id === fid);
        if (found) openFolderEditor(found);
      });
    });

    card.querySelectorAll("[data-mgr-del]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const fid = btn.getAttribute("data-mgr-del");
        const found = (state.foldersState.folders || []).find((f) => f.id === fid);
        if (!found) return;
        if (!confirm(`确定删除分类「${found.name}」吗？（不会删除里面的对话）`)) return;
        try {
          await patchFolders({ action: "delete_folder", folderId: fid });
          toast("已删除分类");
          openFolderManager();
        } catch (err) {
          toast(err?.message || "删除分类失败", 2600);
        }
      });
    });

    const doReorder = async (fromIdx, toIdx) => {
      const list = (state.foldersState.folders || []).map((f) => f.id);
      if (toIdx < 0 || toIdx >= list.length) return;
      const [moved] = list.splice(fromIdx, 1);
      list.splice(toIdx, 0, moved);
      try {
        await patchFolders({ action: "reorder", folderIds: list });
        openFolderManager();
      } catch (err) {
        toast(err?.message || "排序失败", 2400);
      }
    };

    card.querySelectorAll("[data-mgr-up]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const i = Number(btn.getAttribute("data-mgr-up"));
        doReorder(i, i - 1);
      });
    });
    card.querySelectorAll("[data-mgr-down]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const i = Number(btn.getAttribute("data-mgr-down"));
        doReorder(i, i + 1);
      });
    });
  }

  function openFolderEditor(existingFolder) {
    const overlay = ensureFolderModal();
    const card = document.getElementById("folder-modal-card");
    if (!card) return;

    const isEdit = Boolean(existingFolder && existingFolder.id);
    const draft = {
      id: isEdit ? existingFolder.id : genId("fld"),
      name: isEdit ? existingFolder.name || "" : "",
      color: isEdit ? existingFolder.color || "indigo" : "indigo",
      icon: isEdit ? existingFolder.icon || "folder.fill" : "folder.fill",
      includePureChat: Boolean(isEdit && existingFolder.includePureChat),
      workspaces: isEdit && Array.isArray(existingFolder.workspaces) ? [...existingFolder.workspaces] : [],
      selectedIds: new Set(isEdit && Array.isArray(existingFolder.conversationIds) ? existingFolder.conversationIds : []),
    };

    const allConvs = Object.entries(typeof currentTrajectories === "object" && currentTrajectories ? currentTrajectories : {})
      .filter(([, info]) => !(typeof isSubagentSummary === "function" && isSubagentSummary(info)) && !info?.annotations?.archived)
      .map(([id, info]) => ({ id, ...info }))
      .sort((a, b) => new Date(b.lastModifiedTime || 0) - new Date(a.lastModifiedTime || 0));

    card.innerHTML = `
      <div class="sheet-grabber"></div>
      <div class="sheet-header">
        <button type="button" class="sheet-header-btn" id="btn-folder-edit-cancel">取消</button>
        <h2 class="sheet-title">${isEdit ? "编辑分类" : "新建分类"}</h2>
        <button type="button" class="sheet-header-btn primary" id="btn-folder-edit-save">保存</button>
      </div>
      <div class="sheet-body folder-modal-body">
        <div class="ios-grouped-section">
          <div class="ios-cell between">
            <span class="cell-label">分类名称</span>
            <input type="text" id="input-folder-name" class="fr-cell-input" maxlength="48" placeholder="例如：工作、灵感、代码审查" value="${esc(draft.name)}" autocomplete="off" />
          </div>
          <div class="ios-cell folder-color-row">
            <span class="cell-label">标签颜色</span>
            <div class="folder-color-picker" id="folder-color-picker">
              ${FOLDER_COLORS.map(
                (c) =>
                  `<button type="button" class="folder-color-swatch${draft.color === c.id ? " active" : ""}" data-color="${c.id}" title="${c.label}" style="background:${c.hex};"></button>`
              ).join("")}
            </div>
          </div>
          <label class="ios-cell between" for="input-folder-pure" style="cursor:pointer;">
            <span class="cell-label">自动归入所有纯对话</span>
            <input type="checkbox" id="input-folder-pure" class="ios-switch-input" ${draft.includePureChat ? "checked" : ""} />
          </label>
        </div>

        <div class="quota-section-header-row" style="margin:12px 4px 6px;">
          <div class="quota-section-header" style="margin:0;">选择对话 (<span id="folder-selected-count">${draft.selectedIds.size}</span>)</div>
        </div>
        <div class="folder-conv-search-wrap">
          <input type="search" id="input-folder-conv-search" class="fr-search-input" placeholder="搜索对话标题或工作区..." autocomplete="off" />
        </div>
        <div class="ios-grouped-section folder-conv-picker" id="folder-conv-picker"></div>
        ${isEdit ? `<div class="ios-grouped-section" style="margin-top:12px;"><button type="button" id="btn-folder-edit-delete" class="ios-cell-button destructive">删除此分类</button></div>` : ""}
      </div>
    `;

    overlay.classList.remove("hidden");

    const pickerEl = document.getElementById("folder-conv-picker");
    const countEl = document.getElementById("folder-selected-count");
    const searchEl = document.getElementById("input-folder-conv-search");

    const renderConvChecklist = () => {
      if (!pickerEl) return;
      const q = (searchEl?.value || "").toLowerCase().trim();
      const visible = allConvs.filter((c) => {
        if (!q) return true;
        const tStr = conversationTitle(c).toLowerCase();
        const ws = extractWorkspaceName(c).toLowerCase();
        return tStr.includes(q) || ws.includes(q) || c.id.toLowerCase().includes(q);
      });
      if (visible.length === 0) {
        pickerEl.innerHTML = `<div class="settings-note" style="padding:14px;text-align:center;">暂无可选对话</div>`;
        return;
      }
      pickerEl.innerHTML = visible
        .slice(0, 150)
        .map((c) => {
          const checked = draft.selectedIds.has(c.id);
          const ws = extractWorkspaceName(c) || "Chat";
          return `
            <label class="folder-pick-row">
              <input type="checkbox" class="folder-pick-check" data-pick-cid="${esc(c.id)}" ${checked ? "checked" : ""} />
              <div class="folder-pick-meta">
                <div class="folder-pick-title" data-i18n-skip="1">${esc(conversationTitle(c))}</div>
                <div class="folder-pick-sub" data-i18n-skip="1">${esc(ws)} · ${esc(relTime(c.lastModifiedTime))}</div>
              </div>
            </label>
          `;
        })
        .join("");

      pickerEl.querySelectorAll(".folder-pick-check").forEach((chk) => {
        chk.addEventListener("change", () => {
          const cid = chk.getAttribute("data-pick-cid");
          if (!cid) return;
          if (chk.checked) draft.selectedIds.add(cid);
          else draft.selectedIds.delete(cid);
          if (countEl) countEl.textContent = String(draft.selectedIds.size);
        });
      });
    };

    renderConvChecklist();
    searchEl?.addEventListener("input", renderConvChecklist);

    card.querySelectorAll(".folder-color-swatch").forEach((sw) => {
      sw.addEventListener("click", () => {
        draft.color = sw.getAttribute("data-color") || "indigo";
        card.querySelectorAll(".folder-color-swatch").forEach((el) => {
          el.classList.toggle("active", el === sw);
        });
      });
    });

    card.querySelector("#btn-folder-edit-cancel")?.addEventListener("click", () => {
      if (isEdit && (state.foldersState.folders || []).length > 0) {
        openFolderManager();
      } else {
        closeFolderModal();
      }
    });

    card.querySelector("#btn-folder-edit-delete")?.addEventListener("click", async () => {
      if (!confirm(`确定删除分类「${draft.name}」吗？（不会删除里面的对话）`)) return;
      try {
        await patchFolders({ action: "delete_folder", folderId: draft.id });
        toast("已删除分类");
        closeFolderModal();
      } catch (err) {
        toast(err?.message || "删除分类失败", 2600);
      }
    });

    card.querySelector("#btn-folder-edit-save")?.addEventListener("click", async () => {
      const nameInput = document.getElementById("input-folder-name");
      const name = (nameInput?.value || "").trim();
      if (!name) {
        toast("请输入分类名称", 2000);
        nameInput?.focus();
        return;
      }
      const includePureChat = Boolean(document.getElementById("input-folder-pure")?.checked);
      const saveBtn = card.querySelector("#btn-folder-edit-save");
      if (saveBtn) saveBtn.disabled = true;
      try {
        await patchFolders({
          action: "upsert_folder",
          folder: {
            id: draft.id,
            name,
            icon: draft.icon,
            color: draft.color,
            conversationIds: Array.from(draft.selectedIds),
            workspaces: draft.workspaces,
            includePureChat,
          },
        });
        haptic("success");
        toast(isEdit ? "分类已更新" : "已创建分类");
        closeFolderModal();
        if (!isEdit) {
          setActiveTab(`folder:${draft.id}`);
        }
      } catch (err) {
        toast(err?.message || "保存分类失败", 2600);
        if (saveBtn) saveBtn.disabled = false;
      }
    });

    setTimeout(() => {
      const nameInput = document.getElementById("input-folder-name");
      if (!isEdit && nameInput) nameInput.focus();
    }, 80);
  }

  function openAssignFolderModal(cascadeId, title) {
    if (!cascadeId) return;
    const overlay = ensureFolderModal();
    const card = document.getElementById("folder-modal-card");
    if (!card) return;

    const folders = state.foldersState.folders || [];
    const rowsHtml = folders.length === 0
      ? `<div class="loading-state" style="padding:24px 0;"><p>暂无分类，先新建一个吧</p></div>`
      : folders
          .map((f) => {
            const inFolder = Array.isArray(f.conversationIds) && f.conversationIds.includes(cascadeId);
            return `
              <label class="folder-pick-row">
                <input type="checkbox" class="folder-assign-check" data-assign-fid="${esc(f.id)}" ${inFolder ? "checked" : ""} />
                <span class="folder-color-dot" style="background:${colorHex(f.color)};"></span>
                <div class="folder-pick-meta">
                  <div class="folder-pick-title" data-i18n-skip="1">${esc(f.name)}</div>
                </div>
              </label>
            `;
          })
          .join("");

    card.innerHTML = `
      <div class="sheet-grabber"></div>
      <div class="sheet-header">
        <button type="button" class="sheet-header-btn primary" id="btn-assign-new-folder">+ 新建</button>
        <div class="sheet-title-group">
          <h2 class="sheet-title">归入分类</h2>
          <span class="sheet-subtitle" data-i18n-skip="1">${esc(title || "会话")}</span>
        </div>
        <button type="button" class="sheet-header-btn primary" id="btn-assign-close">完成</button>
      </div>
      <div class="sheet-body folder-modal-body">
        <div class="ios-grouped-section folder-conv-picker">${rowsHtml}</div>
      </div>
    `;

    overlay.classList.remove("hidden");
    card.querySelector("#btn-assign-close")?.addEventListener("click", closeFolderModal);
    card.querySelector("#btn-assign-new-folder")?.addEventListener("click", () => {
      openFolderEditor({
        id: "",
        name: "",
        color: "indigo",
        conversationIds: [cascadeId],
      });
    });

    card.querySelectorAll(".folder-assign-check").forEach((chk) => {
      chk.addEventListener("change", async () => {
        const fid = chk.getAttribute("data-assign-fid");
        if (!fid) return;
        chk.disabled = true;
        try {
          await patchFolders({
            action: chk.checked ? "add_conversation" : "remove_conversation",
            folderId: fid,
            conversationId: cascadeId,
          });
          haptic("selection");
        } catch (err) {
          chk.checked = !chk.checked;
          toast(err?.message || "更新分类失败", 2400);
        } finally {
          chk.disabled = false;
        }
      });
    });
  }

  // --- Enhanced New Sheet Top Section ---

  function buildNewSheetTopHtml() {
    const activeFolder = getActiveFolder();
    const pureTitle = activeFolder
      ? `在「${activeFolder.name}」新建对话（纯对话）`
      : "在当前分类新建对话（纯对话）";
    const pureSub = activeFolder
      ? `新纯对话将自动归入分类「${activeFolder.name}」，无需工作区`
      : "不关联任何工作区，直接开始自由对话";

    return `
      <div class="new-sheet-quick-section">
        <div class="project-select-card chat-card" data-mode="chat-current-folder" data-folder-id="${esc(activeFolder?.id || "")}">
          <div class="project-card-icon indigo">
            <svg width="21" height="21" viewBox="0 0 24 24" fill="currentColor">
              <path d="M20 2H4c-1.1 0-2 .9-2 2v18l4-4h14c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2zm-2 12H6v-2h12v2zm0-3H6V9h12v2zm0-3H6V6h12v2z"/>
            </svg>
          </div>
          <div class="project-card-info">
            <div class="project-card-title-row">
              <span class="project-card-title" data-i18n-skip="1">${esc(pureTitle)}</span>
              <span class="project-card-badge indigo">纯对话</span>
            </div>
            <span class="project-card-subtitle" data-i18n-skip="1">${esc(pureSub)}</span>
          </div>
          <svg class="project-card-chevron" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round">
            <polyline points="9 18 15 12 9 6"></polyline>
          </svg>
        </div>

        <div class="project-select-card folder-create-card" data-mode="new-folder">
          <div class="project-card-icon teal">
            <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"></path>
              <line x1="12" y1="11" x2="12" y2="17"></line>
              <line x1="9" y1="14" x2="15" y2="14"></line>
            </svg>
          </div>
          <div class="project-card-info">
            <div class="project-card-title-row">
              <span class="project-card-title">新建分类</span>
              <span class="project-card-badge gray">跨端同步</span>
            </div>
            <span class="project-card-subtitle">创建自定义对话分类，免去建立系统文件夹</span>
          </div>
          <svg class="project-card-chevron" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round">
            <polyline points="9 18 15 12 9 6"></polyline>
          </svg>
        </div>
      </div>
    `;
  }

  // --- Custom VPS Relay Settings Subpage (#settings-sub-relay) ---

  async function fetchRelayConfig() {
    state.relayLoading = true;
    try {
      const resp = await fetch("/gateway/relay-config");
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok) {
        throw new Error(data.error || `HTTP ${resp.status}`);
      }
      state.relayConfig = data;
      updateRelaySummaryUI(data);
      return data;
    } catch (err) {
      state.relayStatusKind = "error";
      state.relayStatusMsg = err?.message || "读取中继配置失败";
      return null;
    } finally {
      state.relayLoading = false;
    }
  }

  function updateRelaySummaryUI(cfg) {
    const summaryEl = document.getElementById("settings-custom-relay-summary");
    if (!summaryEl || !cfg) return;
    if (cfg.enabled) {
      summaryEl.textContent = cfg.restartRequired ? "待重启生效" : "已启用";
    } else {
      summaryEl.textContent = "未启用";
    }
  }

  async function mountCustomRelaySubpage() {
    const container = document.getElementById("settings-sub-relay");
    if (!container) return;
    state.relayTestResult = null;
    state.relayStatusMsg = "";
    state.relayStatusKind = "";
    container.innerHTML = `<div class="loading-state" style="padding:28px 0;"><div class="ios-spinner"></div><p>正在读取中继配置...</p></div>`;
    await fetchRelayConfig();
    renderCustomRelaySubpage();
  }

  function renderCustomRelaySubpage() {
    const container = document.getElementById("settings-sub-relay");
    if (!container) return;
    const cfg = state.relayConfig;
    if (!cfg) {
      container.innerHTML = `
        <div class="relay-feedback-banner is-error">${esc(state.relayStatusMsg || "无法读取自建 VPS 中继配置（需已配对设备或本机访问）")}</div>
        <div class="ios-grouped-section" style="margin-top:10px;">
          <button type="button" class="ios-cell-button" id="btn-relay-reload">重试读取</button>
        </div>
      `;
      container.querySelector("#btn-relay-reload")?.addEventListener("click", mountCustomRelaySubpage);
      return;
    }

    const modeLabel = cfg.mode === "byo-relay" ? "自建 VPS 中继" : "官方中继 / 直连";
    const tokenPlaceholder = cfg.tokenConfigured
      ? `已配置 (${cfg.tokenPreview || "••••"})，留空保持不变`
      : "输入 mgy-relay 访问令牌";

    const overrideBannerHtml = cfg.envOverrideWarning
      ? `<div class="relay-warning-card"><strong>环境变量覆盖提醒</strong><div>${esc(cfg.envOverrideWarning)}</div></div>`
      : "";

    const restartBannerHtml = cfg.restartRequired
      ? `<div class="relay-restart-card">
           <span>配置已写入 <code>.env</code>，需重启网关后生效。</span>
           <button type="button" class="fr-inline-btn primary" id="btn-relay-restart-banner">立即重启</button>
         </div>`
      : "";

    let testHtml = "";
    if (state.relayTestResult) {
      const tr = state.relayTestResult;
      if (tr.ok) {
        const meta = [
          tr.latencyMs ? `${tr.latencyMs}ms` : "",
          tr.service || "",
          tr.version ? `v${tr.version}` : "",
          typeof tr.activeTunnels === "number" ? `${tr.activeTunnels} 隧道` : "",
        ].filter(Boolean).join(" · ");
        testHtml = `<div class="relay-feedback-banner is-success">✓ 连接成功${meta ? ` (${esc(meta)})` : ""}</div>`;
      } else {
        testHtml = `<div class="relay-feedback-banner is-error">✕ 连接测试失败：${esc(tr.error || `HTTP ${tr.statusCode || "?"}`)}</div>`;
      }
    }

    const statusHtml = state.relayStatusMsg
      ? `<div class="relay-feedback-banner ${state.relayStatusKind === "error" ? "is-error" : "is-success"}">${esc(state.relayStatusMsg)}</div>`
      : "";

    container.innerHTML = `
      ${overrideBannerHtml}
      ${restartBannerHtml}

      <div class="quota-section-header" style="margin:6px 4px 6px;">当前状态</div>
      <div class="ios-grouped-section">
        <div class="ios-cell between">
          <span class="cell-label">运行模式</span>
          <span class="status-badge ${cfg.enabled ? "connected" : "disconnected"}">${esc(modeLabel)}</span>
        </div>
        ${cfg.envFilePath ? `<div class="ios-cell between"><span class="cell-label">配置文件</span><span class="cell-value monospaced relay-path-val" title="${esc(cfg.envFilePath)}" data-i18n-skip="1">${esc(cfg.envFilePath)}</span></div>` : ""}
      </div>

      <div class="quota-section-header" style="margin:14px 4px 6px;">自建 VPS 中继参数</div>
      <div class="ios-grouped-section">
        <label class="ios-cell between" for="relay-cfg-enabled" style="cursor:pointer;">
          <span class="cell-label">启用自建 VPS 中继</span>
          <input type="checkbox" id="relay-cfg-enabled" class="ios-switch-input" ${cfg.enabled ? "checked" : ""} />
        </label>
        <div class="ios-cell relay-field-cell">
          <label class="cell-label" for="relay-cfg-endpoint">中继控制地址 (Endpoint)</label>
          <input type="url" id="relay-cfg-endpoint" class="fr-field-input" placeholder="https://relay.example.com" value="${esc(cfg.endpoint || "")}" autocomplete="off" spellcheck="false" />
        </div>
        <div class="ios-cell relay-field-cell">
          <label class="cell-label" for="relay-cfg-token">访问令牌 (Token)</label>
          <input type="password" id="relay-cfg-token" class="fr-field-input" placeholder="${esc(tokenPlaceholder)}" value="" autocomplete="new-password" />
        </div>
        <div class="ios-cell relay-field-cell">
          <label class="cell-label" for="relay-cfg-public-url">公网访问地址 (Public URL，可选)</label>
          <input type="url" id="relay-cfg-public-url" class="fr-field-input" placeholder="留空默认与 Endpoint 一致" value="${esc(cfg.publicUrl || "")}" autocomplete="off" spellcheck="false" />
        </div>
        <label class="ios-cell between" for="relay-cfg-disable-web" style="cursor:pointer;">
          <div class="compact-subtext">
            <span class="cell-label">中继禁止暴露 Web 页面</span>
            <span class="compact-subdesc">仅允许原生 App / API 通过中继访问 (disableWeb)</span>
          </div>
          <input type="checkbox" id="relay-cfg-disable-web" class="ios-switch-input" ${cfg.disableWeb ? "checked" : ""} />
        </label>
      </div>

      ${testHtml}
      ${statusHtml}

      <div class="relay-actions-grid">
        <button type="button" class="fr-secondary-btn" id="btn-relay-test">测试连接</button>
        <button type="button" class="fr-primary-btn" id="btn-relay-save">保存配置</button>
      </div>

      <div class="ios-grouped-section" style="margin-top:12px;">
        <button type="button" class="ios-cell-button" id="btn-relay-restart">
          <span>重启网关使中继配置生效</span>
        </button>
      </div>
      <div class="settings-note" style="margin:6px 4px 16px;">保存会原子更新本机 <code>~/.multigravity/.env</code>，点击「重启网关」即可热加载新配置，预计 3~5 秒自动重连。</div>
    `;

    container.querySelector("#btn-relay-test")?.addEventListener("click", handleTestRelay);
    container.querySelector("#btn-relay-save")?.addEventListener("click", handleSaveRelay);
    container.querySelector("#btn-relay-restart")?.addEventListener("click", handleRestartRelay);
    container.querySelector("#btn-relay-restart-banner")?.addEventListener("click", handleRestartRelay);
  }

  function readRelayFormValues() {
    return {
      enabled: Boolean(document.getElementById("relay-cfg-enabled")?.checked),
      endpoint: (document.getElementById("relay-cfg-endpoint")?.value || "").trim(),
      token: (document.getElementById("relay-cfg-token")?.value || "").trim(),
      publicUrl: (document.getElementById("relay-cfg-public-url")?.value || "").trim(),
      disableWeb: Boolean(document.getElementById("relay-cfg-disable-web")?.checked),
    };
  }

  async function handleTestRelay() {
    const btn = document.getElementById("btn-relay-test");
    const form = readRelayFormValues();
    if (!form.endpoint) {
      state.relayTestResult = { ok: false, error: "请先输入中继控制地址 (Endpoint)" };
      renderCustomRelaySubpage();
      return;
    }
    if (btn) {
      btn.disabled = true;
      btn.textContent = "测试中...";
    }
    state.relayStatusMsg = "";
    try {
      const resp = await fetch("/gateway/relay-config/test", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ endpoint: form.endpoint }),
      });
      const data = await resp.json().catch(() => ({}));
      state.relayTestResult = data && typeof data.ok === "boolean" ? data : { ok: false, error: data.error || `HTTP ${resp.status}` };
    } catch (err) {
      state.relayTestResult = { ok: false, error: err?.message || "网络异常" };
    }
    // Preserve edited inputs across re-render
    if (state.relayConfig) {
      state.relayConfig = { ...state.relayConfig, enabled: form.enabled, endpoint: form.endpoint, publicUrl: form.publicUrl, disableWeb: form.disableWeb };
    }
    renderCustomRelaySubpage();
    if (form.token) {
      const tkEl = document.getElementById("relay-cfg-token");
      if (tkEl) tkEl.value = form.token;
    }
  }

  async function handleSaveRelay() {
    const btn = document.getElementById("btn-relay-save");
    const form = readRelayFormValues();
    if (btn) {
      btn.disabled = true;
      btn.textContent = "保存中...";
    }
    state.relayStatusMsg = "";
    try {
      const payload = {
        enabled: form.enabled,
        endpoint: form.endpoint,
        publicUrl: form.publicUrl,
        disableWeb: form.disableWeb,
      };
      if (form.token) payload.token = form.token;

      const resp = await fetch("/gateway/relay-config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok) {
        throw new Error(data.error || `HTTP ${resp.status}`);
      }
      state.relayConfig = data;
      updateRelaySummaryUI(data);
      state.relayStatusKind = "success";
      state.relayStatusMsg = data.restartRequired
        ? "✓ 配置已保存，请重启网关使更改生效"
        : "✓ 中继配置已保存";
      haptic("success");
    } catch (err) {
      state.relayStatusKind = "error";
      state.relayStatusMsg = err?.message || "保存失败";
      if (state.relayConfig) {
        state.relayConfig = { ...state.relayConfig, enabled: form.enabled, endpoint: form.endpoint, publicUrl: form.publicUrl, disableWeb: form.disableWeb };
      }
    }
    renderCustomRelaySubpage();
  }

  async function handleRestartRelay() {
    if (!confirm("确定重启本机网关以加载最新中继配置吗？连接将短暂中断 3~5 秒。")) return;
    const btn = document.getElementById("btn-relay-restart");
    if (btn) btn.disabled = true;
    state.relayStatusMsg = "";
    try {
      const resp = await fetch("/gateway/relay-config/restart", { method: "POST" });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok) {
        throw new Error(data.error || `HTTP ${resp.status}`);
      }
      state.relayStatusKind = "success";
      state.relayStatusMsg = data.message || "网关正在重启，请稍候 3~5 秒后自动重连...";
      if (state.relayConfig) state.relayConfig.restartRequired = false;
      renderCustomRelaySubpage();
      toast(state.relayStatusMsg, 4000);
      setTimeout(() => {
        fetchRelayConfig().then(() => {
          const sub = document.getElementById("settings-sub-relay");
          if (sub && !sub.classList.contains("hidden")) renderCustomRelaySubpage();
        });
      }, 4500);
    } catch (err) {
      state.relayStatusKind = "error";
      state.relayStatusMsg = err?.message || "触发重启失败";
      renderCustomRelaySubpage();
    }
  }

  function init() {
    if (state.initialized) return;
    state.initialized = true;
    ensureFolderBarEl();
    fetchFolders({ rerender: true });
    fetchCodexSessions({ force: false, rerender: true });
    fetchRelayConfig();
  }

  window.FoldersRelay = {
    init,
    fetchFolders,
    fetchCodexSessions,
    onFoldersChangedEvent,
    renderFolderBar,
    renderCodexRelayList,
    getActiveTab: () => state.activeTab,
    getActiveFolder,
    isCodexRelayActive: () => state.activeTab === "codex_relay",
    matchesFolder,
    setActiveTab,
    syncFromNavFlags,
    addConversationToFolder,
    removeConversationFromFolder,
    openFolderEditor,
    openFolderManager,
    openAssignFolderModal,
    openCodexRelayModal,
    buildNewSheetTopHtml,
    mountCustomRelaySubpage,
    refreshRelaySummary: fetchRelayConfig,
  };
})();

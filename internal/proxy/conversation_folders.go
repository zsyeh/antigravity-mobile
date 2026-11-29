package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"antigravity-mobile/internal/config"
)

const (
	maxConversationFolders   = 64
	maxFolderNameRunes       = 48
	maxFolderIDLength        = 64
	maxFolderConversations   = 2000
	maxFolderWorkspaces      = 128
	maxFoldersRequestBodyLen = 512 * 1024
)

// ConversationFolder represents a user-defined folder that groups conversations
// by explicit conversation IDs and/or auto-included workspace names.
type ConversationFolder struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Icon            string   `json:"icon,omitempty"`
	Color           string   `json:"color,omitempty"`
	ConversationIDs []string `json:"conversationIds,omitempty"`
	Workspaces      []string `json:"workspaces,omitempty"`
	IncludePureChat bool     `json:"includePureChat,omitempty"`
}

// ConversationFoldersStore is the persisted JSON structure in conversation_folders.json.
type ConversationFoldersStore struct {
	Version   int                  `json:"version"`
	Revision  int64                `json:"revision"`
	UpdatedAt string               `json:"updatedAt,omitempty"`
	Folders   []ConversationFolder `json:"folders"`
}

// ConversationFoldersResponse is returned by /gateway/folders.
type ConversationFoldersResponse struct {
	Version   int                  `json:"version"`
	Revision  int64                `json:"revision"`
	UpdatedAt string               `json:"updatedAt,omitempty"`
	Folders   []ConversationFolder `json:"folders"`
}

// ConversationFoldersState is an alias for ConversationFoldersResponse.
type ConversationFoldersState = ConversationFoldersResponse

// ConversationFolderMutationRequest is accepted by PATCH /gateway/folders.
type ConversationFolderMutationRequest struct {
	Action           string              `json:"action"` // "add_conversation" | "remove_conversation" | "upsert_folder" | "delete_folder" | "reorder"
	FolderID         string              `json:"folderId,omitempty"`
	ConversationID   string              `json:"conversationId,omitempty"`
	ConversationIDs  []string            `json:"conversationIds,omitempty"`
	Folder           *ConversationFolder `json:"folder,omitempty"`
	FolderIDs        []string            `json:"folderIds,omitempty"`
	ExpectedRevision *int64              `json:"expectedRevision,omitempty"`
}

type folderValidationError struct {
	msg string
}

func (e *folderValidationError) Error() string { return e.msg }

type folderNotFoundError struct {
	msg string
}

func (e *folderNotFoundError) Error() string { return e.msg }

type folderRevisionConflictError struct {
	Current ConversationFoldersResponse
}

func (e *folderRevisionConflictError) Error() string {
	return fmt.Sprintf("conversation folders revision conflict (current revision: %d)", e.Current.Revision)
}

var conversationFoldersMu sync.RWMutex

func getConversationFoldersFilePath() string {
	return filepath.Join(config.GetDataDir(), "conversation_folders.json")
}

func sanitizeFolderColor(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "indigo", "blue", "teal", "emerald", "amber", "coral", "purple", "pink", "slate":
		return strings.ToLower(strings.TrimSpace(raw))
	case "green":
		return "emerald"
	case "orange", "yellow":
		return "amber"
	case "red":
		return "coral"
	case "gray", "grey":
		return "slate"
	default:
		return "indigo"
	}
}

func sanitizeFolderIcon(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 48 {
		return "folder.fill"
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-'
		if !ok {
			return "folder.fill"
		}
	}
	return s
}

func dedupStrings(raw []string, limit int) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		v := strings.TrimSpace(item)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func canonicalizeFolderConversationID(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if root := strings.TrimSpace(ResolveVisibleRootCascadeID(v)); root != "" {
		return root
	}
	return v
}

func canonicalizeAndDedupConversationIDs(raw []string, limit int) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		v := canonicalizeFolderConversationID(item)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeSingleConversationFolder(f ConversationFolder, index int) (ConversationFolder, error) {
	id := strings.TrimSpace(f.ID)
	if id == "" {
		if index >= 0 {
			return ConversationFolder{}, &folderValidationError{msg: fmt.Sprintf("folder at index %d has empty id", index)}
		}
		return ConversationFolder{}, &folderValidationError{msg: "folder id is required"}
	}
	if runes := []rune(id); len(runes) > maxFolderIDLength {
		id = string(runes[:maxFolderIDLength])
	}

	name := strings.TrimSpace(f.Name)
	if name == "" {
		if index >= 0 {
			return ConversationFolder{}, &folderValidationError{msg: fmt.Sprintf("folder at index %d has empty name", index)}
		}
		return ConversationFolder{}, &folderValidationError{msg: "folder name is required"}
	}
	if runes := []rune(name); len(runes) > maxFolderNameRunes {
		name = string(runes[:maxFolderNameRunes])
	}

	return ConversationFolder{
		ID:              id,
		Name:            name,
		Icon:            sanitizeFolderIcon(f.Icon),
		Color:           sanitizeFolderColor(f.Color),
		ConversationIDs: canonicalizeAndDedupConversationIDs(f.ConversationIDs, maxFolderConversations),
		Workspaces:      dedupStrings(f.Workspaces, maxFolderWorkspaces),
		IncludePureChat: f.IncludePureChat,
	}, nil
}

func normalizeAndValidateConversationFolders(raw []ConversationFolder) ([]ConversationFolder, error) {
	if len(raw) > maxConversationFolders {
		return nil, &folderValidationError{msg: fmt.Sprintf("too many folders (max %d)", maxConversationFolders)}
	}
	out := make([]ConversationFolder, 0, len(raw))
	seenIDs := make(map[string]bool, len(raw))

	for i, f := range raw {
		norm, err := normalizeSingleConversationFolder(f, i)
		if err != nil {
			return nil, err
		}
		if seenIDs[norm.ID] {
			continue
		}
		seenIDs[norm.ID] = true
		out = append(out, norm)
	}
	return out, nil
}

func loadConversationFoldersLocked() (ConversationFoldersResponse, error) {
	filePath := getConversationFoldersFilePath()
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return ConversationFoldersResponse{
				Version:  1,
				Revision: 0,
				Folders:  []ConversationFolder{},
			}, nil
		}
		return ConversationFoldersResponse{}, fmt.Errorf("failed to read conversation folders: %w", err)
	}

	var store ConversationFoldersStore
	if err := json.Unmarshal(data, &store); err != nil {
		return ConversationFoldersResponse{}, fmt.Errorf("failed to parse conversation folders: %w", err)
	}
	if store.Version == 0 {
		store.Version = 1
	}
	if store.Folders == nil {
		store.Folders = []ConversationFolder{}
	}
	if store.Revision == 0 && (len(store.Folders) > 0 || store.UpdatedAt != "") {
		store.Revision = 1
	}
	return ConversationFoldersResponse{
		Version:   store.Version,
		Revision:  store.Revision,
		UpdatedAt: store.UpdatedAt,
		Folders:   store.Folders,
	}, nil
}

func persistConversationFoldersLocked(folders []ConversationFolder, nextRevision int64) (ConversationFoldersResponse, error) {
	if folders == nil {
		folders = []ConversationFolder{}
	}
	if nextRevision < 1 {
		nextRevision = 1
	}

	filePath := getConversationFoldersFilePath()
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return ConversationFoldersResponse{}, fmt.Errorf("failed to create data directory: %w", err)
	}

	updatedAt := time.Now().UTC().Format(time.RFC3339)
	store := ConversationFoldersStore{
		Version:   1,
		Revision:  nextRevision,
		UpdatedAt: updatedAt,
		Folders:   folders,
	}

	buf, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return ConversationFoldersResponse{}, fmt.Errorf("failed to encode conversation folders: %w", err)
	}

	tmpFile := fmt.Sprintf("%s.tmp.%d", filePath, time.Now().UnixNano())
	if err := os.WriteFile(tmpFile, buf, 0600); err != nil {
		return ConversationFoldersResponse{}, fmt.Errorf("failed to write temp conversation folders file: %w", err)
	}
	_ = os.Chmod(tmpFile, 0600)
	if err := os.Rename(tmpFile, filePath); err != nil {
		_ = os.Remove(tmpFile)
		return ConversationFoldersResponse{}, fmt.Errorf("failed to replace conversation folders file: %w", err)
	}

	return ConversationFoldersResponse{
		Version:   1,
		Revision:  nextRevision,
		UpdatedAt: updatedAt,
		Folders:   folders,
	}, nil
}

func loadConversationFolders() (ConversationFoldersResponse, error) {
	conversationFoldersMu.RLock()
	defer conversationFoldersMu.RUnlock()
	return loadConversationFoldersLocked()
}

func saveConversationFolders(raw []ConversationFolder, expectedRevision *int64) (ConversationFoldersResponse, error) {
	normalized, err := normalizeAndValidateConversationFolders(raw)
	if err != nil {
		return ConversationFoldersResponse{}, err
	}

	conversationFoldersMu.Lock()
	defer conversationFoldersMu.Unlock()

	current, err := loadConversationFoldersLocked()
	if err != nil {
		return ConversationFoldersResponse{}, err
	}
	if expectedRevision != nil && *expectedRevision > 0 && *expectedRevision != current.Revision {
		return ConversationFoldersResponse{}, &folderRevisionConflictError{Current: current}
	}

	return persistConversationFoldersLocked(normalized, current.Revision+1)
}

func resetConversationFolders(expectedRevision *int64) (ConversationFoldersResponse, error) {
	conversationFoldersMu.Lock()
	defer conversationFoldersMu.Unlock()

	current, err := loadConversationFoldersLocked()
	if err != nil {
		return ConversationFoldersResponse{}, err
	}
	if expectedRevision != nil && *expectedRevision > 0 && *expectedRevision != current.Revision {
		return ConversationFoldersResponse{}, &folderRevisionConflictError{Current: current}
	}

	return persistConversationFoldersLocked([]ConversationFolder{}, current.Revision+1)
}

func applyConversationFolderMutation(req ConversationFolderMutationRequest) (ConversationFoldersResponse, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		return ConversationFoldersResponse{}, &folderValidationError{msg: "action is required"}
	}

	conversationFoldersMu.Lock()
	defer conversationFoldersMu.Unlock()

	current, err := loadConversationFoldersLocked()
	if err != nil {
		return ConversationFoldersResponse{}, err
	}
	if req.ExpectedRevision != nil && *req.ExpectedRevision > 0 && *req.ExpectedRevision != current.Revision {
		return ConversationFoldersResponse{}, &folderRevisionConflictError{Current: current}
	}

	folders := make([]ConversationFolder, len(current.Folders))
	for i, f := range current.Folders {
		cp := f
		if len(f.ConversationIDs) > 0 {
			cp.ConversationIDs = append([]string(nil), f.ConversationIDs...)
		}
		if len(f.Workspaces) > 0 {
			cp.Workspaces = append([]string(nil), f.Workspaces...)
		}
		folders[i] = cp
	}

	collectConvIDs := func() []string {
		raw := make([]string, 0, 1+len(req.ConversationIDs))
		if strings.TrimSpace(req.ConversationID) != "" {
			raw = append(raw, req.ConversationID)
		}
		raw = append(raw, req.ConversationIDs...)
		return raw
	}

	switch action {
	case "add_conversation":
		folderID := strings.TrimSpace(req.FolderID)
		if folderID == "" {
			return ConversationFoldersResponse{}, &folderValidationError{msg: "folderId is required for add_conversation"}
		}
		toAdd := canonicalizeAndDedupConversationIDs(collectConvIDs(), maxFolderConversations)
		if len(toAdd) == 0 {
			return ConversationFoldersResponse{}, &folderValidationError{msg: "conversationId or conversationIds is required for add_conversation"}
		}
		idx := -1
		for i := range folders {
			if folders[i].ID == folderID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return ConversationFoldersResponse{}, &folderNotFoundError{msg: fmt.Sprintf("folder %q not found", folderID)}
		}
		merged := append(append([]string(nil), folders[idx].ConversationIDs...), toAdd...)
		folders[idx].ConversationIDs = canonicalizeAndDedupConversationIDs(merged, maxFolderConversations)

	case "remove_conversation":
		rawToRemove := collectConvIDs()
		if len(rawToRemove) == 0 {
			return ConversationFoldersResponse{}, &folderValidationError{msg: "conversationId or conversationIds is required for remove_conversation"}
		}
		removeSet := make(map[string]bool, len(rawToRemove)*2)
		for _, id := range rawToRemove {
			t := strings.TrimSpace(id)
			if t == "" {
				continue
			}
			removeSet[t] = true
			if canon := canonicalizeFolderConversationID(t); canon != "" {
				removeSet[canon] = true
			}
		}
		folderID := strings.TrimSpace(req.FolderID)
		matchedFolder := false
		for i := range folders {
			if folderID != "" && folders[i].ID != folderID {
				continue
			}
			matchedFolder = true
			if len(folders[i].ConversationIDs) == 0 {
				continue
			}
			kept := make([]string, 0, len(folders[i].ConversationIDs))
			for _, cid := range folders[i].ConversationIDs {
				if removeSet[cid] || removeSet[canonicalizeFolderConversationID(cid)] {
					continue
				}
				kept = append(kept, cid)
			}
			if len(kept) == 0 {
				folders[i].ConversationIDs = nil
			} else {
				folders[i].ConversationIDs = kept
			}
		}
		if folderID != "" && !matchedFolder {
			return ConversationFoldersResponse{}, &folderNotFoundError{msg: fmt.Sprintf("folder %q not found", folderID)}
		}

	case "upsert_folder":
		if req.Folder == nil {
			return ConversationFoldersResponse{}, &folderValidationError{msg: "folder is required for upsert_folder"}
		}
		norm, valErr := normalizeSingleConversationFolder(*req.Folder, -1)
		if valErr != nil {
			return ConversationFoldersResponse{}, valErr
		}
		replaced := false
		for i := range folders {
			if folders[i].ID == norm.ID {
				folders[i] = norm
				replaced = true
				break
			}
		}
		if !replaced {
			if len(folders) >= maxConversationFolders {
				return ConversationFoldersResponse{}, &folderValidationError{msg: fmt.Sprintf("too many folders (max %d)", maxConversationFolders)}
			}
			folders = append(folders, norm)
		}

	case "delete_folder":
		folderID := strings.TrimSpace(req.FolderID)
		if folderID == "" && req.Folder != nil {
			folderID = strings.TrimSpace(req.Folder.ID)
		}
		if folderID == "" {
			return ConversationFoldersResponse{}, &folderValidationError{msg: "folderId is required for delete_folder"}
		}
		found := false
		kept := make([]ConversationFolder, 0, len(folders))
		for _, f := range folders {
			if f.ID == folderID {
				found = true
				continue
			}
			kept = append(kept, f)
		}
		if !found {
			return ConversationFoldersResponse{}, &folderNotFoundError{msg: fmt.Sprintf("folder %q not found", folderID)}
		}
		folders = kept

	case "reorder":
		if len(req.FolderIDs) == 0 {
			return ConversationFoldersResponse{}, &folderValidationError{msg: "folderIds is required for reorder"}
		}
		byID := make(map[string]ConversationFolder, len(folders))
		for _, f := range folders {
			byID[f.ID] = f
		}
		reordered := make([]ConversationFolder, 0, len(folders))
		placed := make(map[string]bool, len(folders))
		for _, rawID := range req.FolderIDs {
			id := strings.TrimSpace(rawID)
			if id == "" || placed[id] {
				continue
			}
			if f, ok := byID[id]; ok {
				reordered = append(reordered, f)
				placed[id] = true
			}
		}
		// Preserve any existing folders omitted from folderIds in their prior order.
		for _, f := range folders {
			if !placed[f.ID] {
				reordered = append(reordered, f)
			}
		}
		folders = reordered

	default:
		return ConversationFoldersResponse{}, &folderValidationError{msg: fmt.Sprintf("unsupported folder mutation action: %q", req.Action)}
	}

	normalized, err := normalizeAndValidateConversationFolders(folders)
	if err != nil {
		return ConversationFoldersResponse{}, err
	}
	return persistConversationFoldersLocked(normalized, current.Revision+1)
}

// PruneDeletedConversationsFromFolders removes deleted conversation IDs (and their canonical root IDs)
// from all saved folders in conversation_folders.json. Returns the updated state, whether anything changed,
// and any disk I/O error.
func PruneDeletedConversationsFromFolders(ids []string) (ConversationFoldersResponse, bool, error) {
	if len(ids) == 0 {
		return ConversationFoldersResponse{}, false, nil
	}
	deleteSet := make(map[string]bool, len(ids)*2)
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		deleteSet[id] = true
		if root := canonicalizeFolderConversationID(id); root != "" {
			deleteSet[root] = true
		}
	}
	if len(deleteSet) == 0 {
		return ConversationFoldersResponse{}, false, nil
	}

	conversationFoldersMu.Lock()
	defer conversationFoldersMu.Unlock()

	filePath := getConversationFoldersFilePath()
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return ConversationFoldersResponse{Version: 1, Revision: 0, Folders: []ConversationFolder{}}, false, nil
	}

	current, err := loadConversationFoldersLocked()
	if err != nil {
		return ConversationFoldersResponse{}, false, err
	}

	changed := false
	updatedFolders := make([]ConversationFolder, len(current.Folders))
	for i, f := range current.Folders {
		cp := f
		if len(f.ConversationIDs) > 0 {
			kept := make([]string, 0, len(f.ConversationIDs))
			for _, cid := range f.ConversationIDs {
				if deleteSet[cid] || deleteSet[canonicalizeFolderConversationID(cid)] {
					changed = true
					continue
				}
				kept = append(kept, cid)
			}
			if len(kept) == 0 {
				cp.ConversationIDs = nil
			} else {
				cp.ConversationIDs = kept
			}
		}
		updatedFolders[i] = cp
	}

	if !changed {
		return current, false, nil
	}
	saved, err := persistConversationFoldersLocked(updatedFolders, current.Revision+1)
	if err != nil {
		return ConversationFoldersResponse{}, false, err
	}
	return saved, true, nil
}

// PruneDeletedConversationsFromFolders removes deleted conversation IDs from all saved folders
// and broadcasts a folders_changed WebSocket event when any folder was modified.
func (p *Proxy) PruneDeletedConversationsFromFolders(ids []string) (bool, error) {
	resp, changed, err := PruneDeletedConversationsFromFolders(ids)
	if err != nil || !changed {
		return changed, err
	}
	if p != nil {
		p.events.BroadcastFoldersChanged(resp.Revision, resp.UpdatedAt)
	}
	return true, nil
}

func parseIfMatchRevision(r *http.Request) (*int64, error) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" || raw == "*" {
		return nil, nil
	}
	s := strings.TrimPrefix(raw, "W/")
	s = strings.Trim(strings.TrimSpace(s), `"`)
	if s == "" || s == "*" {
		return nil, nil
	}
	rev, err := strconv.ParseInt(s, 10, 64)
	if err != nil || rev < 0 {
		return nil, &folderValidationError{msg: fmt.Sprintf("invalid If-Match revision header: %q", raw)}
	}
	return &rev, nil
}

func writeFolderError(w http.ResponseWriter, err error) {
	var conflictErr *folderRevisionConflictError
	if errors.As(err, &conflictErr) {
		writeWorkflowTemplatesJSON(w, http.StatusConflict, map[string]any{
			"error": conflictErr.Error(),
			"code":  "revision_conflict",
			"state": conflictErr.Current,
		})
		return
	}
	var valErr *folderValidationError
	if errors.As(err, &valErr) {
		writeJSONError(w, valErr.Error(), http.StatusBadRequest)
		return
	}
	var notFoundErr *folderNotFoundError
	if errors.As(err, &notFoundErr) {
		writeJSONError(w, notFoundErr.Error(), http.StatusNotFound)
		return
	}
	writeJSONError(w, err.Error(), http.StatusInternalServerError)
}

func writeConversationFoldersResponse(w http.ResponseWriter, resp ConversationFoldersResponse) {
	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, resp.Revision))
	writeWorkflowTemplatesJSON(w, http.StatusOK, resp)
}

// HandleConversationFolderMutation handles PATCH /gateway/folders for atomic single-folder
// or single-conversation mutations under the server lock.
func (p *Proxy) HandleConversationFolderMutation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPatch && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req ConversationFolderMutationRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxFoldersRequestBodyLen)).Decode(&req); err != nil {
		writeJSONError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.ExpectedRevision == nil {
		headerRev, err := parseIfMatchRevision(r)
		if err != nil {
			writeFolderError(w, err)
			return
		}
		req.ExpectedRevision = headerRev
	}

	resp, err := applyConversationFolderMutation(req)
	if err != nil {
		writeFolderError(w, err)
		return
	}
	p.events.BroadcastFoldersChanged(resp.Revision, resp.UpdatedAt)
	writeConversationFoldersResponse(w, resp)
}

// HandleConversationFolders handles GET, PUT/POST, PATCH, and DELETE /gateway/folders.
func (p *Proxy) HandleConversationFolders(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		resp, err := loadConversationFolders()
		if err != nil {
			writeJSONError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeConversationFoldersResponse(w, resp)

	case http.MethodPut, http.MethodPost:
		var req struct {
			Folders          []ConversationFolder `json:"folders"`
			ExpectedRevision *int64               `json:"expectedRevision,omitempty"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxFoldersRequestBodyLen)).Decode(&req); err != nil {
			writeJSONError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if req.Folders == nil {
			writeJSONError(w, "folders array is required", http.StatusBadRequest)
			return
		}
		expectedRev := req.ExpectedRevision
		if expectedRev == nil {
			headerRev, err := parseIfMatchRevision(r)
			if err != nil {
				writeFolderError(w, err)
				return
			}
			expectedRev = headerRev
		}
		resp, err := saveConversationFolders(req.Folders, expectedRev)
		if err != nil {
			writeFolderError(w, err)
			return
		}
		p.events.BroadcastFoldersChanged(resp.Revision, resp.UpdatedAt)
		writeConversationFoldersResponse(w, resp)

	case http.MethodPatch:
		p.HandleConversationFolderMutation(w, r)

	case http.MethodDelete:
		expectedRev, err := parseIfMatchRevision(r)
		if err != nil {
			writeFolderError(w, err)
			return
		}
		resp, err := resetConversationFolders(expectedRev)
		if err != nil {
			writeFolderError(w, err)
			return
		}
		p.events.BroadcastFoldersChanged(resp.Revision, resp.UpdatedAt)
		writeConversationFoldersResponse(w, resp)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	UpdatedAt string               `json:"updatedAt,omitempty"`
	Folders   []ConversationFolder `json:"folders"`
}

// ConversationFoldersResponse is returned by /gateway/folders.
type ConversationFoldersResponse struct {
	Version   int                  `json:"version"`
	UpdatedAt string               `json:"updatedAt,omitempty"`
	Folders   []ConversationFolder `json:"folders"`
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

func normalizeAndValidateConversationFolders(raw []ConversationFolder) ([]ConversationFolder, error) {
	if len(raw) > maxConversationFolders {
		return nil, fmt.Errorf("too many folders (max %d)", maxConversationFolders)
	}
	out := make([]ConversationFolder, 0, len(raw))
	seenIDs := make(map[string]bool, len(raw))

	for i, f := range raw {
		id := strings.TrimSpace(f.ID)
		if id == "" {
			return nil, fmt.Errorf("folder at index %d has empty id", i)
		}
		if len(id) > maxFolderIDLength {
			id = id[:maxFolderIDLength]
		}
		if seenIDs[id] {
			continue
		}

		name := strings.TrimSpace(f.Name)
		if name == "" {
			return nil, fmt.Errorf("folder at index %d has empty name", i)
		}
		if runes := []rune(name); len(runes) > maxFolderNameRunes {
			name = string(runes[:maxFolderNameRunes])
		}

		seenIDs[id] = true
		out = append(out, ConversationFolder{
			ID:              id,
			Name:            name,
			Icon:            sanitizeFolderIcon(f.Icon),
			Color:           sanitizeFolderColor(f.Color),
			ConversationIDs: dedupStrings(f.ConversationIDs, maxFolderConversations),
			Workspaces:      dedupStrings(f.Workspaces, maxFolderWorkspaces),
			IncludePureChat: f.IncludePureChat,
		})
	}
	return out, nil
}

func loadConversationFolders() (ConversationFoldersResponse, error) {
	conversationFoldersMu.RLock()
	defer conversationFoldersMu.RUnlock()

	filePath := getConversationFoldersFilePath()
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return ConversationFoldersResponse{
				Version: 1,
				Folders: []ConversationFolder{},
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
	return ConversationFoldersResponse{
		Version:   store.Version,
		UpdatedAt: store.UpdatedAt,
		Folders:   store.Folders,
	}, nil
}

func saveConversationFolders(raw []ConversationFolder) (ConversationFoldersResponse, error) {
	normalized, err := normalizeAndValidateConversationFolders(raw)
	if err != nil {
		return ConversationFoldersResponse{}, err
	}

	conversationFoldersMu.Lock()
	defer conversationFoldersMu.Unlock()

	filePath := getConversationFoldersFilePath()
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return ConversationFoldersResponse{}, fmt.Errorf("failed to create data directory: %w", err)
	}

	updatedAt := time.Now().UTC().Format(time.RFC3339)
	store := ConversationFoldersStore{
		Version:   1,
		UpdatedAt: updatedAt,
		Folders:   normalized,
	}

	buf, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return ConversationFoldersResponse{}, fmt.Errorf("failed to encode conversation folders: %w", err)
	}

	tmpFile := fmt.Sprintf("%s.tmp.%d", filePath, time.Now().UnixNano())
	if err := os.WriteFile(tmpFile, buf, 0644); err != nil {
		return ConversationFoldersResponse{}, fmt.Errorf("failed to write temp conversation folders file: %w", err)
	}
	if err := os.Rename(tmpFile, filePath); err != nil {
		_ = os.Remove(tmpFile)
		return ConversationFoldersResponse{}, fmt.Errorf("failed to replace conversation folders file: %w", err)
	}

	return ConversationFoldersResponse{
		Version:   1,
		UpdatedAt: updatedAt,
		Folders:   normalized,
	}, nil
}

func resetConversationFolders() (ConversationFoldersResponse, error) {
	conversationFoldersMu.Lock()
	defer conversationFoldersMu.Unlock()

	filePath := getConversationFoldersFilePath()
	if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
		return ConversationFoldersResponse{}, fmt.Errorf("failed to remove conversation folders file: %w", err)
	}

	return ConversationFoldersResponse{
		Version: 1,
		Folders: []ConversationFolder{},
	}, nil
}

// HandleConversationFolders handles GET, PUT/POST, and DELETE /gateway/folders.
func (p *Proxy) HandleConversationFolders(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		resp, err := loadConversationFolders()
		if err != nil {
			writeJSONError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeWorkflowTemplatesJSON(w, http.StatusOK, resp)

	case http.MethodPut, http.MethodPost:
		var req struct {
			Folders []ConversationFolder `json:"folders"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxFoldersRequestBodyLen)).Decode(&req); err != nil {
			writeJSONError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if req.Folders == nil {
			writeJSONError(w, "folders array is required", http.StatusBadRequest)
			return
		}
		resp, err := saveConversationFolders(req.Folders)
		if err != nil {
			writeJSONError(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeWorkflowTemplatesJSON(w, http.StatusOK, resp)

	case http.MethodDelete:
		resp, err := resetConversationFolders()
		if err != nil {
			writeJSONError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeWorkflowTemplatesJSON(w, http.StatusOK, resp)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

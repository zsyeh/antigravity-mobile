package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleConversationFoldersCRUD(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)

	p := &Proxy{}

	// 1. Initial GET returns empty folders array.
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/gateway/folders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET initial status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var initial ConversationFoldersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &initial); err != nil {
		t.Fatalf("unmarshal initial: %v", err)
	}
	if initial.Version != 1 || len(initial.Folders) != 0 {
		t.Fatalf("initial = %+v, want version=1 folders=[]", initial)
	}

	// 2. PUT saves normalized, deduplicated folders.
	payload := map[string]any{
		"folders": []map[string]any{
			{
				"id":              "study-1",
				"name":            " 考研复习 ",
				"icon":            "book.fill",
				"color":           "green",
				"conversationIds": []string{"c1", "c2", "c1", " "},
				"workspaces":      []string{"念书专区", "念书专区"},
				"includePureChat": false,
			},
			{
				"id":              "study-1", // duplicate id ignored
				"name":            "Duplicate",
				"icon":            "bad icon!",
				"color":           "unknown",
			},
			{
				"id":              "daily-2",
				"name":            "日常问答",
				"icon":            "bad icon!",
				"color":           "unknown",
				"includePureChat": true,
			},
		},
	}
	body, _ := json.Marshal(payload)
	putRec := httptest.NewRecorder()
	p.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/gateway/folders", bytes.NewReader(body)))
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200; body=%s", putRec.Code, putRec.Body.String())
	}
	var saved ConversationFoldersResponse
	if err := json.Unmarshal(putRec.Body.Bytes(), &saved); err != nil {
		t.Fatalf("unmarshal saved: %v", err)
	}
	if len(saved.Folders) != 2 {
		t.Fatalf("saved len = %d, want 2: %+v", len(saved.Folders), saved.Folders)
	}
	if saved.Folders[0].Name != "考研复习" || saved.Folders[0].Color != "emerald" || saved.Folders[0].Icon != "book.fill" {
		t.Fatalf("folder[0] = %+v", saved.Folders[0])
	}
	if len(saved.Folders[0].ConversationIDs) != 2 || len(saved.Folders[0].Workspaces) != 1 {
		t.Fatalf("folder[0] dedup failed: %+v", saved.Folders[0])
	}
	if saved.Folders[1].Icon != "folder.fill" || saved.Folders[1].Color != "indigo" || !saved.Folders[1].IncludePureChat {
		t.Fatalf("folder[1] sanitize failed: %+v", saved.Folders[1])
	}

	// 3. GET reads persisted folders back.
	getRec := httptest.NewRecorder()
	p.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/gateway/folders", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET persisted status = %d", getRec.Code)
	}
	var loaded ConversationFoldersResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &loaded); err != nil {
		t.Fatalf("unmarshal loaded: %v", err)
	}
	if len(loaded.Folders) != 2 || loaded.UpdatedAt == "" {
		t.Fatalf("loaded = %+v, want len=2 non-empty updatedAt", loaded)
	}

	// 4. DELETE resets to empty.
	delRec := httptest.NewRecorder()
	p.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/gateway/folders", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE status = %d", delRec.Code)
	}
	var reset ConversationFoldersResponse
	if err := json.Unmarshal(delRec.Body.Bytes(), &reset); err != nil {
		t.Fatalf("unmarshal reset: %v", err)
	}
	if len(reset.Folders) != 0 {
		t.Fatalf("reset = %+v, want empty folders", reset)
	}
}

func TestHandleConversationFoldersValidation(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)

	p := &Proxy{}

	cases := []struct {
		name string
		body string
	}{
		{"missing folders", `{}`},
		{"empty id", `{"folders":[{"id":" ","name":"Work"}]}`},
		{"empty name", `{"folders":[{"id":"f1","name":"  "}]}`},
		{"invalid json", `{not-json`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/gateway/folders", bytes.NewBufferString(tc.body)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

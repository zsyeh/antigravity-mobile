package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

func TestHandleConversationFoldersCRUD(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_DATA_DIR", "")

	p := &Proxy{}

	// 1. Initial GET returns empty folders array with revision 0.
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/gateway/folders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET initial status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var initial ConversationFoldersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &initial); err != nil {
		t.Fatalf("unmarshal initial: %v", err)
	}
	if initial.Version != 1 || initial.Revision != 0 || len(initial.Folders) != 0 {
		t.Fatalf("initial = %+v, want version=1 revision=0 folders=[]", initial)
	}

	// 2. PUT saves normalized, deduplicated folders and increments revision to 1.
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
				"id":    "study-1", // duplicate id ignored
				"name":  "Duplicate",
				"icon":  "bad icon!",
				"color": "unknown",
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
	if saved.Revision != 1 {
		t.Fatalf("saved revision = %d, want 1", saved.Revision)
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

	// Verify 0600 permissions on conversation_folders.json
	fi, err := os.Stat(getConversationFoldersFilePath())
	if err != nil {
		t.Fatalf("stat folders file: %v", err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Fatalf("folders file perm = %o, want 0600", fi.Mode().Perm())
	}

	// 3. GET reads persisted folders back with revision 1.
	getRec := httptest.NewRecorder()
	p.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/gateway/folders", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET persisted status = %d", getRec.Code)
	}
	var loaded ConversationFoldersResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &loaded); err != nil {
		t.Fatalf("unmarshal loaded: %v", err)
	}
	if len(loaded.Folders) != 2 || loaded.UpdatedAt == "" || loaded.Revision != 1 {
		t.Fatalf("loaded = %+v, want len=2 non-empty updatedAt revision=1", loaded)
	}

	// 4. DELETE resets to empty and monotonically increments revision to 2.
	delRec := httptest.NewRecorder()
	p.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/gateway/folders", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE status = %d", delRec.Code)
	}
	var reset ConversationFoldersResponse
	if err := json.Unmarshal(delRec.Body.Bytes(), &reset); err != nil {
		t.Fatalf("unmarshal reset: %v", err)
	}
	if len(reset.Folders) != 0 || reset.Revision != 2 {
		t.Fatalf("reset = %+v, want empty folders revision=2", reset)
	}
}

func TestHandleConversationFoldersValidationAndIOError(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_DATA_DIR", "")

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

	// Rune-safe folder ID truncation (>64 multi-byte runes must stay valid UTF-8)
	longUTF8ID := strings.Repeat("学习", 40) // 80 runes, 240 bytes
	utf8Payload, _ := json.Marshal(map[string]any{
		"folders": []map[string]any{
			{"id": longUTF8ID, "name": "UTF8 Folder"},
		},
	})
	recUTF8 := httptest.NewRecorder()
	p.ServeHTTP(recUTF8, httptest.NewRequest(http.MethodPut, "/gateway/folders", bytes.NewReader(utf8Payload)))
	if recUTF8.Code != http.StatusOK {
		t.Fatalf("UTF8 PUT status = %d: %s", recUTF8.Code, recUTF8.Body.String())
	}
	var savedUTF8 ConversationFoldersResponse
	_ = json.Unmarshal(recUTF8.Body.Bytes(), &savedUTF8)
	if !utf8.ValidString(savedUTF8.Folders[0].ID) || len([]rune(savedUTF8.Folders[0].ID)) != maxFolderIDLength {
		t.Fatalf("truncated ID invalid or wrong rune len: valid=%v runes=%d", utf8.ValidString(savedUTF8.Folders[0].ID), len([]rune(savedUTF8.Folders[0].ID)))
	}

	// Disk I/O failure returns 500 Internal Server Error (not 400 Bad Request)
	badDataDir := filepath.Join(tmpHome, "not-a-dir")
	if err := os.WriteFile(badDataDir, []byte("blocker"), 0600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	t.Setenv("MULTIGRAVITY_DATA_DIR", badDataDir)
	ioRec := httptest.NewRecorder()
	p.ServeHTTP(ioRec, httptest.NewRequest(http.MethodPut, "/gateway/folders", bytes.NewBufferString(`{"folders":[{"id":"f1","name":"Work"}]}`)))
	if ioRec.Code != http.StatusInternalServerError {
		t.Fatalf("disk I/O failure status = %d, want 500; body=%s", ioRec.Code, ioRec.Body.String())
	}
}

func TestHandleConversationFoldersRevisionConflictAndPatchMutations(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_DATA_DIR", "")

	p := &Proxy{}

	// Initial save -> rev 1
	rec1 := httptest.NewRecorder()
	p.ServeHTTP(rec1, httptest.NewRequest(http.MethodPut, "/gateway/folders", strings.NewReader(`{"folders":[{"id":"f1","name":"Work","conversationIds":["c1"]}]}`)))
	if rec1.Code != http.StatusOK {
		t.Fatalf("PUT 1 = %d: %s", rec1.Code, rec1.Body.String())
	}

	// Second save -> rev 2
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, httptest.NewRequest(http.MethodPut, "/gateway/folders", strings.NewReader(`{"expectedRevision":1,"folders":[{"id":"f1","name":"Work Updated","conversationIds":["c1"]},{"id":"f2","name":"Personal"}]}`)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("PUT 2 = %d: %s", rec2.Code, rec2.Body.String())
	}

	// Stale expectedRevision (1 != 2) -> 409 Conflict with revision_conflict + current state
	recConflict := httptest.NewRecorder()
	p.ServeHTTP(recConflict, httptest.NewRequest(http.MethodPut, "/gateway/folders", strings.NewReader(`{"expectedRevision":1,"folders":[]}`)))
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("stale PUT = %d, want 409; body=%s", recConflict.Code, recConflict.Body.String())
	}
	var conflictResp struct {
		Error string                      `json:"error"`
		Code  string                      `json:"code"`
		State ConversationFoldersResponse `json:"state"`
	}
	if err := json.Unmarshal(recConflict.Body.Bytes(), &conflictResp); err != nil {
		t.Fatalf("unmarshal conflict: %v", err)
	}
	if conflictResp.Code != "revision_conflict" || conflictResp.State.Revision != 2 || len(conflictResp.State.Folders) != 2 {
		t.Fatalf("conflictResp = %+v", conflictResp)
	}

	// Stale If-Match header also returns 409 Conflict
	ifMatchReq := httptest.NewRequest(http.MethodPut, "/gateway/folders", strings.NewReader(`{"folders":[]}`))
	ifMatchReq.Header.Set("If-Match", `"1"`)
	recIfMatch := httptest.NewRecorder()
	p.ServeHTTP(recIfMatch, ifMatchReq)
	if recIfMatch.Code != http.StatusConflict {
		t.Fatalf("stale If-Match PUT = %d, want 409; body=%s", recIfMatch.Code, recIfMatch.Body.String())
	}

	// PATCH add_conversation -> rev 3
	patchAdd := httptest.NewRecorder()
	p.ServeHTTP(patchAdd, httptest.NewRequest(http.MethodPatch, "/gateway/folders", strings.NewReader(`{"action":"add_conversation","folderId":"f1","conversationId":"c2","expectedRevision":2}`)))
	if patchAdd.Code != http.StatusOK {
		t.Fatalf("PATCH add_conversation = %d: %s", patchAdd.Code, patchAdd.Body.String())
	}
	var afterAdd ConversationFoldersResponse
	_ = json.Unmarshal(patchAdd.Body.Bytes(), &afterAdd)
	if afterAdd.Revision != 3 || len(afterAdd.Folders[0].ConversationIDs) != 2 {
		t.Fatalf("afterAdd = %+v", afterAdd)
	}

	// PATCH reorder -> rev 4
	patchReorder := httptest.NewRecorder()
	p.ServeHTTP(patchReorder, httptest.NewRequest(http.MethodPatch, "/gateway/folders", strings.NewReader(`{"action":"reorder","folderIds":["f2","f1"]}`)))
	if patchReorder.Code != http.StatusOK {
		t.Fatalf("PATCH reorder = %d: %s", patchReorder.Code, patchReorder.Body.String())
	}
	var afterReorder ConversationFoldersResponse
	_ = json.Unmarshal(patchReorder.Body.Bytes(), &afterReorder)
	if afterReorder.Revision != 4 || afterReorder.Folders[0].ID != "f2" || afterReorder.Folders[1].ID != "f1" {
		t.Fatalf("afterReorder = %+v", afterReorder)
	}

	// PATCH upsert_folder -> rev 5
	patchUpsert := httptest.NewRecorder()
	p.ServeHTTP(patchUpsert, httptest.NewRequest(http.MethodPatch, "/gateway/folders", strings.NewReader(`{"action":"upsert_folder","folder":{"id":"f3","name":"Archive","color":"blue"}}`)))
	if patchUpsert.Code != http.StatusOK {
		t.Fatalf("PATCH upsert_folder = %d: %s", patchUpsert.Code, patchUpsert.Body.String())
	}
	var afterUpsert ConversationFoldersResponse
	_ = json.Unmarshal(patchUpsert.Body.Bytes(), &afterUpsert)
	if afterUpsert.Revision != 5 || len(afterUpsert.Folders) != 3 {
		t.Fatalf("afterUpsert = %+v", afterUpsert)
	}

	// PATCH remove_conversation -> rev 6
	patchRem := httptest.NewRecorder()
	p.ServeHTTP(patchRem, httptest.NewRequest(http.MethodPatch, "/gateway/folders", strings.NewReader(`{"action":"remove_conversation","folderId":"f1","conversationId":"c1"}`)))
	if patchRem.Code != http.StatusOK {
		t.Fatalf("PATCH remove_conversation = %d: %s", patchRem.Code, patchRem.Body.String())
	}
	var afterRem ConversationFoldersResponse
	_ = json.Unmarshal(patchRem.Body.Bytes(), &afterRem)
	if afterRem.Revision != 6 || len(afterRem.Folders[1].ConversationIDs) != 1 || afterRem.Folders[1].ConversationIDs[0] != "c2" {
		t.Fatalf("afterRem = %+v", afterRem)
	}

	// PATCH delete_folder -> rev 7
	patchDel := httptest.NewRecorder()
	p.ServeHTTP(patchDel, httptest.NewRequest(http.MethodPatch, "/gateway/folders", strings.NewReader(`{"action":"delete_folder","folderId":"f3"}`)))
	if patchDel.Code != http.StatusOK {
		t.Fatalf("PATCH delete_folder = %d: %s", patchDel.Code, patchDel.Body.String())
	}
	var afterDel ConversationFoldersResponse
	_ = json.Unmarshal(patchDel.Body.Bytes(), &afterDel)
	if afterDel.Revision != 7 || len(afterDel.Folders) != 2 {
		t.Fatalf("afterDel = %+v", afterDel)
	}
}

func TestConversationFoldersCanonicalizePruneAndBroadcast(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_DATA_DIR", "")

	ResetCascadeStitchStoreForTest()
	t.Cleanup(ResetCascadeStitchStoreForTest)
	defaultStitchStore.appendSegment("root-conv-1", "root-conv-1", "child-conv-1", "acc-test")

	p := &Proxy{wsConns: map[*websocket.Conn]struct{}{}}
	gw := httptest.NewServer(http.HandlerFunc(p.HandleEvents))
	defer gw.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gw.URL, "http"), nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	frames := make(chan eventsFrame, 16)
	go func() {
		defer close(frames)
		for {
			var f eventsFrame
			if err := conn.ReadJSON(&f); err != nil {
				return
			}
			frames <- f
		}
	}()

	waitForType := func(wantType string, wantRev int64) eventsFrame {
		deadline := time.After(2 * time.Second)
		for {
			select {
			case f, ok := <-frames:
				if !ok {
					t.Fatalf("ws closed while waiting for %s", wantType)
				}
				if f.Type == wantType && (wantRev == 0 || f.Revision == wantRev) {
					return f
				}
			case <-deadline:
				t.Fatalf("timed out waiting for ws frame type=%s rev=%d", wantType, wantRev)
			}
		}
	}

	waitForType("hello", 0)

	// PUT with both child-conv-1 and root-conv-1 -> canonicalized & deduplicated to ["root-conv-1"]
	putRec := httptest.NewRecorder()
	p.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/gateway/folders", strings.NewReader(`{"folders":[{"id":"f1","name":"Stitched","conversationIds":["child-conv-1","root-conv-1","keep-conv-2"]}]}`)))
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d: %s", putRec.Code, putRec.Body.String())
	}
	var saved ConversationFoldersResponse
	_ = json.Unmarshal(putRec.Body.Bytes(), &saved)
	if len(saved.Folders[0].ConversationIDs) != 2 || saved.Folders[0].ConversationIDs[0] != "root-conv-1" || saved.Folders[0].ConversationIDs[1] != "keep-conv-2" {
		t.Fatalf("expected canonicalized deduped conversationIds [root-conv-1 keep-conv-2], got %+v", saved.Folders[0].ConversationIDs)
	}

	ev1 := waitForType("folders_changed", 1)
	if ev1.UpdatedAt == "" {
		t.Fatalf("expected non-empty updatedAt in folders_changed frame: %+v", ev1)
	}

	// PruneDeletedConversationsFromFolders removes root-conv-1 when child-conv-1 is deleted, and broadcasts rev 2
	changed, err := p.PruneDeletedConversationsFromFolders([]string{"child-conv-1"})
	if err != nil || !changed {
		t.Fatalf("PruneDeletedConversationsFromFolders = (%v, %v), want (true, nil)", changed, err)
	}
	ev2 := waitForType("folders_changed", 2)
	if ev2.Revision != 2 {
		t.Fatalf("expected revision 2 in prune broadcast, got %+v", ev2)
	}

	loaded, err := loadConversationFolders()
	if err != nil {
		t.Fatalf("loadConversationFolders: %v", err)
	}
	if len(loaded.Folders[0].ConversationIDs) != 1 || loaded.Folders[0].ConversationIDs[0] != "keep-conv-2" {
		t.Fatalf("expected only keep-conv-2 remaining after prune, got %+v", loaded.Folders[0].ConversationIDs)
	}

	// Pruning non-existent ID returns changed=false
	changed2, err := p.PruneDeletedConversationsFromFolders([]string{"does-not-exist"})
	if err != nil || changed2 {
		t.Fatalf("PruneDeletedConversationsFromFolders no-op = (%v, %v), want (false, nil)", changed2, err)
	}
}

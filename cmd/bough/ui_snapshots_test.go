package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tuhin-SnapD/bough/kv"
)

func TestDeletedSnapshotReturnsSnapshotClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := kv.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := &uiServer{db: db, dbPath: path, snaps: map[int64]*pinnedSnap{}}

	post := httptest.NewRequest(http.MethodPost, "/api/snapshots", strings.NewReader(`{"label":"test"}`))
	post.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleSnapshots(rec, post)
	if rec.Code != 200 {
		t.Fatalf("create snapshot status %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Snapshot snapSummary `json:"snapshot"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Snapshot.ID
	idStr := strconv.FormatInt(id, 10)

	del := httptest.NewRequest(http.MethodDelete, "/api/snapshots/"+idStr, nil)
	rec = httptest.NewRecorder()
	srv.handleSnapshotByID(rec, del)
	if rec.Code != 200 {
		t.Fatalf("delete snapshot status %d: %s", rec.Code, rec.Body.String())
	}

	start := time.Now()
	keys := httptest.NewRequest(http.MethodGet, "/api/snapshots/"+idStr+"/keys", nil)
	rec = httptest.NewRecorder()
	srv.handleSnapshotByID(rec, keys)
	if rec.Code != 410 || !strings.Contains(rec.Body.String(), "snapshot closed") {
		t.Fatalf("deleted snapshot keys status %d body %q, want 410 snapshot closed", rec.Code, rec.Body.String())
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("deleted snapshot request took %v", elapsed)
	}
}

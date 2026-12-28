package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Tuhin-SnapD/bough/kv"
)

func newUIServerForTest(t *testing.T) (*uiServer, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ui.db")
	db, err := kv.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &uiServer{db: db, dbPath: path, snaps: map[int64]*pinnedSnap{}, addr: "127.0.0.1:8080"}, path
}

func postReq(target, origin, contentType string, body any) *http.Request {
	var reader io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	}
	r := httptest.NewRequest(http.MethodPost, target, reader)
	r.Host = "127.0.0.1:8080"
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	return r
}

func TestUIServerRejectsForeignOrigin(t *testing.T) {
	s, _ := newUIServerForTest(t)
	rec := httptest.NewRecorder()
	req := postReq("/api/reset", "http://evil.example", "application/json", map[string]any{"confirm": "x"})
	s.handleReset(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestUIServerAllowsOwnOriginAndRequiresResetConfirmation(t *testing.T) {
	s, path := newUIServerForTest(t)
	rec := httptest.NewRecorder()
	s.handleReset(rec, postReq("/api/reset", "http://127.0.0.1:8080", "application/json", map[string]any{}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing confirm status = %d, want 400", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.handleReset(rec, postReq("/api/reset", "http://127.0.0.1:8080", "application/json", map[string]any{"confirm": path}))
	if rec.Code != http.StatusOK {
		t.Fatalf("own origin reset status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

func TestUIServerRejectsForeignHostAndContentType(t *testing.T) {
	s, _ := newUIServerForTest(t)
	rec := httptest.NewRecorder()
	req := postReq("/api/set", "", "application/json", map[string]any{"key": "k", "value": "v"})
	req.Host = "evil.example"
	s.handleSet(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign host status = %d, want 403", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.handleSet(rec, postReq("/api/set", "http://127.0.0.1:8080", "text/plain", map[string]any{"key": "k", "value": "v"}))
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text content-type status = %d, want 415", rec.Code)
	}
}

func TestUIServerExportRequiresPostJSON(t *testing.T) {
	s, _ := newUIServerForTest(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/db/export", nil)
	req.Host = "127.0.0.1:8080"
	s.handleExport(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET export status = %d, want 405", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.handleExport(rec, postReq("/api/db/export", "http://127.0.0.1:8080", "application/json", map[string]any{}))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST export status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

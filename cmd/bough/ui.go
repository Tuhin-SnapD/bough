package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tuhin-SnapD/bough/kv"
)

//go:embed web/*
var webFS embed.FS

type commitDiff struct {
	Op              string   `json:"op"`
	Key             string   `json:"key,omitempty"`
	Found           bool     `json:"found,omitempty"`
	Timestamp       string   `json:"timestamp"`
	DurationMicros  int64    `json:"durationMicros"`
	SeqBefore       uint64   `json:"seqBefore"`
	SeqAfter        uint64   `json:"seqAfter"`
	SlotBefore      int      `json:"slotBefore"`
	SlotAfter       int      `json:"slotAfter"`
	RootBefore      uint64   `json:"rootBefore"`
	RootAfter       uint64   `json:"rootAfter"`
	PagesBefore     uint64   `json:"pagesBefore"`
	PagesAfter      uint64   `json:"pagesAfter"`
	FileSizeBefore  int64    `json:"fileSizeBefore"`
	FileSizeAfter   int64    `json:"fileSizeAfter"`
	ReadersAtCommit int      `json:"readersAtCommit"`
	ReuseBlocked    bool     `json:"reuseBlocked"`
	AppendedPages   []uint64 `json:"appendedPages"`
	ReusedPages     []uint64 `json:"reusedPages"`
	NewPending      []uint64 `json:"newPending"`
	PromotedPages   []uint64 `json:"promotedPages"`
	NewTreePages    []uint64 `json:"newTreePages"`
	DroppedPages    []uint64 `json:"droppedPages"`
	ChangedPages    []uint64 `json:"changedPages"`
	FreeChainNow    []uint64 `json:"freeChainNow"`
	PendingChainNow []uint64 `json:"pendingChainNow"`
}

type kvPair struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	KeyLen int    `json:"keyLen"`
	ValLen int    `json:"valLen"`
}

type snapCmd struct {
	kind   string // "keys", "get", "close"
	prefix string
	key    string
	offset int
	limit  int
	reply  chan any
}

type snapKeysReply struct {
	Pairs []kvPair `json:"pairs"`
	Total int      `json:"total"`
	Root  uint64   `json:"root"`
	Err   error    `json:"-"`
}

type snapGetReply struct {
	Value string `json:"value"`
	Found bool   `json:"found"`
	Err   error  `json:"-"`
}

type pinnedSnap struct {
	ID        int64
	Label     string
	Seq       uint64
	Root      uint64
	Pages     uint64
	KeyCount  int
	CreatedAt time.Time
	cmdCh     chan snapCmd
	doneCh    chan struct{}
	err       error
}

var errSnapshotClosed = errors.New("snapshot closed")

const snapCmdWait = 500 * time.Millisecond

func snapRequest(ps *pinnedSnap, cmd snapCmd) (any, error) {
	timer := time.NewTimer(snapCmdWait)
	defer timer.Stop()
	select {
	case ps.cmdCh <- cmd:
	case <-ps.doneCh:
		return nil, errSnapshotClosed
	case <-timer.C:
		return nil, fmt.Errorf("snapshot %d timed out", ps.ID)
	}
	select {
	case rep := <-cmd.reply:
		return rep, nil
	case <-ps.doneCh:
		return nil, errSnapshotClosed
	case <-time.After(snapCmdWait):
		return nil, fmt.Errorf("snapshot %d timed out", ps.ID)
	}
}

func waitSnapDone(ps *pinnedSnap) {
	select {
	case <-ps.doneCh:
	case <-time.After(snapCmdWait):
	}
}

type snapSummary struct {
	ID        int64  `json:"id"`
	Label     string `json:"label"`
	Seq       uint64 `json:"seq"`
	Root      uint64 `json:"root"`
	Pages     uint64 `json:"pages"`
	KeyCount  int    `json:"keyCount"`
	CreatedAt string `json:"createdAt"`
}

type uiServer struct {
	dbMu        sync.Mutex
	db          *kv.DB
	dbPath      string
	lastDiff    *commitDiff
	diffHistory []*commitDiff

	snapMu    sync.Mutex
	snaps     map[int64]*pinnedSnap
	snapOrder []int64
	nextSnap  atomic.Int64
	addr      string
}

func runUI(dbPath, addr string, openBrowser bool) error {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		absPath = dbPath
	}
	store, err := kv.Open(absPath)
	if err != nil {
		return fmt.Errorf("opening store %s: %w", absPath, err)
	}
	srv := &uiServer{
		db:     store,
		dbPath: absPath,
		snaps:  map[int64]*pinnedSnap{},
		addr:   addr,
	}
	defer func() {
		srv.closeAllSnaps()
		srv.db.Close()
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/state", srv.handleState)
	mux.HandleFunc("/api/keys", srv.handleKeys)
	mux.HandleFunc("/api/key", srv.handleKey)
	mux.HandleFunc("/api/set", srv.handleSet)
	mux.HandleFunc("/api/del", srv.handleDel)
	mux.HandleFunc("/api/seed", srv.handleSeed)
	mux.HandleFunc("/api/reset", srv.handleReset)
	mux.HandleFunc("/api/page", srv.handlePage)
	mux.HandleFunc("/api/verify", srv.handleVerify)
	mux.HandleFunc("/api/snapshots", srv.handleSnapshots)
	mux.HandleFunc("/api/snapshots/", srv.handleSnapshotByID)
	mux.HandleFunc("/api/crash/demo", srv.handleCrashDemo)
	mux.HandleFunc("/api/crash/points", srv.handleCrashPoints)
	mux.HandleFunc("/api/crash/torn", srv.handleCrashTorn)
	mux.HandleFunc("/api/bench/reuse", srv.handleBenchReuse)
	mux.HandleFunc("/api/db/export", srv.handleExport)

	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		return err
	}
	mux.Handle("/", http.FileServer(http.FS(sub)))

	url := "http://" + addr
	fmt.Printf("bough UI running at %s\n", url)
	fmt.Printf("database file: %s\n", absPath)
	fmt.Println("press Ctrl+C to stop")
	if openBrowser {
		go openURL(url)
	}
	return http.ListenAndServe(addr, mux)
}

func (s *uiServer) hostAllowed(host string) bool {
	if s.addr == "" {
		return true
	}
	if host == s.addr {
		return true
	}
	bindHost, bindPort, err := net.SplitHostPort(s.addr)
	if err != nil {
		return false
	}
	hHost, hPort, err := net.SplitHostPort(host)
	if err != nil || hPort != bindPort {
		return false
	}
	if bindHost == "" || bindHost == "0.0.0.0" || bindHost == "::" {
		return hHost == "localhost" || hHost == "127.0.0.1" || hHost == "::1"
	}
	return hHost == bindHost
}

// checkOrigin rejects foreign Host headers and Origin headers that do not
// match the UI's own origin. It writes the error response and returns false.
func (s *uiServer) checkOrigin(w http.ResponseWriter, r *http.Request) bool {
	if !s.hostAllowed(r.Host) {
		writeErr(w, http.StatusForbidden, "origin is not allowed")
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || u.Host != r.Host || !s.hostAllowed(u.Host) {
			writeErr(w, http.StatusForbidden, "origin is not allowed")
			return false
		}
	}
	return true
}

// requirePostJSON enforces same-origin plus a JSON Content-Type for mutating
// POST endpoints, forcing a cross-origin preflight.
func (s *uiServer) requirePostJSON(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return false
	}
	if !s.checkOrigin(w, r) {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType, "Content-Type application/json required")
		return false
	}
	return true
}

func openURL(url string) {
	time.Sleep(300 * time.Millisecond)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func computeDiff(op, key string, found bool, dur time.Duration, before, after *kv.SnapshotInfo) *commitDiff {
	d := &commitDiff{
		Op:              op,
		Key:             key,
		Found:           found,
		Timestamp:       time.Now().Format("15:04:05.000"),
		DurationMicros:  dur.Microseconds(),
		SeqBefore:       before.Seq,
		SeqAfter:        after.Seq,
		SlotBefore:      before.ActiveSlot,
		SlotAfter:       after.ActiveSlot,
		RootBefore:      before.Root,
		RootAfter:       after.Root,
		PagesBefore:     before.Pages,
		PagesAfter:      after.Pages,
		FileSizeBefore:  before.FileSize,
		FileSizeAfter:   after.FileSize,
		ReadersAtCommit: before.ActiveReaders,
		ReuseBlocked:    before.ActiveReaders > 0 && len(before.ReusableIDs) > 0,
		AppendedPages:   []uint64{},
		ReusedPages:     []uint64{},
		NewPending:      []uint64{},
		PromotedPages:   []uint64{},
		NewTreePages:    []uint64{},
		DroppedPages:    []uint64{},
		ChangedPages:    []uint64{},
		FreeChainNow:    after.FreeChainPages,
		PendingChainNow: after.PendingChainPages,
	}

	for id := before.Pages; id < after.Pages; id++ {
		d.AppendedPages = append(d.AppendedPages, id)
	}

	beforeFree := map[uint64]bool{}
	for _, id := range before.ReusableIDs {
		beforeFree[id] = true
	}
	afterFree := map[uint64]bool{}
	for _, id := range after.ReusableIDs {
		afterFree[id] = true
	}
	beforePend := map[uint64]bool{}
	for _, id := range before.PendingIDs {
		beforePend[id] = true
	}
	afterPend := map[uint64]bool{}
	for _, id := range after.PendingIDs {
		afterPend[id] = true
	}

	changed := map[uint64]bool{}
	for _, id := range d.AppendedPages {
		changed[id] = true
	}
	if d.SlotAfter >= 0 {
		changed[uint64(d.SlotAfter)] = true
	}

	for id := uint64(2); id < after.Pages; id++ {
		role := after.PageMap[id].Role
		if beforeFree[id] && !afterFree[id] && (role == "leaf" || role == "internal" || role == "free_chain" || role == "pending_chain") {
			d.ReusedPages = append(d.ReusedPages, id)
			changed[id] = true
		}
		if afterPend[id] && !beforePend[id] {
			d.NewPending = append(d.NewPending, id)
			changed[id] = true
		}
		if beforePend[id] && !afterPend[id] {
			d.PromotedPages = append(d.PromotedPages, id)
		}
		wasTree := id < before.Pages && before.PageMap[id].InActiveTree
		isTree := after.PageMap[id].InActiveTree
		if isTree && !wasTree {
			d.NewTreePages = append(d.NewTreePages, id)
			changed[id] = true
		}
		if wasTree && !isTree {
			d.DroppedPages = append(d.DroppedPages, id)
		}
	}
	for _, id := range after.FreeChainPages {
		changed[id] = true
	}
	for _, id := range after.PendingChainPages {
		changed[id] = true
	}
	for id := range changed {
		d.ChangedPages = append(d.ChangedPages, id)
	}
	sortUint64s(d.ChangedPages)
	return d
}

func sortUint64s(s []uint64) {
	for i := 1; i < len(s); i++ {
		v := s[i]
		j := i - 1
		for j >= 0 && s[j] > v {
			s[j+1] = s[j]
			j--
		}
		s[j+1] = v
	}
}

func (s *uiServer) recordDiff(d *commitDiff) {
	s.lastDiff = d
	s.diffHistory = append([]*commitDiff{d}, s.diffHistory...)
	if len(s.diffHistory) > 25 {
		s.diffHistory = s.diffHistory[:25]
	}
}

func (s *uiServer) listSnaps() []snapSummary {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	out := make([]snapSummary, 0, len(s.snapOrder))
	for _, id := range s.snapOrder {
		ps, ok := s.snaps[id]
		if !ok {
			continue
		}
		out = append(out, snapSummary{
			ID:        ps.ID,
			Label:     ps.Label,
			Seq:       ps.Seq,
			Root:      ps.Root,
			Pages:     ps.Pages,
			KeyCount:  ps.KeyCount,
			CreatedAt: ps.CreatedAt.Format("15:04:05"),
		})
	}
	return out
}

func (s *uiServer) closeAllSnaps() {
	s.snapMu.Lock()
	list := make([]*pinnedSnap, 0, len(s.snaps))
	for _, ps := range s.snaps {
		list = append(list, ps)
	}
	s.snaps = map[int64]*pinnedSnap{}
	s.snapOrder = nil
	s.snapMu.Unlock()
	for _, ps := range list {
		_, _ = snapRequest(ps, snapCmd{kind: "close", reply: make(chan any, 1)})
		waitSnapDone(ps)
	}
}

func (s *uiServer) handleState(w http.ResponseWriter, r *http.Request) {
	s.dbMu.Lock()
	info, err := s.db.Inspect()
	last := s.lastDiff
	hist := make([]*commitDiff, len(s.diffHistory))
	copy(hist, s.diffHistory)
	s.dbMu.Unlock()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"info":      info,
		"lastDiff":  last,
		"history":   hist,
		"snapshots": s.listSnaps(),
		"limits": map[string]int{
			"pageSize":       kv.PageSizeBytes,
			"maxKeyBytes":    kv.MaxKeyBytes,
			"maxValueBytes":  kv.MaxValueBytes,
			"maxEntryBytes":  kv.MaxEntryBytes,
			"freeIdsPerPage": kv.FreeIDsPerPage,
			"metaSumLen":     kv.MetaChecksumLen,
		},
	})
}

func (s *uiServer) handleKeys(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 2000 {
		limit = 200
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}

	if txStr := r.URL.Query().Get("tx"); txStr != "" {
		txID, err := strconv.ParseInt(txStr, 10, 64)
		if err != nil {
			writeErr(w, 400, "invalid snapshot id")
			return
		}
		rep, err := s.querySnapshotKeys(txID, prefix, offset, limit)
		if err != nil {
			code := 404
			if errors.Is(err, errSnapshotClosed) {
				code = 410
			}
			writeErr(w, code, err.Error())
			return
		}
		writeJSON(w, 200, rep)
		return
	}

	s.dbMu.Lock()
	db := s.db
	s.dbMu.Unlock()

	pairs := make([]kvPair, 0)
	total := 0
	var root uint64
	err := db.View(func(tx *kv.Tx) error {
		root = tx.Root()
		return tx.Ascend(func(k, v []byte) bool {
			ks := string(k)
			if prefix != "" && !strings.HasPrefix(ks, prefix) {
				return true
			}
			if total >= offset && len(pairs) < limit {
				pairs = append(pairs, kvPair{
					Key:    ks,
					Value:  string(v),
					KeyLen: len(k),
					ValLen: len(v),
				})
			}
			total++
			return true
		})
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"pairs": pairs,
		"total": total,
		"root":  root,
	})
}

func (s *uiServer) querySnapshotKeys(id int64, prefix string, offset, limit int) (*snapKeysReply, error) {
	s.snapMu.Lock()
	ps, ok := s.snaps[id]
	s.snapMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("snapshot %d not found", id)
	}
	repCh := make(chan any, 1)
	resAny, err := snapRequest(ps, snapCmd{
		kind: "keys", prefix: prefix, offset: offset, limit: limit, reply: repCh,
	})
	if err != nil {
		return nil, err
	}
	res := resAny.(*snapKeysReply)
	if res.Err != nil {
		return nil, res.Err
	}
	return res, nil
}

func (s *uiServer) handleKey(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("k")
	if key == "" {
		writeErr(w, 400, "missing k parameter")
		return
	}
	if txStr := r.URL.Query().Get("tx"); txStr != "" {
		txID, err := strconv.ParseInt(txStr, 10, 64)
		if err != nil {
			writeErr(w, 400, "invalid snapshot id")
			return
		}
		s.snapMu.Lock()
		ps, ok := s.snaps[txID]
		s.snapMu.Unlock()
		if !ok {
			writeErr(w, 404, "snapshot not found")
			return
		}
		repCh := make(chan any, 1)
		resAny, err := snapRequest(ps, snapCmd{kind: "get", key: key, reply: repCh})
		if err != nil {
			code := 500
			if errors.Is(err, errSnapshotClosed) {
				code = 410
			}
			writeErr(w, code, err.Error())
			return
		}
		res := resAny.(*snapGetReply)
		if res.Err != nil {
			writeErr(w, 500, res.Err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{
			"key":        key,
			"value":      res.Value,
			"found":      res.Found,
			"snapshotId": txID,
		})
		return
	}

	s.dbMu.Lock()
	trace, err := s.db.TraceLookup([]byte(key))
	s.dbMu.Unlock()
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, trace)
}

func (s *uiServer) handleSet(w http.ResponseWriter, r *http.Request) {
	if !s.requirePostJSON(w, r) {
		return
	}
	var body struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	before, err := s.db.Inspect()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	start := time.Now()
	if err := s.db.Set([]byte(body.Key), []byte(body.Value)); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	dur := time.Since(start)
	after, err := s.db.Inspect()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	diff := computeDiff("SET", body.Key, true, dur, before, after)
	s.recordDiff(diff)
	writeJSON(w, 200, map[string]any{"ok": true, "diff": diff, "info": after})
}

func (s *uiServer) handleDel(w http.ResponseWriter, r *http.Request) {
	if !s.requirePostJSON(w, r) {
		return
	}
	var body struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	before, err := s.db.Inspect()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	start := time.Now()
	deleted, err := s.db.Del([]byte(body.Key))
	dur := time.Since(start)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	after, err := s.db.Inspect()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	var diff *commitDiff
	if deleted {
		diff = computeDiff("DEL", body.Key, true, dur, before, after)
		s.recordDiff(diff)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "deleted": deleted, "diff": diff, "info": after})
}

func (s *uiServer) handleSeed(w http.ResponseWriter, r *http.Request) {
	if !s.requirePostJSON(w, r) {
		return
	}
	var body struct {
		Count     int    `json:"count"`
		ValueSize int    `json:"valueSize"`
		Prefix    string `json:"prefix"`
		Overwrite bool   `json:"overwrite"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Count <= 0 {
		body.Count = 60
	}
	if body.Count > 1000 {
		body.Count = 1000
	}
	if body.ValueSize < 8 {
		body.ValueSize = 48
	}
	if body.ValueSize > 512 {
		body.ValueSize = 512
	}
	if body.Prefix == "" {
		body.Prefix = "user:"
	}

	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	before, err := s.db.Inspect()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	start := time.Now()
	pad := strings.Repeat("x", body.ValueSize)
	tag := "v1"
	if body.Overwrite {
		tag = fmt.Sprintf("r%d", time.Now().Unix()%1000)
	}
	for i := 1; i <= body.Count; i++ {
		k := fmt.Sprintf("%s%04d", body.Prefix, i)
		v := fmt.Sprintf("%s-%04d-%s", tag, i, pad[:body.ValueSize-8])
		if err := s.db.Set([]byte(k), []byte(v)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	dur := time.Since(start)
	after, err := s.db.Inspect()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	diff := computeDiff(fmt.Sprintf("SEED ×%d", body.Count), body.Prefix+"*", true, dur, before, after)
	s.recordDiff(diff)
	writeJSON(w, 200, map[string]any{"ok": true, "seeded": body.Count, "diff": diff, "info": after})
}

func (s *uiServer) handleReset(w http.ResponseWriter, r *http.Request) {
	if !s.requirePostJSON(w, r) {
		return
	}
	var body struct {
		Confirm string `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Confirm != s.dbPath {
		writeErr(w, http.StatusBadRequest, "reset requires {\"confirm\": \""+s.dbPath+"\"}")
		return
	}
	s.closeAllSnaps()
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	_ = s.db.Close()
	_ = os.Remove(s.dbPath)
	store, err := kv.Open(s.dbPath)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.db = store
	s.lastDiff = nil
	s.diffHistory = nil
	info, err := s.db.Inspect()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "info": info})
}

func (s *uiServer) handlePage(w http.ResponseWriter, r *http.Request) {
	idStr := r.URL.Query().Get("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid page id")
		return
	}
	fullHex := r.URL.Query().Get("full") == "1"
	s.dbMu.Lock()
	pd, err := s.db.ReadPage(id, fullHex)
	s.dbMu.Unlock()
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, pd)
}

func (s *uiServer) handleVerify(w http.ResponseWriter, r *http.Request) {
	s.dbMu.Lock()
	start := time.Now()
	keys, err := s.db.Verify()
	dur := time.Since(start)
	st := s.db.Stats()
	s.dbMu.Unlock()
	if err != nil {
		writeJSON(w, 200, map[string]any{
			"ok":             false,
			"error":          err.Error(),
			"durationMicros": dur.Microseconds(),
			"stats":          st,
		})
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":             true,
		"keys":           keys,
		"durationMicros": dur.Microseconds(),
		"stats":          st,
	})
}

func (s *uiServer) handleSnapshots(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, map[string]any{"snapshots": s.listSnaps()})
	case http.MethodPost:
		if !s.requirePostJSON(w, r) {
			return
		}
		var body struct {
			Label string `json:"label"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.dbMu.Lock()
		info, err := s.db.Inspect()
		db := s.db
		s.dbMu.Unlock()
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		id := s.nextSnap.Add(1)
		label := body.Label
		if label == "" {
			label = fmt.Sprintf("tx-%d (seq %d)", id, info.Seq)
		}
		ps := &pinnedSnap{
			ID:        id,
			Label:     label,
			Seq:       info.Seq,
			Root:      info.Root,
			Pages:     info.Pages,
			KeyCount:  info.KeyCount,
			CreatedAt: time.Now(),
			cmdCh:     make(chan snapCmd),
			doneCh:    make(chan struct{}),
		}
		ready := make(chan struct{})
		go func() {
			defer close(ps.doneCh)
			ps.err = db.View(func(tx *kv.Tx) error {
				ps.Root = tx.Root()
				close(ready)
				for cmd := range ps.cmdCh {
					switch cmd.kind {
					case "close":
						cmd.reply <- true
						return nil
					case "get":
						v, ok, gerr := tx.Get([]byte(cmd.key))
						cmd.reply <- &snapGetReply{Value: string(v), Found: ok, Err: gerr}
					case "keys":
						pairs := make([]kvPair, 0)
						total := 0
						lim := cmd.limit
						if lim <= 0 || lim > 2000 {
							lim = 500
						}
						aerr := tx.Ascend(func(k, v []byte) bool {
							ks := string(k)
							if cmd.prefix != "" && !strings.HasPrefix(ks, cmd.prefix) {
								return true
							}
							if total >= cmd.offset && len(pairs) < lim {
								pairs = append(pairs, kvPair{Key: ks, Value: string(v), KeyLen: len(k), ValLen: len(v)})
							}
							total++
							return true
						})
						cmd.reply <- &snapKeysReply{Pairs: pairs, Total: total, Root: tx.Root(), Err: aerr}
					}
				}
				return nil
			})
		}()
		select {
		case <-ready:
		case <-ps.doneCh:
			msg := "snapshot closed"
			if ps.err != nil {
				msg += ": " + ps.err.Error()
			}
			writeErr(w, 500, msg)
			return
		case <-time.After(snapCmdWait):
			writeErr(w, 500, "snapshot creation timed out")
			return
		}
		s.snapMu.Lock()
		s.snaps[id] = ps
		s.snapOrder = append(s.snapOrder, id)
		s.snapMu.Unlock()

		s.dbMu.Lock()
		updated, _ := s.db.Inspect()
		s.dbMu.Unlock()
		writeJSON(w, 200, map[string]any{
			"snapshot": snapSummary{
				ID:        ps.ID,
				Label:     ps.Label,
				Seq:       ps.Seq,
				Root:      ps.Root,
				Pages:     ps.Pages,
				KeyCount:  ps.KeyCount,
				CreatedAt: ps.CreatedAt.Format("15:04:05"),
			},
			"snapshots": s.listSnaps(),
			"info":      updated,
		})
	default:
		writeErr(w, 405, "GET or POST required")
	}
}

func (s *uiServer) handleSnapshotByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/snapshots/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, 400, "missing snapshot id")
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid snapshot id")
		return
	}
	if len(parts) == 2 && parts[1] == "keys" {
		prefix := r.URL.Query().Get("prefix")
		rep, err := s.querySnapshotKeys(id, prefix, 0, 1000)
		if err != nil {
			code := 404
			if errors.Is(err, errSnapshotClosed) {
				code = 410
			}
			writeErr(w, code, err.Error())
			return
		}
		writeJSON(w, 200, rep)
		return
	}
	if r.Method == http.MethodDelete {
		if !s.checkOrigin(w, r) {
			return
		}
		s.snapMu.Lock()
		ps, ok := s.snaps[id]
		if ok {
			nextOrder := s.snapOrder[:0]
			for _, oid := range s.snapOrder {
				if oid != id {
					nextOrder = append(nextOrder, oid)
				}
			}
			s.snapOrder = nextOrder
		}
		s.snapMu.Unlock()
		if !ok {
			writeErr(w, 404, "snapshot not found")
			return
		}
		_, _ = snapRequest(ps, snapCmd{kind: "close", reply: make(chan any, 1)})
		waitSnapDone(ps)

		s.dbMu.Lock()
		updated, _ := s.db.Inspect()
		s.dbMu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "snapshots": s.listSnaps(), "info": updated})
		return
	}
	writeErr(w, 405, "unsupported method")
}

func sseSend(w http.ResponseWriter, flusher http.Flusher, event string, data any) {
	b, _ := json.Marshal(data)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	flusher.Flush()
}

func (s *uiServer) handleCrashDemo(w http.ResponseWriter, r *http.Request) {
	if !s.requirePostJSON(w, r) {
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	if n <= 0 {
		n = 12
	}
	if n > 30 {
		n = 30
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	tmpDir, err := os.MkdirTemp("", "bough-uidemo-*")
	if err != nil {
		sseSend(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	defer os.RemoveAll(tmpDir)
	dbPath := filepath.Join(tmpDir, "demo.db")
	ackPath := dbPath + ".ack"

	self, err := os.Executable()
	if err != nil {
		sseSend(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	start := time.Now()
	totalAcked := 0
	for i := 0; i < n; i++ {
		if r.Context().Err() != nil {
			return
		}
		cmd := exec.Command(self, "crash-worker", "-db", dbPath, "-ack", ackPath)
		if err := cmd.Start(); err != nil {
			sseSend(w, flusher, "error", map[string]string{"error": err.Error()})
			return
		}
		sleepMs := 25 + rng.Intn(95)
		time.Sleep(time.Duration(sleepMs) * time.Millisecond)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()

		store, err := kv.Open(dbPath)
		if err != nil {
			sseSend(w, flusher, "error", map[string]string{"error": fmt.Sprintf("kill %d reopen: %v", i+1, err)})
			return
		}
		indexes, err := readAck(ackPath)
		if err != nil {
			store.Close()
			sseSend(w, flusher, "error", map[string]string{"error": err.Error()})
			return
		}
		intact := true
		for _, idx := range indexes {
			v, found, gerr := store.Get(crashKey(idx))
			if gerr != nil || !found || string(v) != string(crashVal(idx)) {
				intact = false
				break
			}
		}
		keys, vErr := store.Verify()
		st := store.Stats()
		store.Close()
		totalAcked = len(indexes)
		sseSend(w, flusher, "kill", map[string]any{
			"iteration": i + 1,
			"total":     n,
			"acked":     len(indexes),
			"inTree":    keys,
			"pages":     st.Pages,
			"killMs":    sleepMs,
			"intact":    intact,
			"verifyOk":  vErr == nil,
			"elapsedMs": time.Since(start).Milliseconds(),
		})
		if vErr != nil || !intact {
			return
		}
	}
	sseSend(w, flusher, "done", map[string]any{
		"kills":     n,
		"acked":     totalAcked,
		"elapsedMs": time.Since(start).Milliseconds(),
	})
}

func (s *uiServer) handleCrashPoints(w http.ResponseWriter, r *http.Request) {
	if !s.requirePostJSON(w, r) {
		return
	}
	results, err := kv.SimulateCrashPoints()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"results": results})
}

func (s *uiServer) handleCrashTorn(w http.ResponseWriter, r *http.Request) {
	if !s.requirePostJSON(w, r) {
		return
	}
	var body struct {
		Target string `json:"target"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	res, err := kv.SimulateTornMeta(body.Target)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, res)
}

func (s *uiServer) handleBenchReuse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "POST required")
		return
	}
	nKeys, _ := strconv.Atoi(r.URL.Query().Get("keys"))
	rounds, _ := strconv.Atoi(r.URL.Query().Get("rounds"))
	if nKeys <= 0 {
		nKeys = 150
	}
	if nKeys > 600 {
		nKeys = 600
	}
	if rounds <= 0 {
		rounds = 8
	}
	if rounds > 15 {
		rounds = 15
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	tmpDir, err := os.MkdirTemp("", "bough-bench-*")
	if err != nil {
		sseSend(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	defer os.RemoveAll(tmpDir)
	dbPath := filepath.Join(tmpDir, "bench.db")
	bdb, err := kv.Open(dbPath)
	if err != nil {
		sseSend(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	defer bdb.Close()

	// Also estimate append-only growth: each rewrite clones root->leaf path (tree height pages).
	var estNoReusePages uint64 = 2
	lastHeight := uint64(1)
	start := time.Now()
	keys := make([][]byte, nKeys)
	for i := 0; i < nKeys; i++ {
		keys[i] = []byte(fmt.Sprintf("key-%06d", i))
	}

	emit := func(round int, label string) {
		info, _ := bdb.Inspect()
		if info.TreeHeight > 0 {
			lastHeight = uint64(info.TreeHeight)
		}
		st := bdb.Stats()
		sseSend(w, flusher, "round", map[string]any{
			"round":           round,
			"totalRounds":     rounds,
			"label":           label,
			"fileBytes":       info.FileSize,
			"pages":           st.Pages,
			"freePages":       st.FreePages,
			"pendingPages":    st.PendingPages,
			"chainPages":      st.ChainPages,
			"treeHeight":      info.TreeHeight,
			"estNoReuseBytes": int64(estNoReusePages) * int64(kv.PageSizeBytes),
			"estNoReusePages": estNoReusePages,
			"verifyOk":        info.VerifyOK,
			"elapsedMs":       time.Since(start).Milliseconds(),
		})
	}

	for i := 0; i < nKeys; i++ {
		if r.Context().Err() != nil {
			return
		}
		if err := bdb.Set(keys[i], []byte("initial-value-payload")); err != nil {
			sseSend(w, flusher, "error", map[string]string{"error": err.Error()})
			return
		}
		// Each CoW insert clones root->leaf (tree height) + chain page overhead.
		estNoReusePages += lastHeight
		if i > 0 && i%40 == 0 {
			if info, err := bdb.Inspect(); err == nil && info.TreeHeight > 0 {
				lastHeight = uint64(info.TreeHeight)
			}
		}
	}
	emit(0, "initial load")

	for rd := 1; rd <= rounds; rd++ {
		for i := 0; i < nKeys; i++ {
			if r.Context().Err() != nil {
				return
			}
			if err := bdb.Set(keys[i], []byte(fmt.Sprintf("rewrite-round-%02d-data", rd))); err != nil {
				sseSend(w, flusher, "error", map[string]string{"error": err.Error()})
				return
			}
			estNoReusePages += lastHeight
		}
		emit(rd, fmt.Sprintf("rewrite %d", rd))
	}
	sseSend(w, flusher, "done", map[string]any{"elapsedMs": time.Since(start).Milliseconds()})
}

func (s *uiServer) handleExport(w http.ResponseWriter, r *http.Request) {
	if !s.requirePostJSON(w, r) {
		return
	}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	data, err := os.ReadFile(s.dbPath)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(s.dbPath)))
	_, _ = w.Write(data)
}

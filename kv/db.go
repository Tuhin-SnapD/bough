// Package kv is a small embedded key-value store: a copy-on-write B+tree on a
// single file, with two meta pages and a two-phase commit, so that a crash
// leaves either the previous version of the store or the new one, never a mix.
//
// What is here is the storage half of a database: pages, a B+tree, crash
// recovery and free-space reuse. There is no query layer, no SQL and no
// multi-key transactions; the open issues list what would come next.
package kv

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"
)

// DB is one open store. A single writer lock serialises commits so they have
// one ordering; readers read a committed snapshot without taking that lock.
// The tree is copy-on-write, and pages are reused from the reusable free list
// only while no reader snapshot is live.
type DB struct {
	mu      sync.Mutex
	f       *os.File
	p       *pager
	path    string
	meta    meta
	root    uint64
	pending map[uint64]node
	tree    *btree
	broken  error
	// crashAfter is the deterministic crash hook for this store only.
	crashAfter int
	crashCount int

	// free holds pages no committed version can reach; pendingList holds the
	// pages freed by the previous commit, which become reusable one commit
	// later; freed collects the pages this transaction drops; chainPages are
	// the pages the two persisted lists occupy.
	free        []uint64
	pendingList []uint64
	freed       []uint64
	freedSet    map[uint64]bool
	chainPages  []uint64

	// Readers take a snapshot of the committed root and read pages straight from
	// the file without taking db.mu. snapMu guards the live snapshot count,
	// which is what tells the writer whether it may reuse a freed page.
	cur       atomic.Pointer[snapshot]
	snapMu    sync.Mutex
	snapCount int
}

// snapshot is one committed version: the root a reader starts from and the page
// count that version is allowed to reach.
type snapshot struct {
	root   uint64
	npages uint64
}

// Open opens the store at path, creating it if it does not exist. If a crash
// interrupted the last commit, Open falls back to the newest meta page that
// passes its checksum.
func Open(path string) (*DB, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("kv: %s is already open by another store: %w", path, err)
	}
	db := &DB{f: f, path: path, pending: map[uint64]node{}, crashAfter: -1}
	db.p = &pager{f: f, npages: firstDataPg}
	db.tree = &btree{get: db.getPage, new: db.newPage, del: db.release}

	head := make([]byte, 2*pageSize)
	n, err := f.ReadAt(head, 0)
	if err != nil && n != 2*pageSize {
		if st, serr := f.Stat(); serr != nil || st.Size() > int64(2*pageSize) {
			f.Close()
			return nil, fmt.Errorf("kv: reading meta pages of %s: %w", path, err)
		}
	}
	var (
		best    meta
		haveMet bool
	)
	if n == 2*pageSize {
		for _, slot := range []uint64{metaSlotA, metaSlotB} {
			m, ok := decodeMeta(head[slot*pageSize : (slot+1)*pageSize])
			if !ok {
				continue
			}
			if !haveMet || m.seq > best.seq {
				best, haveMet = m, true
			}
		}
	}
	if !haveMet {
		if n == 2*pageSize {
			f.Close()
			return nil, errCorrupt(
				"both meta pages failed to decode: slot A (page 0) and slot B (page 1)")
		}
		// A brand new file: lay down the first meta page and make it durable.
		m := meta{seq: 1, root: 0, npages: firstDataPg}
		if err := db.p.writeAt(metaSlotA, encodeMeta(m)); err != nil {
			f.Close()
			return nil, err
		}
		if err := db.p.sync(); err != nil {
			f.Close()
			return nil, err
		}
		best = m
	} else {
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		required := int64(best.npages) * int64(pageSize)
		if info.Size() < required {
			f.Close()
			return nil, errCorrupt(
				"meta seq %d claims %d pages (%d bytes) but file is %d bytes",
				best.seq, best.npages, required, info.Size())
		}
	}
	db.meta = best
	db.root = best.root
	db.p.npages = best.npages
	db.freedSet = map[uint64]bool{}

	var freePages, pendingPages []uint64
	if db.free, freePages, err = db.loadChain(best.freeHead, "reusable"); err != nil {
		f.Close()
		return nil, err
	}
	if db.pendingList, pendingPages, err = db.loadChain(best.pendingHead, "pending"); err != nil {
		f.Close()
		return nil, err
	}
	db.chainPages = append(freePages, pendingPages...)
	db.cur.Store(&snapshot{root: db.root, npages: db.p.npages})
	return db, nil
}

// Close closes the underlying file. It is safe to call twice.
func (db *DB) Close() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.f == nil {
		return nil
	}
	err := db.f.Close()
	db.f = nil
	return err
}

// Path returns the file the store lives in.
func (db *DB) Path() string { return db.path }

// Tx is a read-only view of one committed version of the store. A Tx stays
// valid while writers commit new versions, because a writer never overwrites a
// page a live Tx can reach.
type Tx struct {
	db       *DB
	snap     snapshot
	tree     *btree
	writable bool
}

// View runs fn against a consistent snapshot of the store. Readers do not block
// each other and do not block writers.
func (db *DB) View(fn func(*Tx) error) error {
	db.snapMu.Lock()
	db.snapCount++
	snap := db.cur.Load()
	db.snapMu.Unlock()
	if snap == nil {
		db.snapMu.Lock()
		db.snapCount--
		db.snapMu.Unlock()
		return errCorrupt("store is not open")
	}
	defer func() {
		db.snapMu.Lock()
		db.snapCount--
		db.snapMu.Unlock()
	}()
	tx := &Tx{db: db, snap: *snap}
	tx.tree = &btree{get: tx.page}
	return fn(tx)
}

func (tx *Tx) page(id uint64) (node, error) {
	b, err := tx.db.p.readUpTo(id, tx.snap.npages)
	if err != nil {
		return nil, err
	}
	return node(b), nil
}

// Get returns the value for key in this snapshot and whether it is present.
func (tx *Tx) Get(key []byte) ([]byte, bool, error) {
	if len(key) == 0 {
		return nil, false, fmt.Errorf("kv: empty key")
	}
	if tx.writable {
		return tx.db.tree.lookup(tx.db.root, key)
	}
	return tx.tree.lookup(tx.snap.root, key)
}

// Set buffers a write in a writable transaction. It is only valid inside
// Update; read-only Tx values return an error.
func (tx *Tx) Set(key, val []byte) error {
	if !tx.writable {
		return fmt.Errorf("kv: Tx is read-only")
	}
	if err := checkLimit(key, val); err != nil {
		return err
	}
	st := tx.db.snapshotTxn()
	if err := tx.db.setInTxn(key, val); err != nil {
		tx.db.restoreTxn(st)
		return err
	}
	return nil
}

// Del buffers a deletion in a writable transaction and reports whether the key
// was present.
func (tx *Tx) Del(key []byte) (bool, error) {
	if !tx.writable {
		return false, fmt.Errorf("kv: Tx is read-only")
	}
	if len(key) == 0 {
		return false, fmt.Errorf("kv: empty key")
	}
	st := tx.db.snapshotTxn()
	ok, err := tx.db.delInTxn(key)
	if err != nil {
		tx.db.restoreTxn(st)
		return false, err
	}
	return ok, nil
}

// Root reports the page id this snapshot starts from, which is also a stable
// name for the version.
func (tx *Tx) Root() uint64 {
	if tx.writable {
		return tx.db.root
	}
	return tx.snap.root
}

// Get returns the value for key and whether the key is present, reading the
// newest committed version.
func (db *DB) Get(key []byte) ([]byte, bool, error) {
	var (
		v  []byte
		ok bool
	)
	err := db.View(func(tx *Tx) error {
		var err error
		v, ok, err = tx.Get(key)
		return err
	})
	return v, ok, err
}

// txnState captures all mutable transaction state so a failed Set/Del can leave
// the store exactly as it was before the write began.
type txnState struct {
	root     uint64
	pending  map[uint64]node
	free     []uint64
	freed    []uint64
	freedSet map[uint64]bool
	npages   uint64
}

func (db *DB) snapshotTxn() txnState {
	pending := make(map[uint64]node, len(db.pending))
	for id, n := range db.pending {
		pending[id] = n
	}
	freedSet := make(map[uint64]bool, len(db.freedSet))
	for id, v := range db.freedSet {
		freedSet[id] = v
	}
	return txnState{
		root:     db.root,
		pending:  pending,
		free:     append([]uint64(nil), db.free...),
		freed:    append([]uint64(nil), db.freed...),
		freedSet: freedSet,
		npages:   db.p.npages,
	}
}

func (db *DB) restoreTxn(st txnState) {
	db.root = st.root
	db.pending = st.pending
	db.free = st.free
	db.freed = st.freed
	db.freedSet = st.freedSet
	db.p.npages = st.npages
}

// Set stores key=val, replacing any previous value, and returns only after the
// commit is durable (fsync has returned).
func (db *DB) Set(key, val []byte) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.broken != nil {
		return db.broken
	}
	if err := checkLimit(key, val); err != nil {
		return err
	}
	st := db.snapshotTxn()
	if err := db.setInTxn(key, val); err != nil {
		db.restoreTxn(st)
		return err
	}
	return db.commit()
}

func (db *DB) setInTxn(key, val []byte) error {
	if db.root == 0 {
		leaf := newLeaf()
		off := leafAppend(leaf, headSize, key, val)
		_ = off
		leaf.setNkeys(1)
		db.root = db.newPage(leaf)
		return nil
	}
	root, err := db.getPage(db.root)
	if err != nil {
		return err
	}
	nroot, err := db.tree.insert(root, key, val)
	if err != nil {
		return err
	}
	if overfull(nroot) {
		l, r := splitNode(nroot)
		top := newInternal()
		off := intlAppend(top, headSize, db.newPage(l), firstKey(l))
		intlAppend(top, off, db.newPage(r), firstKey(r))
		top.setNkeys(2)
		nroot = top
	}
	db.release(db.root)
	db.root = db.newPage(nroot)
	return nil
}

// Del removes key, reporting whether it was there.
func (db *DB) Del(key []byte) (bool, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.broken != nil {
		return false, db.broken
	}
	if len(key) == 0 {
		return false, fmt.Errorf("kv: empty key")
	}
	if db.root == 0 {
		return false, nil
	}
	st := db.snapshotTxn()
	ok, err := db.delInTxn(key)
	if err != nil {
		db.restoreTxn(st)
		return false, err
	}
	if !ok {
		db.restoreTxn(st)
		return false, nil
	}
	return true, db.commit()
}

func (db *DB) delInTxn(key []byte) (bool, error) {
	if db.root == 0 {
		return false, nil
	}
	root, err := db.getPage(db.root)
	if err != nil {
		return false, err
	}
	nroot, ok, err := db.tree.delete(root, key)
	if err != nil || !ok {
		return false, err
	}
	oldRoot := db.root
	switch {
	case nroot.nkeys() == 0:
		db.release(oldRoot)
		db.root = 0
	case nroot.typ() == bnInternal && nroot.nkeys() == 1:
		ptr, _, _ := intlEntry(nroot, 0)
		db.release(oldRoot)
		db.root = ptr
	default:
		db.release(oldRoot)
		db.root = db.newPage(nroot)
	}
	return true, nil
}

// Update runs fn against a writable transaction and commits once if fn returns
// nil. If fn returns an error, all buffered pages and state changes are
// discarded and the store is left untouched.
func (db *DB) Update(fn func(*Tx) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.broken != nil {
		return db.broken
	}
	st := db.snapshotTxn()
	tx := &Tx{
		db:       db,
		snap:     snapshot{root: db.root, npages: db.p.npages},
		tree:     db.tree,
		writable: true,
	}
	if err := fn(tx); err != nil {
		db.restoreTxn(st)
		return err
	}
	return db.commit()
}

// getPage reads a page, preferring one written by the transaction in progress.
func (db *DB) getPage(id uint64) (node, error) {
	if n, ok := db.pending[id]; ok {
		return n, nil
	}
	b, err := db.p.read(id)
	if err != nil {
		return nil, err
	}
	n := node(b)
	if err := validateNodeAt(id, n); err != nil {
		return nil, err
	}
	return n, nil
}

// newPage allocates the next page id and holds the node until commit.
// appendPage always extends the file. Free list chains use it so that writing
// the list never depends on the list.
func (db *DB) appendPage() uint64 {
	id := db.p.npages
	db.p.npages++
	db.pending[id] = make(node, pageSize)
	return id
}

// readers reports how many snapshots are live.
func (db *DB) readers() int {
	db.snapMu.Lock()
	defer db.snapMu.Unlock()
	return db.snapCount
}

// release marks a page as dropped by this transaction.
func (db *DB) release(id uint64) {
	if id == 0 || db.freedSet[id] {
		return
	}
	db.freedSet[id] = true
	db.freed = append(db.freed, id)
}

func (db *DB) newPage(n node) uint64 {
	var used int
	switch n.typ() {
	case bnLeaf:
		used = leafUsed(n)
	case bnInternal:
		used = intlUsed(n)
	default:
		panic(fmt.Sprintf("kv: newPage got a node of type %d", n.typ()))
	}
	if len(n) < pageSize {
		panic(fmt.Sprintf("kv: newPage got a %d-byte node", len(n)))
	}
	if used > pageSize {
		panic(fmt.Sprintf("kv: writing an overfull node (%d bytes)", used))
	}
	page := make(node, pageSize)
	copy(page, n[:pageSize])
	var id uint64
	if len(db.free) > 0 && db.readers() == 0 {
		// A page on the reusable list belongs to no committed version, so it is
		// safe to overwrite - unless a reader is still holding an older version
		// that could reach it. Then the writer appends instead, and the file
		// grows until the readers drain.
		id = db.free[len(db.free)-1]
		db.free = db.free[:len(db.free)-1]
	} else {
		id = db.p.npages
		db.p.npages++
	}
	db.pending[id] = page
	return id
}

// commit is the whole durability story: pages first, fsync, then the meta page,
// then fsync again. A crash before the meta page lands leaves the previous
// version intact, because no page reachable from it is ever overwritten: a page
// freed by commit N only becomes reusable in commit N+1, by which time commit N
// is durable and is the version a crash falls back to.
// crashPoint is a per-store test hook: when crashAfter is >= 0, this store's
// commit path panics at the crashAfter-th point in its sequence.
func (db *DB) crashPoint(name string) {
	if db.crashAfter < 0 {
		return
	}
	if db.crashCount == db.crashAfter {
		panic("kv: simulated crash at " + name)
	}
	db.crashCount++
}

func (db *DB) commit() error {
	db.crashPoint("commit start")
	// Pages dropped by this commit join the pending list, and the pending list
	// from the previous commit becomes reusable now that the previous commit is
	// durable. The old free list pages are dropped along with everything else.
	newFree := append([]uint64(nil), db.free...)
	newFree = append(newFree, db.pendingList...)
	newPending := append([]uint64(nil), db.freed...)
	newPending = append(newPending, db.chainPages...)

	chainPages, newFree := db.reserveChainPages(newFree, len(newPending))
	nFreePages := pagesFor(len(newFree))
	if len(chainPages) != nFreePages+pagesFor(len(newPending)) {
		panic(fmt.Sprintf("kv: reserved %d chain pages, need %d + %d (free %d ids, pending %d ids, rest %d)",
			len(chainPages), nFreePages, pagesFor(len(newPending)), len(db.free)+len(db.pendingList), len(newPending), len(newFree)))
	}
	freeHead := db.writeChainWith(chainPages[:nFreePages], newFree)
	pendingHead := db.writeChainWith(chainPages[nFreePages:], newPending)
	freeChain, pendingChain := chainPages[:nFreePages], chainPages[nFreePages:]

	ids := make([]uint64, 0, len(db.pending))
	for id := range db.pending {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if err := db.p.writeAt(id, db.pending[id]); err != nil {
			db.broken = err
			return err
		}
		db.crashPoint("page write")
	}
	if err := db.p.sync(); err != nil {
		db.broken = err
		return err
	}
	db.crashPoint("after data fsync")
	m := meta{
		seq:         db.meta.seq + 1,
		root:        db.root,
		npages:      db.p.npages,
		freeHead:    freeHead,
		pendingHead: pendingHead,
	}
	if err := db.p.writeAt(m.seq%2, encodeMeta(m)); err != nil {
		db.broken = err
		return err
	}
	db.crashPoint("after meta write")
	if err := db.p.sync(); err != nil {
		db.broken = err
		return err
	}
	db.crashPoint("after meta fsync")
	db.meta = m
	db.snapMu.Lock()
	db.cur.Store(&snapshot{root: db.root, npages: db.p.npages})
	db.snapMu.Unlock()
	db.free = newFree
	db.pendingList = newPending
	db.chainPages = append(freeChain, pendingChain...)
	db.pending = map[uint64]node{}
	db.freed = nil
	db.freedSet = map[uint64]bool{}
	return nil
}

// Stats reports the shape of the file without walking the tree.
type Stats struct {
	Pages        uint64 // pages the file holds
	FreePages    int    // pages on the reusable list
	PendingPages int    // pages waiting one commit before reuse
	ChainPages   int    // pages the two free lists occupy
}

// Stats returns the current file statistics.
func (db *DB) Stats() Stats {
	db.mu.Lock()
	defer db.mu.Unlock()
	return Stats{
		Pages:        db.p.npages,
		FreePages:    len(db.free),
		PendingPages: len(db.pendingList),
		ChainPages:   len(db.chainPages),
	}
}

// Verify walks the whole tree from the root and checks every structural
// invariant the format relies on. It returns the number of keys.
func (db *DB) Verify() (int, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.broken != nil {
		return 0, db.broken
	}
	if db.root == 0 {
		return 0, nil
	}
	seen := map[uint64]bool{}
	var leafDepth = -1
	var walk func(id uint64, depth int, lo, hi []byte) (int, error)
	walk = func(id uint64, depth int, lo, hi []byte) (int, error) {
		if id < firstDataPg || id >= db.p.npages {
			return 0, fmt.Errorf("page %d is outside the file", id)
		}
		if seen[id] {
			return 0, fmt.Errorf("page %d is referenced twice", id)
		}
		seen[id] = true
		n, err := db.getPage(id)
		if err != nil {
			return 0, err
		}
		switch n.typ() {
		case bnLeaf:
			if leafDepth < 0 {
				leafDepth = depth
			} else if leafDepth != depth {
				return 0, fmt.Errorf("leaves at depth %d and %d", leafDepth, depth)
			}
			if leafUsed(n) > pageSize {
				return 0, fmt.Errorf("leaf page %d overflows its page", id)
			}
			count := 0
			var prev []byte
			for i := 0; i < n.nkeys(); i++ {
				k, _, _ := leafEntry(n, i)
				if len(k) == 0 {
					return 0, fmt.Errorf("leaf page %d has an empty key", id)
				}
				if prev != nil && !less(prev, k) {
					return 0, fmt.Errorf("leaf page %d has unsorted keys", id)
				}
				if lo != nil && less(k, lo) {
					return 0, fmt.Errorf("key %q on page %d sorts below its parent's range", k, id)
				}
				if hi != nil && !less(k, hi) {
					return 0, fmt.Errorf("key %q on page %d sorts above its parent's range", k, id)
				}
				prev = k
				count++
			}
			return count, nil
		case bnInternal:
			if n.nkeys() == 0 {
				return 0, fmt.Errorf("internal page %d has no children", id)
			}
			if intlUsed(n) > pageSize {
				return 0, fmt.Errorf("internal page %d overflows its page", id)
			}
			count := 0
			for i := 0; i < n.nkeys(); i++ {
				ptr, k, _ := intlEntry(n, i)
				if i > 0 {
					_, pk, _ := intlEntry(n, i-1)
					if !less(pk, k) {
						return 0, fmt.Errorf("internal page %d has unsorted separators", id)
					}
				}
				childLo, childHi := lo, hi
				if i == 0 {
					childLo = lo
				} else {
					_, pk, _ := intlEntry(n, i-1)
					childLo = pk
				}
				if i+1 < n.nkeys() {
					_, nk, _ := intlEntry(n, i+1)
					childHi = nk
				}
				c, err := walk(ptr, depth+1, childLo, childHi)
				if err != nil {
					return 0, err
				}
				count += c
			}
			return count, nil
		default:
			return 0, fmt.Errorf("page %d has unknown node type %d", id, n.typ())
		}
	}
	keys, err := walk(db.root, 0, nil, nil)
	if err != nil {
		return 0, err
	}
	freeSet := map[uint64]bool{}
	for _, id := range append(append([]uint64(nil), db.free...), db.pendingList...) {
		if id < firstDataPg || id >= db.p.npages {
			return 0, errCorrupt("free list holds page %d, outside the file", id)
		}
		if freeSet[id] {
			return 0, errCorrupt("free list holds page %d twice", id)
		}
		if seen[id] {
			inFree := false
			for _, f := range db.free {
				if f == id {
					inFree = true
				}
			}
			return 0, errCorrupt("page %d is both in the tree and on the free list (meta seq %d, in reusable list %v, pending list %v, chain pages %v, npages %d)",
				id, db.meta.seq, inFree, db.pendingList, db.chainPages, db.p.npages)
		}
		if db.pending[id] != nil {
			return 0, errCorrupt("page %d is both written and on the free list", id)
		}
		freeSet[id] = true
	}
	for _, id := range db.chainPages {
		if freeSet[id] || seen[id] {
			return 0, errCorrupt("free list page %d is listed as data", id)
		}
	}
	return keys, nil
}

// Ascend visits every key in the snapshot in ascending order. Returning false
// from fn stops the walk.
func (tx *Tx) Ascend(fn func(key, val []byte) bool) error {
	if tx.snap.root == 0 {
		return nil
	}
	var walk func(id uint64) (bool, error)
	walk = func(id uint64) (bool, error) {
		n, err := tx.page(id)
		if err != nil {
			return false, err
		}
		if n.typ() == bnLeaf {
			for i := 0; i < n.nkeys(); i++ {
				k, v, _ := leafEntry(n, i)
				if !fn(k, v) {
					return false, nil
				}
			}
			return true, nil
		}
		for i := 0; i < n.nkeys(); i++ {
			ptr, _, _ := intlEntry(n, i)
			more, err := walk(ptr)
			if err != nil || !more {
				return more, err
			}
		}
		return true, nil
	}
	_, err := walk(tx.snap.root)
	return err
}

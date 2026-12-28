package kv

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Format constants exposed for inspection and UI display.
const (
	PageSizeBytes   = pageSize
	MaxKeyBytes     = pageSize / 4
	MaxValueBytes   = pageSize / 2
	MaxEntryBytes   = pageSize/2 - headSize - 6
	FreeIDsPerPage  = freeCap
	MetaChecksumLen = metaSumLen
)

// MetaInfo describes one of the two 4 KB meta slots (page 0 or page 1).
type MetaInfo struct {
	Slot        uint64 `json:"slot"`
	Label       string `json:"label"`
	RawMagic    string `json:"rawMagic"`
	Valid       bool   `json:"valid"`
	Active      bool   `json:"active"`
	Fallback    bool   `json:"fallback"`
	Seq         uint64 `json:"seq"`
	Root        uint64 `json:"root"`
	NPages      uint64 `json:"npages"`
	FreeHead    uint64 `json:"freeHead"`
	PendingHead uint64 `json:"pendingHead"`
	StoredCRC   string `json:"storedCrc"`
	ComputedCRC string `json:"computedCrc"`
	CRCOK       bool   `json:"crcOk"`
	MagicOK     bool   `json:"magicOk"`
	Reason      string `json:"reason,omitempty"`
}

// PageInfo summarizes a single 4 KB page for the page map grid.
type PageInfo struct {
	ID             uint64 `json:"id"`
	Role           string `json:"role"` // meta_active, meta_prev, meta_corrupt, internal, leaf, free_chain, pending_chain, reusable, pending, unreferenced
	TypeByte       byte   `json:"typeByte"`
	NKeys          int    `json:"nkeys"`
	UsedBytes      int    `json:"usedBytes"`
	Capacity       int    `json:"capacity"`
	FirstKey       string `json:"firstKey,omitempty"`
	LastKey        string `json:"lastKey,omitempty"`
	NextPage       uint64 `json:"nextPage,omitempty"`
	InActiveTree   bool   `json:"inActiveTree"`
	InFallbackTree bool   `json:"inFallbackTree"`
}

// TreeChildEdge describes a single child pointer inside an internal node.
type TreeChildEdge struct {
	Index   int    `json:"index"`
	PageID  uint64 `json:"pageId"`
	SepKey  string `json:"sepKey"`
	SepHex  string `json:"sepHex,omitempty"`
	IsASCII bool   `json:"isAscii"`
}

// TreeKVEntry describes one key/value cell inside a leaf node.
type TreeKVEntry struct {
	Index  int    `json:"index"`
	Key    string `json:"key"`
	Val    string `json:"val"`
	KeyLen int    `json:"keyLen"`
	ValLen int    `json:"valLen"`
}

// TreeNodeInfo is a recursive snapshot of the B+tree starting at the active root.
type TreeNodeInfo struct {
	PageID    uint64          `json:"pageId"`
	Type      string          `json:"type"` // "internal" or "leaf"
	Depth     int             `json:"depth"`
	NKeys     int             `json:"nkeys"`
	UsedBytes int             `json:"usedBytes"`
	Capacity  int             `json:"capacity"`
	FirstKey  string          `json:"firstKey"`
	LastKey   string          `json:"lastKey"`
	Children  []*TreeNodeInfo `json:"children,omitempty"`
	Edges     []TreeChildEdge `json:"edges,omitempty"`
	SampleKVs []TreeKVEntry   `json:"sampleKvs,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// SnapshotInfo is a complete point-in-time structural view of the store file.
type SnapshotInfo struct {
	Path              string        `json:"path"`
	FileSize          int64         `json:"fileSize"`
	PageSize          int           `json:"pageSize"`
	Pages             uint64        `json:"pages"`
	ActiveSlot        int           `json:"activeSlot"`
	FallbackSlot      int           `json:"fallbackSlot"`
	Seq               uint64        `json:"seq"`
	Root              uint64        `json:"root"`
	ActiveReaders     int           `json:"activeReaders"`
	MetaA             MetaInfo      `json:"metaA"`
	MetaB             MetaInfo      `json:"metaB"`
	KeyCount          int           `json:"keyCount"`
	TreeHeight        int           `json:"treeHeight"`
	LeafCount         int           `json:"leafCount"`
	InternalCount     int           `json:"internalCount"`
	VerifyOK          bool          `json:"verifyOk"`
	VerifyError       string        `json:"verifyError,omitempty"`
	Tree              *TreeNodeInfo `json:"tree,omitempty"`
	ReusableIDs       []uint64      `json:"reusableIds"`
	PendingIDs        []uint64      `json:"pendingIds"`
	FreeChainPages    []uint64      `json:"freeChainPages"`
	PendingChainPages []uint64      `json:"pendingChainPages"`
	PageMap           []PageInfo    `json:"pageMap"`
}

// PageDetail contains the decoded contents and hex dump of a single 4 KB page.
type PageDetail struct {
	ID             uint64          `json:"id"`
	Role           string          `json:"role"`
	TypeByte       byte            `json:"typeByte"`
	TypeName       string          `json:"typeName"`
	UsedBytes      int             `json:"usedBytes"`
	Capacity       int             `json:"capacity"`
	NKeys          int             `json:"nkeys"`
	InActiveTree   bool            `json:"inActiveTree"`
	InFallbackTree bool            `json:"inFallbackTree"`
	Meta           *MetaInfo       `json:"meta,omitempty"`
	LeafEntries    []TreeKVEntry   `json:"leafEntries,omitempty"`
	IntlEntries    []TreeChildEdge `json:"intlEntries,omitempty"`
	FreeNext       uint64          `json:"freeNext,omitempty"`
	FreeIDs        []uint64        `json:"freeIds,omitempty"`
	HexDump        string          `json:"hexDump"`
	HexTruncated   bool            `json:"hexTruncated"`
}

// TraceStep records one hop during a B+tree lookup.
type TraceStep struct {
	Depth      int    `json:"depth"`
	PageID     uint64 `json:"pageId"`
	Type       string `json:"type"`
	NKeys      int    `json:"nkeys"`
	ChosenIdx  int    `json:"chosenIdx"`
	ChosenKey  string `json:"chosenKey"`
	NextPageID uint64 `json:"nextPageId,omitempty"`
	Found      bool   `json:"found"`
}

// LookupTrace describes the full result and path of a key lookup.
type LookupTrace struct {
	Key   string      `json:"key"`
	Value string      `json:"value"`
	Found bool        `json:"found"`
	Root  uint64      `json:"root"`
	Steps []TraceStep `json:"steps"`
}

func formatKey(b []byte) string {
	return string(b)
}

func isPrintableASCII(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

func parseMetaInfo(slot uint64, b []byte) MetaInfo {
	label := "Slot A (Page 0)"
	if slot == metaSlotB {
		label = "Slot B (Page 1)"
	}
	mi := MetaInfo{
		Slot:  slot,
		Label: label,
	}
	if len(b) < pageSize {
		mi.Reason = fmt.Sprintf("short page (%d bytes)", len(b))
		return mi
	}
	rawMagic := b[:4]
	mi.RawMagic = fmt.Sprintf("%q", string(rawMagic))
	mi.MagicOK = string(rawMagic) == metaMagic
	stored := binary.LittleEndian.Uint32(b[metaSumLen:])
	computed := crc32.ChecksumIEEE(b[:metaSumLen])
	mi.StoredCRC = fmt.Sprintf("0x%08x", stored)
	mi.ComputedCRC = fmt.Sprintf("0x%08x", computed)
	mi.CRCOK = stored == computed

	mi.Seq = binary.LittleEndian.Uint64(b[4:])
	mi.Root = binary.LittleEndian.Uint64(b[12:])
	mi.NPages = binary.LittleEndian.Uint64(b[20:])
	mi.FreeHead = binary.LittleEndian.Uint64(b[28:])
	mi.PendingHead = binary.LittleEndian.Uint64(b[36:])

	m, ok := decodeMeta(b)
	mi.Valid = ok
	if !ok {
		switch {
		case !mi.MagicOK:
			mi.Reason = "invalid magic (expected KVD1)"
		case !mi.CRCOK:
			mi.Reason = "CRC-32 mismatch (torn or corrupted meta write)"
		case m.npages < firstDataPg && mi.NPages < firstDataPg:
			mi.Reason = "npages < 2"
		case mi.Root != 0 && (mi.Root < firstDataPg || mi.Root >= mi.NPages):
			mi.Reason = "root page id out of range"
		default:
			mi.Reason = "free list head out of range"
		}
		return mi
	}
	return mi
}

// Inspect returns a full structural view of the live open DB.
func (db *DB) Inspect() (*SnapshotInfo, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.broken != nil {
		return nil, db.broken
	}
	return db.inspectLocked()
}

func (db *DB) inspectLocked() (*SnapshotInfo, error) {
	st, err := db.f.Stat()
	if err != nil {
		return nil, err
	}
	info := &SnapshotInfo{
		Path:              db.path,
		FileSize:          st.Size(),
		PageSize:          pageSize,
		Pages:             db.p.npages,
		ActiveSlot:        -1,
		FallbackSlot:      -1,
		Seq:               db.meta.seq,
		Root:              db.root,
		ActiveReaders:     db.readers(),
		ReusableIDs:       make([]uint64, len(db.free)),
		PendingIDs:        make([]uint64, len(db.pendingList)),
		FreeChainPages:    []uint64{},
		PendingChainPages: []uint64{},
		PageMap:           make([]PageInfo, db.p.npages),
	}
	copy(info.ReusableIDs, db.free)
	copy(info.PendingIDs, db.pendingList)
	sort.Slice(info.ReusableIDs, func(i, j int) bool { return info.ReusableIDs[i] < info.ReusableIDs[j] })
	sort.Slice(info.PendingIDs, func(i, j int) bool { return info.PendingIDs[i] < info.PendingIDs[j] })

	info.MetaA = MetaInfo{Slot: metaSlotA, Label: "Slot A (Page 0)", Reason: "not yet written"}
	info.MetaB = MetaInfo{Slot: metaSlotB, Label: "Slot B (Page 1)", Reason: "not yet written"}
	head := make([]byte, 2*pageSize)
	n, _ := db.f.ReadAt(head, 0)
	if n >= pageSize {
		info.MetaA = parseMetaInfo(metaSlotA, head[:pageSize])
	}
	if n >= 2*pageSize {
		info.MetaB = parseMetaInfo(metaSlotB, head[pageSize:2*pageSize])
	}
	if info.MetaA.Valid && info.MetaB.Valid {
		if info.MetaA.Seq >= info.MetaB.Seq {
			info.MetaA.Active, info.ActiveSlot = true, 0
			info.MetaB.Fallback, info.FallbackSlot = true, 1
		} else {
			info.MetaB.Active, info.ActiveSlot = true, 1
			info.MetaA.Fallback, info.FallbackSlot = true, 0
		}
	} else if info.MetaA.Valid {
		info.MetaA.Active, info.ActiveSlot = true, 0
	} else if info.MetaB.Valid {
		info.MetaB.Active, info.ActiveSlot = true, 1
	}

	// Build fallback reachability set (so UI can prove why pending pages are quarantined).
	fallbackSet := map[uint64]bool{}
	var fallbackMeta *MetaInfo
	if info.FallbackSlot == 0 {
		fallbackMeta = &info.MetaA
	} else if info.FallbackSlot == 1 {
		fallbackMeta = &info.MetaB
	}
	if fallbackMeta != nil && fallbackMeta.Root != 0 {
		walkReachable(db.f, fallbackMeta.Root, uint64(st.Size()/pageSize), fallbackSet, 0)
	}
	if fallbackMeta != nil {
		walkChainIDs(db.f, fallbackMeta.FreeHead, uint64(st.Size()/pageSize), fallbackSet)
		walkChainIDs(db.f, fallbackMeta.PendingHead, uint64(st.Size()/pageSize), fallbackSet)
	}

	// Walk free/pending chain pages for the active meta.
	freeChainSet := map[uint64]bool{}
	pendingChainSet := map[uint64]bool{}
	_, info.FreeChainPages, _ = db.loadChain(db.meta.freeHead, "reusable")
	_, info.PendingChainPages, _ = db.loadChain(db.meta.pendingHead, "pending")
	if info.FreeChainPages == nil {
		info.FreeChainPages = []uint64{}
	}
	if info.PendingChainPages == nil {
		info.PendingChainPages = []uint64{}
	}
	for _, id := range info.FreeChainPages {
		freeChainSet[id] = true
	}
	for _, id := range info.PendingChainPages {
		pendingChainSet[id] = true
	}
	reusableSet := map[uint64]bool{}
	for _, id := range info.ReusableIDs {
		reusableSet[id] = true
	}
	pendingSet := map[uint64]bool{}
	for _, id := range info.PendingIDs {
		pendingSet[id] = true
	}

	// Initialize page map entries.
	for id := uint64(0); id < db.p.npages; id++ {
		pi := PageInfo{
			ID:             id,
			Capacity:       pageSize,
			InFallbackTree: fallbackSet[id],
		}
		if id == metaSlotA {
			pi.UsedBytes = metaSumLen + 4
			switch {
			case info.MetaA.Active:
				pi.Role = "meta_active"
			case info.MetaA.Fallback:
				pi.Role = "meta_prev"
			default:
				pi.Role = "meta_corrupt"
			}
		} else if id == metaSlotB {
			pi.UsedBytes = metaSumLen + 4
			switch {
			case info.MetaB.Active:
				pi.Role = "meta_active"
			case info.MetaB.Fallback:
				pi.Role = "meta_prev"
			default:
				pi.Role = "meta_corrupt"
			}
		} else if freeChainSet[id] {
			pi.Role = "free_chain"
			if nd, err := db.getPage(id); err == nil && nd.typ() == bnFree {
				pi.TypeByte = bnFree
				pi.NKeys = freeCount(nd)
				pi.UsedBytes = freeIDsOff + freeCount(nd)*8
				pi.NextPage = freeNext(nd)
			}
		} else if pendingChainSet[id] {
			pi.Role = "pending_chain"
			if nd, err := db.getPage(id); err == nil && nd.typ() == bnFree {
				pi.TypeByte = bnFree
				pi.NKeys = freeCount(nd)
				pi.UsedBytes = freeIDsOff + freeCount(nd)*8
				pi.NextPage = freeNext(nd)
			}
		} else if reusableSet[id] {
			pi.Role = "reusable"
			if nd, err := db.getPage(id); err == nil {
				pi.TypeByte = nd.typ()
				pi.NKeys = nd.nkeys()
				pi.UsedBytes = nodeUsedBytes(nd)
			}
		} else if pendingSet[id] {
			pi.Role = "pending"
			if nd, err := db.getPage(id); err == nil {
				pi.TypeByte = nd.typ()
				pi.NKeys = nd.nkeys()
				pi.UsedBytes = nodeUsedBytes(nd)
			}
		} else {
			pi.Role = "unreferenced"
		}
		info.PageMap[id] = pi
	}

	// Build B+tree snapshot and mark active tree pages.
	if db.root != 0 {
		var walkErr error
		var buildTree func(id uint64, depth int) *TreeNodeInfo
		buildTree = func(id uint64, depth int) *TreeNodeInfo {
			if id < firstDataPg || id >= db.p.npages {
				return nil
			}
			nd, err := db.getPage(id)
			if err != nil {
				if walkErr == nil {
					walkErr = err
				}
				return nil
			}
			if depth+1 > info.TreeHeight {
				info.TreeHeight = depth + 1
			}
			tn := &TreeNodeInfo{
				PageID:   id,
				Depth:    depth,
				NKeys:    nd.nkeys(),
				Capacity: pageSize,
			}
			pi := &info.PageMap[id]
			pi.InActiveTree = true
			pi.TypeByte = nd.typ()
			pi.NKeys = nd.nkeys()
			switch nd.typ() {
			case bnLeaf:
				info.LeafCount++
				tn.Type = "leaf"
				tn.UsedBytes = leafUsed(nd)
				pi.Role = "leaf"
				pi.UsedBytes = tn.UsedBytes
				info.KeyCount += nd.nkeys()
				const maxSample = 6
				for i := 0; i < nd.nkeys(); i++ {
					k, v, _ := leafEntry(nd, i)
					if i == 0 {
						tn.FirstKey = formatKey(k)
						pi.FirstKey = tn.FirstKey
					}
					if i == nd.nkeys()-1 {
						tn.LastKey = formatKey(k)
						pi.LastKey = tn.LastKey
					}
					if i < maxSample {
						tn.SampleKVs = append(tn.SampleKVs, TreeKVEntry{
							Index:  i,
							Key:    formatKey(k),
							Val:    formatKey(v),
							KeyLen: len(k),
							ValLen: len(v),
						})
					} else {
						tn.Truncated = true
					}
				}
			case bnInternal:
				info.InternalCount++
				tn.Type = "internal"
				tn.UsedBytes = intlUsed(nd)
				pi.Role = "internal"
				pi.UsedBytes = tn.UsedBytes
				for i := 0; i < nd.nkeys(); i++ {
					ptr, k, _ := intlEntry(nd, i)
					if i == 0 {
						tn.FirstKey = formatKey(k)
						pi.FirstKey = tn.FirstKey
					}
					if i == nd.nkeys()-1 {
						tn.LastKey = formatKey(k)
						pi.LastKey = tn.LastKey
					}
					edge := TreeChildEdge{
						Index:   i,
						PageID:  ptr,
						SepKey:  formatKey(k),
						IsASCII: isPrintableASCII(k),
					}
					if !edge.IsASCII {
						edge.SepHex = hex.EncodeToString(k)
					}
					tn.Edges = append(tn.Edges, edge)
					if child := buildTree(ptr, depth+1); child != nil {
						tn.Children = append(tn.Children, child)
					}
				}
			}
			return tn
		}
		info.Tree = buildTree(db.root, 0)
		if walkErr != nil {
			return nil, walkErr
		}
	}

	// Quick structural verification using the same logic as Verify.
	if _, err := db.verifyLocked(); err != nil {
		info.VerifyOK = false
		info.VerifyError = err.Error()
		return nil, err
	} else {
		info.VerifyOK = true
	}

	return info, nil
}

// verifyLocked duplicates the check without re-acquiring db.mu by reusing a read-only pass.
func (db *DB) verifyLocked() (int, error) {
	if db.root == 0 {
		return 0, nil
	}
	seen := map[uint64]bool{}
	leafDepth := -1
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
				if i > 0 {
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
			return 0, errCorrupt("page %d is both in the tree and on the free list", id)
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

func nodeUsedBytes(n node) int {
	if len(n) < pageSize {
		return 0
	}
	switch n.typ() {
	case bnLeaf:
		u := leafUsed(n)
		if u > pageSize {
			return pageSize
		}
		return u
	case bnInternal:
		u := intlUsed(n)
		if u > pageSize {
			return pageSize
		}
		return u
	case bnFree:
		u := freeIDsOff + freeCount(n)*8
		if u > pageSize {
			return pageSize
		}
		return u
	default:
		return 0
	}
}

func walkReachable(f *os.File, id, filePages uint64, seen map[uint64]bool, depth int) {
	if id < firstDataPg || id >= filePages || seen[id] || depth > 64 {
		return
	}
	seen[id] = true
	b := make([]byte, pageSize)
	if _, err := f.ReadAt(b, int64(id)*pageSize); err != nil {
		return
	}
	n := node(b)
	if n.typ() != bnInternal {
		return
	}
	nk := n.nkeys()
	off := headSize
	for i := 0; i < nk && off+10 <= pageSize; i++ {
		ptr := binary.LittleEndian.Uint64(n[off:])
		kl := int(binary.LittleEndian.Uint16(n[off+8:]))
		off += 10 + kl
		if off > pageSize {
			break
		}
		walkReachable(f, ptr, filePages, seen, depth+1)
	}
}

func walkChainIDs(f *os.File, head, filePages uint64, seen map[uint64]bool) {
	visited := map[uint64]bool{}
	for id := head; id != 0 && id >= firstDataPg && id < filePages && !visited[id]; {
		visited[id] = true
		seen[id] = true
		b := make([]byte, pageSize)
		if _, err := f.ReadAt(b, int64(id)*pageSize); err != nil {
			return
		}
		n := node(b)
		if n.typ() != bnFree {
			return
		}
		id = freeNext(n)
	}
}

// ReadPage decodes a single 4 KB page (including meta slots) and returns a hex dump.
func (db *DB) ReadPage(id uint64, fullHex bool) (*PageDetail, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if id >= db.p.npages {
		return nil, fmt.Errorf("page %d out of range (0..%d)", id, db.p.npages-1)
	}
	b := make([]byte, pageSize)
	if _, err := db.f.ReadAt(b, int64(id)*pageSize); err != nil {
		return nil, err
	}
	if id != metaSlotA && id != metaSlotB {
		if err := validateNodeAt(id, node(b)); err != nil {
			return nil, err
		}
	}
	info, err := db.inspectLocked()
	if err != nil {
		return nil, err
	}
	pi := info.PageMap[id]
	pd := &PageDetail{
		ID:             id,
		Role:           pi.Role,
		TypeByte:       b[0],
		Capacity:       pageSize,
		InActiveTree:   pi.InActiveTree,
		InFallbackTree: pi.InFallbackTree,
	}

	dumpEnd := 256
	if id == metaSlotA || id == metaSlotB {
		mi := info.MetaA
		if id == metaSlotB {
			mi = info.MetaB
		}
		pd.TypeName = "meta"
		pd.UsedBytes = metaSumLen + 4
		pd.Meta = &mi
		dumpEnd = 128
	} else {
		n := node(b)
		switch n.typ() {
		case bnLeaf:
			pd.TypeName = "leaf"
			pd.NKeys = n.nkeys()
			pd.UsedBytes = nodeUsedBytes(n)
			dumpEnd = pd.UsedBytes
			for i := 0; i < n.nkeys(); i++ {
				k, v, next := leafEntry(n, i)
				if next > pageSize {
					break
				}
				pd.LeafEntries = append(pd.LeafEntries, TreeKVEntry{
					Index:  i,
					Key:    formatKey(k),
					Val:    formatKey(v),
					KeyLen: len(k),
					ValLen: len(v),
				})
			}
		case bnInternal:
			pd.TypeName = "internal"
			pd.NKeys = n.nkeys()
			pd.UsedBytes = nodeUsedBytes(n)
			dumpEnd = pd.UsedBytes
			for i := 0; i < n.nkeys(); i++ {
				ptr, k, next := intlEntry(n, i)
				if next > pageSize {
					break
				}
				pd.IntlEntries = append(pd.IntlEntries, TreeChildEdge{
					Index:   i,
					PageID:  ptr,
					SepKey:  formatKey(k),
					IsASCII: isPrintableASCII(k),
				})
			}
		case bnFree:
			pd.TypeName = "freelist"
			pd.FreeNext = freeNext(n)
			cnt := freeCount(n)
			if cnt > freeCap {
				cnt = freeCap
			}
			pd.NKeys = cnt
			pd.UsedBytes = freeIDsOff + cnt*8
			dumpEnd = pd.UsedBytes
			for i := 0; i < cnt; i++ {
				pd.FreeIDs = append(pd.FreeIDs, freeID(n, i))
			}
		default:
			pd.TypeName = "raw"
			pd.UsedBytes = 0
		}
	}

	if fullHex || dumpEnd > pageSize {
		dumpEnd = pageSize
	}
	if dumpEnd < 64 {
		dumpEnd = 64
	}
	// Round up to 16-byte boundary.
	if rem := dumpEnd % 16; rem != 0 {
		dumpEnd += 16 - rem
	}
	if dumpEnd > pageSize {
		dumpEnd = pageSize
	}
	pd.HexDump = hex.Dump(b[:dumpEnd])
	pd.HexTruncated = dumpEnd < pageSize
	return pd, nil
}

// TraceLookup executes Get(key) and returns every node visited along the root-to-leaf path.
func (db *DB) TraceLookup(key []byte) (*LookupTrace, error) {
	if len(key) == 0 {
		return nil, fmt.Errorf("kv: empty key")
	}
	trace := &LookupTrace{Key: string(key), Steps: []TraceStep{}}
	err := db.View(func(tx *Tx) error {
		trace.Root = tx.snap.root
		if tx.snap.root == 0 {
			return nil
		}
		curID := tx.snap.root
		depth := 0
		for {
			n, err := tx.page(curID)
			if err != nil {
				return err
			}
			if n.typ() == bnLeaf {
				pos, found := leafSearch(n, key)
				step := TraceStep{
					Depth:     depth,
					PageID:    curID,
					Type:      "leaf",
					NKeys:     n.nkeys(),
					ChosenIdx: pos,
					Found:     found,
				}
				if found {
					k, v, _ := leafEntry(n, pos)
					step.ChosenKey = string(k)
					trace.Value = string(v)
					trace.Found = true
				}
				trace.Steps = append(trace.Steps, step)
				return nil
			}
			i := lookupLE(n, key)
			ptr, sk, _ := intlEntry(n, i)
			trace.Steps = append(trace.Steps, TraceStep{
				Depth:      depth,
				PageID:     curID,
				Type:       "internal",
				NKeys:      n.nkeys(),
				ChosenIdx:  i,
				ChosenKey:  string(sk),
				NextPageID: ptr,
			})
			curID = ptr
			depth++
		}
	})
	if err != nil {
		return nil, err
	}
	return trace, nil
}

// InspectFileMeta inspects the raw meta pages of an arbitrary file on disk
// without calling Open (so corrupt/torn pages can be observed before recovery).
func InspectFileMeta(path string) (metaA, metaB MetaInfo, fileSize int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return MetaInfo{}, MetaInfo{}, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return MetaInfo{}, MetaInfo{}, 0, err
	}
	head := make([]byte, 2*pageSize)
	n, _ := f.ReadAt(head, 0)
	if n >= pageSize {
		metaA = parseMetaInfo(metaSlotA, head[:pageSize])
	}
	if n >= 2*pageSize {
		metaB = parseMetaInfo(metaSlotB, head[pageSize:2*pageSize])
	}
	if metaA.Valid && metaB.Valid {
		if metaA.Seq >= metaB.Seq {
			metaA.Active = true
			metaB.Fallback = true
		} else {
			metaB.Active = true
			metaA.Fallback = true
		}
	} else if metaA.Valid {
		metaA.Active = true
	} else if metaB.Valid {
		metaB.Active = true
	}
	return metaA, metaB, st.Size(), nil
}

// CommitPointResult reports the outcome of crashing at one exact point in commit().
type CommitPointResult struct {
	PointIndex     int    `json:"pointIndex"`
	PointName      string `json:"pointName"`
	Crashed        bool   `json:"crashed"`
	RecoveredSeq   uint64 `json:"recoveredSeq"`
	RecoveredSlot  int    `json:"recoveredSlot"`
	RecoveredKeys  int    `json:"recoveredKeys"`
	RecoveredRoot  uint64 `json:"recoveredRoot"`
	CrashKeySaved  bool   `json:"crashKeySaved"`
	AckedAllIntact bool   `json:"ackedAllIntact"`
	VerifyOK       bool   `json:"verifyOk"`
	VerifyError    string `json:"verifyError,omitempty"`
	BaseSeq        uint64 `json:"baseSeq"`
	BaseKeys       int    `json:"baseKeys"`
	BaseSlot       int    `json:"baseSlot"`
}

var crashLabMu sync.Mutex

// SimulateCrashPoints runs the exact crashAfter commit-point sequence on scratch
// temp files (seeded with 40 keys) and returns recovery details for every point.
func SimulateCrashPoints() ([]CommitPointResult, error) {
	crashLabMu.Lock()
	defer crashLabMu.Unlock()

	tmpDir, err := os.MkdirTemp("", "bough-crashpoints-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	results := make([]CommitPointResult, 0, 12)
	for point := 0; point < 16; point++ {
		path := filepath.Join(tmpDir, fmt.Sprintf("pt-%d.db", point))
		db, err := Open(path)
		if err != nil {
			return nil, err
		}
		acked := map[string]string{}
		for i := 0; i < 40; i++ {
			k := fmt.Sprintf("key-%04d", i)
			v := fmt.Sprintf("value-%d", i)
			if err := db.Set([]byte(k), []byte(v)); err != nil {
				db.Close()
				return nil, err
			}
			acked[k] = v
		}
		baseSeq := db.meta.seq
		baseSlot := int(baseSeq % 2)
		baseKeys := len(acked)

		db.crashAfter, db.crashCount = point, 0
		var hitName string
		crashed := func() bool {
			defer func() {
				if r := recover(); r != nil {
					hitName = fmt.Sprintf("%v", r)
				}
			}()
			_ = db.Set([]byte("key-crash"), []byte("value-crash"))
			return false
		}()
		db.crashAfter = -1
		if hitName != "" {
			crashed = true
			const prefix = "kv: simulated crash at "
			if len(hitName) > len(prefix) {
				hitName = hitName[len(prefix):]
			}
		} else {
			hitName = "completed (past final commit point)"
		}
		_ = db.Close()

		rdb, err := Open(path)
		if err != nil {
			return nil, fmt.Errorf("point %d reopen: %w", point, err)
		}
		keys, vErr := rdb.Verify()
		allOK := true
		for k, want := range acked {
			v, ok, gErr := rdb.Get([]byte(k))
			if gErr != nil || !ok || string(v) != want {
				allOK = false
				break
			}
		}
		_, hasCrashKey, _ := rdb.Get([]byte("key-crash"))
		res := CommitPointResult{
			PointIndex:     point,
			PointName:      hitName,
			Crashed:        crashed,
			RecoveredSeq:   rdb.meta.seq,
			RecoveredSlot:  int(rdb.meta.seq % 2),
			RecoveredKeys:  keys,
			RecoveredRoot:  rdb.root,
			CrashKeySaved:  hasCrashKey,
			AckedAllIntact: allOK,
			VerifyOK:       vErr == nil,
			BaseSeq:        baseSeq,
			BaseKeys:       baseKeys,
			BaseSlot:       baseSlot,
		}
		if vErr != nil {
			res.VerifyError = vErr.Error()
		}
		rdb.Close()
		results = append(results, res)
		if !crashed {
			break
		}
	}
	return results, nil
}

// TornMetaResult captures a before/torn/recovered meta-page fallback experiment.
type TornMetaResult struct {
	Target         string   `json:"target"`
	CorruptedSlot  int      `json:"corruptedSlot"`
	CorruptedOff   int      `json:"corruptedOffset"`
	BeforeByteHex  string   `json:"beforeByteHex"`
	AfterByteHex   string   `json:"afterByteHex"`
	FallbackSlot   int      `json:"fallbackSlot"`
	BeforeMetaA    MetaInfo `json:"beforeMetaA"`
	BeforeMetaB    MetaInfo `json:"beforeMetaB"`
	TornMetaA      MetaInfo `json:"tornMetaA"`
	TornMetaB      MetaInfo `json:"tornMetaB"`
	RecoveredSeq   uint64   `json:"recoveredSeq"`
	RecoveredRoot  uint64   `json:"recoveredRoot"`
	RecoveredKeys  int      `json:"recoveredKeys"`
	RecoveredSlot  int      `json:"recoveredSlot"`
	VerifyOK       bool     `json:"verifyOk"`
	LostKey        string   `json:"lostKey"`
	PrevKeyPresent bool     `json:"prevKeyPresent"`
	LostKeyPresent bool     `json:"lostKeyPresent"`
}

// SimulateTornMeta corrupts a specific field in the newest meta slot of a scratch
// DB (leaving the previous slot untouched), inspects the raw torn file, then reopens
// with Open to prove clean fallback to the previous valid meta page.
func SimulateTornMeta(target string) (*TornMetaResult, error) {
	tmpDir, err := os.MkdirTemp("", "bough-torn-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	path := filepath.Join(tmpDir, "torn.db")
	db, err := Open(path)
	if err != nil {
		return nil, err
	}
	for i := 0; i < 10; i++ {
		if err := db.Set([]byte(fmt.Sprintf("base-%02d", i)), []byte(fmt.Sprintf("v-%02d", i))); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := db.Set([]byte("latest-write"), []byte("unlucky-commit")); err != nil {
		db.Close()
		return nil, err
	}
	activeSlot := int(db.meta.seq % 2)
	fallbackSlot := 1 - activeSlot
	_ = db.Close()

	beforeA, beforeB, _, err := InspectFileMeta(path)
	if err != nil {
		return nil, err
	}

	off := metaSumLen // default: CRC
	switch target {
	case "magic":
		off = 0
	case "seq":
		off = 4
	case "root":
		off = 12
	case "crc":
		off = metaSumLen
	default:
		target = "crc"
		off = metaSumLen
	}

	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	fileOff := int64(activeSlot*pageSize + off)
	orig := make([]byte, 1)
	if _, err := f.ReadAt(orig, fileOff); err != nil {
		f.Close()
		return nil, err
	}
	corrupt := []byte{orig[0] ^ 0xFF}
	if _, err := f.WriteAt(corrupt, fileOff); err != nil {
		f.Close()
		return nil, err
	}
	_ = f.Sync()
	_ = f.Close()

	tornA, tornB, _, err := InspectFileMeta(path)
	if err != nil {
		return nil, err
	}

	rdb, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer rdb.Close()
	keys, vErr := rdb.Verify()
	_, prevOK, _ := rdb.Get([]byte("base-09"))
	_, lostOK, _ := rdb.Get([]byte("latest-write"))

	return &TornMetaResult{
		Target:         target,
		CorruptedSlot:  activeSlot,
		CorruptedOff:   off,
		BeforeByteHex:  fmt.Sprintf("0x%02x", orig[0]),
		AfterByteHex:   fmt.Sprintf("0x%02x", corrupt[0]),
		FallbackSlot:   fallbackSlot,
		BeforeMetaA:    beforeA,
		BeforeMetaB:    beforeB,
		TornMetaA:      tornA,
		TornMetaB:      tornB,
		RecoveredSeq:   rdb.meta.seq,
		RecoveredRoot:  rdb.root,
		RecoveredKeys:  keys,
		RecoveredSlot:  int(rdb.meta.seq % 2),
		VerifyOK:       vErr == nil,
		LostKey:        "latest-write",
		PrevKeyPresent: prevOK,
		LostKeyPresent: lostOK,
	}, nil
}

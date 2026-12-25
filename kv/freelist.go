package kv

import (
	"encoding/binary"
	"fmt"
)

// A free list page chains the page ids that can be handed out again:
//
//	byte 0      bnFree
//	bytes 1-8   next free list page, 0 for the end of the chain
//	bytes 9-10  how many ids this page holds
//	bytes 11-   the ids, 8 bytes each
const (
	bnFree       byte = 3
	freeNextOff       = 1
	freeCountOff      = 9
	freeIDsOff        = 11
	freeCap           = (pageSize - freeIDsOff) / 8
)

func newFreePage() node {
	n := make(node, pageSize)
	n[0] = bnFree
	return n
}

func freeNext(n node) uint64 { return binary.LittleEndian.Uint64(n[freeNextOff:]) }
func freeCount(n node) int   { return int(binary.LittleEndian.Uint16(n[freeCountOff:])) }
func freeID(n node, i int) uint64 {
	return binary.LittleEndian.Uint64(n[freeIDsOff+i*8:])
}

func freeAppend(n node, id uint64) {
	binary.LittleEndian.PutUint64(n[freeIDsOff+freeCount(n)*8:], id)
	binary.LittleEndian.PutUint16(n[freeCountOff:], uint16(freeCount(n)+1))
}

// pagesFor reports how many chain pages hold n ids.
func pagesFor(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + freeCap - 1) / freeCap
}

// loadChain reads a chain of free list pages into the ids it holds, plus the
// pages the chain itself occupies.
func (db *DB) loadChain(head uint64, what string) (ids, pages []uint64, err error) {
	seen := map[uint64]bool{}
	for id := head; id != 0; {
		if id < firstDataPg || id >= db.p.npages {
			return nil, nil, errCorrupt("%s free list points at page %d, outside the file", what, id)
		}
		if seen[id] {
			return nil, nil, errCorrupt("%s free list loops at page %d", what, id)
		}
		seen[id] = true
		b, rerr := db.p.read(id)
		if rerr != nil {
			return nil, nil, rerr
		}
		n := node(b)
		if n.typ() != bnFree {
			return nil, nil, errCorrupt("%s free list page %d has type %d", what, id, n.typ())
		}
		if freeCount(n) > freeCap {
			return nil, nil, errCorrupt("%s free list page %d claims %d ids", what, id, freeCount(n))
		}
		for i := 0; i < freeCount(n); i++ {
			ids = append(ids, freeID(n, i))
		}
		pages = append(pages, id)
		id = freeNext(n)
	}
	return ids, pages, nil
}

// reserveChainPages picks the pages the two new chains will occupy. They come
// out of the reusable list when it can spare them, and are appended otherwise.
// Pages being freed by this commit are never used: they are still reachable from
// the meta page that a crash would fall back to, so overwriting one of them
// before the new meta is durable would damage the version it has to fall back
// to. That includes the previous chains' own pages.
func (db *DB) reserveChainPages(free []uint64, pendingIDs int) (pages, rest []uint64) {
	nF := len(free)
	// k pages are taken out of the reusable list and a pages are appended, with
	// k+a == pagesFor(nF-k) + pagesFor(pendingIDs). Prefer the largest k, so the
	// chains cost no file growth whenever the reusable list can pay for them.
	bestTotal, bestK := -1, 0
	for k := 0; k <= nF; k++ {
		need := pagesFor(nF-k) + pagesFor(pendingIDs)
		if need < k {
			continue // k pages taken but fewer needed: that would strand pages
		}
		if bestTotal < 0 || need < bestTotal || (need == bestTotal && k > bestK) {
			bestTotal, bestK = need, k
		}
	}
	if bestTotal < 0 {
		bestTotal, bestK = pagesFor(nF)+pagesFor(pendingIDs), 0
	}
	rest = free[:nF-bestK]
	pages = append(pages, free[nF-bestK:]...)
	for i := bestK; i < bestTotal; i++ {
		pages = append(pages, db.appendPage())
	}
	return pages, rest
}

// writeChainWith stores ids in the given pages and returns the chain head.
func (db *DB) writeChainWith(pages []uint64, ids []uint64) uint64 {
	if pagesFor(len(ids)) != len(pages) {
		panic(fmt.Sprintf("kv: %d chain pages for %d ids (ids=%v pages=%v)", len(pages), len(ids), ids, pages))
	}
	var head uint64
	for i, pg := range pages {
		n := newFreePage()
		start := i * freeCap
		end := start + freeCap
		if end > len(ids) {
			end = len(ids)
		}
		for _, id := range ids[start:end] {
			freeAppend(n, id)
		}
		binary.LittleEndian.PutUint64(n[freeNextOff:], head)
		db.pending[pg] = n
		head = pg
	}
	return head
}

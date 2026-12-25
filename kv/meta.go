package kv

import (
	"encoding/binary"
	"hash/crc32"
)

// The first two pages of the file are the two meta slots. A commit writes the
// new meta into the slot it did not use last time, so a torn or partially
// written meta always leaves the previous one readable.
//
//	bytes 0-3    magic "KVD1"
//	bytes 4-11   commit sequence number
//	bytes 12-19  root page id (0 means the store is empty)
//	bytes 20-27  number of pages in use
//	bytes 28-35  first page of the reusable free list (0 means none)
//	bytes 36-43  first page of the pending free list (0 means none)
//	bytes 44-47  CRC-32 of bytes 0-43
//
// The reusable list holds pages that no committed version can reach, so the
// next commit may allocate them. The pending list holds pages freed by the
// previous commit: they are still reachable from the meta page before it, which
// is the page a crash would fall back to, so they are only handed to the
// reusable list one commit later.
const (
	metaMagic   = "KVD1"
	metaSlotA   = uint64(0)
	metaSlotB   = uint64(1)
	firstDataPg = uint64(2)
	metaSumLen  = 44
)

type meta struct {
	seq         uint64
	root        uint64
	npages      uint64
	freeHead    uint64
	pendingHead uint64
}

func encodeMeta(m meta) []byte {
	b := make([]byte, pageSize)
	copy(b, metaMagic)
	binary.LittleEndian.PutUint64(b[4:], m.seq)
	binary.LittleEndian.PutUint64(b[12:], m.root)
	binary.LittleEndian.PutUint64(b[20:], m.npages)
	binary.LittleEndian.PutUint64(b[28:], m.freeHead)
	binary.LittleEndian.PutUint64(b[36:], m.pendingHead)
	binary.LittleEndian.PutUint32(b[metaSumLen:], crc32.ChecksumIEEE(b[:metaSumLen]))
	return b
}

func decodeMeta(b []byte) (meta, bool) {
	if len(b) < pageSize || string(b[:4]) != metaMagic {
		return meta{}, false
	}
	if crc32.ChecksumIEEE(b[:metaSumLen]) != binary.LittleEndian.Uint32(b[metaSumLen:]) {
		return meta{}, false
	}
	m := meta{
		seq:         binary.LittleEndian.Uint64(b[4:]),
		root:        binary.LittleEndian.Uint64(b[12:]),
		npages:      binary.LittleEndian.Uint64(b[20:]),
		freeHead:    binary.LittleEndian.Uint64(b[28:]),
		pendingHead: binary.LittleEndian.Uint64(b[36:]),
	}
	if m.npages < firstDataPg {
		return meta{}, false
	}
	if m.root != 0 && (m.root < firstDataPg || m.root >= m.npages) {
		return meta{}, false
	}
	for _, h := range []uint64{m.freeHead, m.pendingHead} {
		if h != 0 && (h < firstDataPg || h >= m.npages) {
			return meta{}, false
		}
	}
	return m, true
}

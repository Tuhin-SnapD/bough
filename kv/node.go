package kv

import (
	"encoding/binary"
	"fmt"
)

// On-disk node formats. Every node occupies exactly one page.
//
//	byte 0      node type: bnLeaf or bnInternal
//	bytes 1-2   number of keys (little endian)
//
// Leaf: entries are packed back to back, each as
//
//	uint16 key length, uint32 value length, key bytes, value bytes
//
// Internal: children are packed back to back, each as
//
//	uint64 page id, uint16 key length, key bytes
//
// where the key is the smallest key reachable through that child.
const (
	pageSize = 4096
	headSize = 3

	bnLeaf     byte = 1
	bnInternal byte = 2
)

type node []byte

// nodeCap is the scratch size for a node being built. A node may overflow a
// page while it is being built and is split before it is ever written, so the
// scratch buffer has to be able to hold an overfull node.
const nodeCap = 2 * pageSize

func newLeaf() node     { n := make(node, nodeCap); n[0] = bnLeaf; return n }
func newInternal() node { n := make(node, nodeCap); n[0] = bnInternal; return n }

func (n node) typ() byte      { return n[0] }
func (n node) nkeys() int     { return int(binary.LittleEndian.Uint16(n[1:3])) }
func (n node) setNkeys(k int) { binary.LittleEndian.PutUint16(n[1:3], uint16(k)) }

// validateNode verifies that every encoded length fits inside the page before
// the accessors slice the page. Callers that have a page id use validateNodeAt
// so corruption errors name the page.
func validateNodeAt(id uint64, n node) error {
	switch n.typ() {
	case bnLeaf:
		off := headSize
		for i := 0; i < n.nkeys(); i++ {
			if off+6 > len(n) {
				return errCorrupt(
					"page %d: leaf entry %d offset %d overflows page size %d",
					id, i, off, len(n))
			}
			kl := int(binary.LittleEndian.Uint16(n[off:]))
			if off+6+kl > len(n) {
				return errCorrupt(
					"page %d: leaf key length %d at entry %d overflows page size %d",
					id, kl, i, len(n))
			}
			vl := int(binary.LittleEndian.Uint32(n[off+2:]))
			if off+6+kl+vl > len(n) {
				return errCorrupt(
					"page %d: leaf value length %d at entry %d overflows page size %d",
					id, vl, i, len(n))
			}
			off += 6 + kl + vl
		}
	case bnInternal:
		off := headSize
		for i := 0; i < n.nkeys(); i++ {
			if off+10 > len(n) {
				return errCorrupt(
					"page %d: internal entry %d offset %d overflows page size %d",
					id, i, off, len(n))
			}
			kl := int(binary.LittleEndian.Uint16(n[off+8:]))
			if off+10+kl > len(n) {
				return errCorrupt(
					"page %d: internal key length %d at entry %d overflows page size %d",
					id, kl, i, len(n))
			}
			off += 10 + kl
		}
	}
	return nil
}

// leafEntry returns the key and value at position i, and the offset just past it.
func leafEntry(n node, i int) (k, v []byte, next int) {
	off := headSize
	for j := 0; j < i; j++ {
		kl := int(binary.LittleEndian.Uint16(n[off:]))
		vl := int(binary.LittleEndian.Uint32(n[off+2:]))
		off += 6 + kl + vl
	}
	kl := int(binary.LittleEndian.Uint16(n[off:]))
	vl := int(binary.LittleEndian.Uint32(n[off+2:]))
	k = n[off+6 : off+6+kl]
	v = n[off+6+kl : off+6+kl+vl]
	return k, v, off + 6 + kl + vl
}

// leafUsed reports how many bytes of the page a leaf uses.
func leafUsed(n node) int {
	off := headSize
	for i := 0; i < n.nkeys(); i++ {
		kl := int(binary.LittleEndian.Uint16(n[off:]))
		vl := int(binary.LittleEndian.Uint32(n[off+2:]))
		off += 6 + kl + vl
	}
	return off
}

// leafAppend writes one entry at off and returns the offset just past it.
func leafAppend(n node, off int, k, v []byte) int {
	binary.LittleEndian.PutUint16(n[off:], uint16(len(k)))
	binary.LittleEndian.PutUint32(n[off+2:], uint32(len(v)))
	copy(n[off+6:], k)
	copy(n[off+6+len(k):], v)
	return off + 6 + len(k) + len(v)
}

// intlEntry returns the child pointer and key at position i, and the offset just past it.
func intlEntry(n node, i int) (ptr uint64, k []byte, next int) {
	off := headSize
	for j := 0; j < i; j++ {
		kl := int(binary.LittleEndian.Uint16(n[off+8:]))
		off += 10 + kl
	}
	ptr = binary.LittleEndian.Uint64(n[off:])
	kl := int(binary.LittleEndian.Uint16(n[off+8:]))
	k = n[off+10 : off+10+kl]
	return ptr, k, off + 10 + kl
}

func intlUsed(n node) int {
	off := headSize
	for i := 0; i < n.nkeys(); i++ {
		kl := int(binary.LittleEndian.Uint16(n[off+8:]))
		off += 10 + kl
	}
	return off
}

func intlAppend(n node, off int, ptr uint64, k []byte) int {
	binary.LittleEndian.PutUint64(n[off:], ptr)
	binary.LittleEndian.PutUint16(n[off+8:], uint16(len(k)))
	copy(n[off+10:], k)
	return off + 10 + len(k)
}

// checkLimit rejects keys and values that cannot fit in a single page.
func checkLimit(k, v []byte) error {
	if len(k) == 0 {
		return fmt.Errorf("kv: empty key")
	}
	if len(k) > pageSize/4 {
		return fmt.Errorf("kv: key of %d bytes is too large", len(k))
	}
	if len(v) > pageSize/2 {
		return fmt.Errorf("kv: value of %d bytes is too large", len(v))
	}
	if headSize+6+len(k)+len(v) > pageSize/2 {
		return fmt.Errorf("kv: entry of %d bytes is too large", len(k)+len(v))
	}
	return nil
}

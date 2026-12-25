package kv

import (
	"bytes"
	"fmt"
)

// btree is the copy-on-write B+tree. Every function here is pure: it takes the
// pages it reads and returns freshly built nodes, and never writes in place.
// That is what makes a crash land on either the old tree or the new one.
type btree struct {
	get func(uint64) (node, error)
	new func(node) uint64
	del func(uint64)
}

// lookupLE returns the largest i whose key is <= key, or 0 if key sorts before
// every key in the node.
func lookupLE(n node, key []byte) int {
	lo, hi := 0, n.nkeys()-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		var mk []byte
		if n.typ() == bnLeaf {
			mk, _, _ = leafEntry(n, mid)
		} else {
			_, mk, _ = intlEntry(n, mid)
		}
		if bytes.Compare(mk, key) <= 0 {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// leafSearch returns the position of key in a leaf and whether it is present.
func leafSearch(n node, key []byte) (int, bool) {
	lo, hi := 0, n.nkeys()
	for lo < hi {
		mid := (lo + hi) / 2
		mk, _, _ := leafEntry(n, mid)
		if bytes.Compare(mk, key) < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < n.nkeys() {
		if mk, _, _ := leafEntry(n, lo); bytes.Equal(mk, key) {
			return lo, true
		}
	}
	return lo, false
}

func firstKey(n node) []byte {
	if n.nkeys() == 0 {
		return nil
	}
	if n.typ() == bnLeaf {
		k, _, _ := leafEntry(n, 0)
		return k
	}
	_, k, _ := intlEntry(n, 0)
	return k
}

// leafInsert returns a new leaf with key set to val, replacing it if present.
func leafInsert(n node, key, val []byte) node {
	pos, found := leafSearch(n, key)
	out := newLeaf()
	off, oi := headSize, 0
	for i := 0; i < n.nkeys(); i++ {
		if i == pos {
			off = leafAppend(out, off, key, val)
			oi++
			if found {
				continue
			}
		}
		k, v, _ := leafEntry(n, i)
		off = leafAppend(out, off, k, v)
		oi++
	}
	if pos >= n.nkeys() {
		off = leafAppend(out, off, key, val)
		oi++
	}
	out.setNkeys(oi)
	return out
}

// leafDelete returns a new leaf without key.
func leafDelete(n node, key []byte) (node, bool) {
	pos, found := leafSearch(n, key)
	if !found {
		return n, false
	}
	out := newLeaf()
	off := headSize
	oi := 0
	for i := 0; i < n.nkeys(); i++ {
		if i == pos {
			continue
		}
		k, v, _ := leafEntry(n, i)
		off = leafAppend(out, off, k, v)
		oi++
	}
	out.setNkeys(oi)
	return out, true
}

// splitLeaf splits a leaf roughly in half by bytes.
func splitLeaf(n node) (node, node) {
	total := leafUsed(n) - headSize
	left, right := newLeaf(), newLeaf()
	offL, offR := headSize, headSize
	used, nl, nr := 0, 0, 0
	for i := 0; i < n.nkeys(); i++ {
		k, v, _ := leafEntry(n, i)
		size := 6 + len(k) + len(v)
		if used < total/2 {
			offL = leafAppend(left, offL, k, v)
			nl++
			used += size
		} else {
			offR = leafAppend(right, offR, k, v)
			nr++
		}
	}
	left.setNkeys(nl)
	right.setNkeys(nr)
	return left, right
}

// splitInternal splits an internal node roughly in half by children.
func splitInternal(n node) (node, node) {
	half := n.nkeys() / 2
	left, right := newInternal(), newInternal()
	offL, offR := headSize, headSize
	for i := 0; i < n.nkeys(); i++ {
		ptr, k, _ := intlEntry(n, i)
		if i < half {
			offL = intlAppend(left, offL, ptr, k)
		} else {
			offR = intlAppend(right, offR, ptr, k)
		}
	}
	left.setNkeys(half)
	right.setNkeys(n.nkeys() - half)
	return left, right
}

func overfull(n node) bool {
	if n.typ() == bnLeaf {
		return leafUsed(n) > pageSize
	}
	return intlUsed(n) > pageSize
}

// insert returns a new subtree with key set to val. The result may be overfull;
// the caller splits it.
func (t *btree) insert(n node, key, val []byte) (node, error) {
	if n.typ() == bnLeaf {
		return leafInsert(n, key, val), nil
	}
	i := lookupLE(n, key)
	ptr, _, _ := intlEntry(n, i)
	child, err := t.get(ptr)
	if err != nil {
		return nil, err
	}
	nc, err := t.insert(child, key, val)
	if err != nil {
		return nil, err
	}
	// Rebuild this internal node with the updated child, keeping the stored
	// separator keys of the children we did not touch.
	out := newInternal()
	off, oi := headSize, 0
	for j := 0; j < n.nkeys(); j++ {
		if j != i {
			p, k, _ := intlEntry(n, j)
			off = intlAppend(out, off, p, k)
			oi++
			continue
		}
		t.del(ptr)
		if overfull(nc) {
			l, r := splitNode(nc)
			off = intlAppend(out, off, t.new(l), firstKey(l))
			off = intlAppend(out, off, t.new(r), firstKey(r))
			oi += 2
			continue
		}
		off = intlAppend(out, off, t.new(nc), firstKey(nc))
		oi++
	}
	out.setNkeys(oi)
	return out, nil
}

// delete returns a new subtree without key, and whether the key was there.
func (t *btree) delete(n node, key []byte) (node, bool, error) {
	if n.typ() == bnLeaf {
		out, ok := leafDelete(n, key)
		if !ok {
			return n, false, nil
		}
		return out, true, nil
	}
	i := lookupLE(n, key)
	ptr, _, _ := intlEntry(n, i)
	child, err := t.get(ptr)
	if err != nil {
		return nil, false, err
	}
	nc, ok, err := t.delete(child, key)
	if err != nil || !ok {
		return n, ok, err
	}
	out := newInternal()
	off, oi := headSize, 0
	for j := 0; j < n.nkeys(); j++ {
		if j != i {
			p, k, _ := intlEntry(n, j)
			off = intlAppend(out, off, p, k)
			oi++
			continue
		}
		t.del(ptr)
		if nc.nkeys() == 0 {
			continue // the child emptied out: unlink it
		}
		off = intlAppend(out, off, t.new(nc), firstKey(nc))
		oi++
	}
	out.setNkeys(oi)
	return out, true, nil
}

// splitNode splits an overfull node into two nodes that both fit a page.
func splitNode(n node) (node, node) {
	if n.typ() == bnLeaf {
		return splitLeaf(n)
	}
	l, r := splitInternal(n)
	return l, r
}

// lookup walks the tree to key.
func (t *btree) lookup(root uint64, key []byte) ([]byte, bool, error) {
	if root == 0 {
		return nil, false, nil
	}
	n, err := t.get(root)
	if err != nil {
		return nil, false, err
	}
	for n.typ() != bnLeaf {
		i := lookupLE(n, key)
		ptr, _, _ := intlEntry(n, i)
		if n, err = t.get(ptr); err != nil {
			return nil, false, err
		}
	}
	pos, found := leafSearch(n, key)
	if !found {
		return nil, false, nil
	}
	_, v, _ := leafEntry(n, pos)
	out := make([]byte, len(v))
	copy(out, v)
	return out, true, nil
}

func (n node) String() string {
	return fmt.Sprintf("node(type=%d keys=%d)", n.typ(), n.nkeys())
}

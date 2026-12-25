package kv

import (
	"fmt"
	"os"
)

// pager owns the file. Pages are append-only: a page id is never reused, so a
// page that belonged to a previous version of the tree is never overwritten by
// a newer one. Space reuse is the free list's job and is not implemented yet.
type pager struct {
	f      *os.File
	npages uint64
}

func (p *pager) read(id uint64) ([]byte, error) {
	return p.readUpTo(id, p.npages)
}

// readUpTo reads a page, refusing anything at or past limit. A reader passes its
// own snapshot's page count, so a page the writer appended afterwards can never
// be mistaken for part of the reader's version.
func (p *pager) readUpTo(id, limit uint64) ([]byte, error) {
	if id >= limit {
		return nil, fmt.Errorf("kv: page %d is past the end of the version (%d pages)", id, limit)
	}
	b := make([]byte, pageSize)
	if _, err := p.f.ReadAt(b, int64(id)*pageSize); err != nil {
		return nil, fmt.Errorf("kv: reading page %d: %w", id, err)
	}
	return b, nil
}

func (p *pager) writeAt(id uint64, b []byte) error {
	if len(b) != pageSize {
		return fmt.Errorf("kv: page %d is %d bytes, want %d", id, len(b), pageSize)
	}
	if _, err := p.f.WriteAt(b, int64(id)*pageSize); err != nil {
		return fmt.Errorf("kv: writing page %d: %w", id, err)
	}
	return nil
}

func (p *pager) sync() error {
	return p.f.Sync()
}

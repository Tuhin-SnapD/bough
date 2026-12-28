package kv

import (
	"fmt"
	"os"
)

// pager owns the file. A page comes from the reusable free list when one is
// available and no reader snapshot is live; otherwise it is appended. Pages
// freed by a commit wait one generation in the pending list before becoming
// reusable, so a commit or crash fallback cannot overwrite a page it still
// needs. See kv/freelist.go for the chain format and the Pending -> Reusable
// -> Chain flow in commit.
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

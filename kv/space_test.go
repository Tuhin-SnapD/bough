package kv

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestFileSizeBounded is the point of the free list: rewriting the same keys
// over and over must not grow the file without bound.
func TestFileSizeBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const n = 3000
	key := func(i int) []byte { return []byte(fmt.Sprintf("key-%06d", i)) }

	for i := 0; i < n; i++ {
		if err := db.Set(key(i), []byte("first")); err != nil {
			t.Fatal(err)
		}
	}
	size := func() int64 {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return st.Size()
	}
	first := size()
	s1 := db.Stats()

	const rounds = 10
	for r := 0; r < rounds; r++ {
		for i := 0; i < n; i++ {
			if err := db.Set(key(i), []byte(fmt.Sprintf("round-%d", r))); err != nil {
				t.Fatal(err)
			}
		}
	}
	after := size()
	s2 := db.Stats()

	// Ten full rewrites of 3000 keys would be tens of megabytes without reuse.
	if after > first*2 {
		t.Fatalf("file grew from %d to %d bytes over %d rewrites (pages %d -> %d)",
			first, after, rounds, s1.Pages, s2.Pages)
	}
	if s2.FreePages == 0 {
		t.Fatalf("the free list is empty after %d rewrites, pages %d", rounds, s2.Pages)
	}
	if _, err := db.Verify(); err != nil {
		t.Fatalf("verify: %v", err)
	}
	t.Logf("%d keys, %d rewrites: file %d -> %d bytes, pages %d -> %d, reusable pages %d, pending %d, list pages %d",
		n, rounds, first, after, s1.Pages, s2.Pages, s2.FreePages, s2.PendingPages, s2.ChainPages)

	// Deleting everything and writing again must not leave the file at its high
	// water mark either.
	for i := 0; i < n; i++ {
		if _, err := db.Del(key(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Verify(); err != nil {
		t.Fatalf("verify after deleting everything: %v", err)
	}
	for i := 0; i < n; i++ {
		if err := db.Set(key(i), []byte("again")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Verify(); err != nil {
		t.Fatalf("verify after rewriting: %v", err)
	}
	s3 := db.Stats()
	if s3.Pages > s2.Pages*2 {
		t.Fatalf("pages jumped from %d to %d after a delete and rewrite", s2.Pages, s3.Pages)
	}
}

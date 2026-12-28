package kv

import (
	"path/filepath"
	"testing"
)

func TestOpenRejectsSecondOpenAndCloseReleasesLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(path)
	if err == nil {
		if second != nil {
			second.Close()
		}
		t.Fatal("second Open of the same path succeeded")
	}
	if err := first.Set([]byte("a"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open after Close failed: %v", err)
	}
	defer again.Close()
	keys, err := again.Verify()
	if err != nil {
		t.Fatal(err)
	}
	if keys != 1 {
		t.Fatalf("keys = %d, want 1", keys)
	}
}

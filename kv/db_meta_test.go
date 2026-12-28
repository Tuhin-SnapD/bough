package kv

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeStore(t *testing.T, path string) {
	t.Helper()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if err := db.Set([]byte(fmt.Sprintf("key-%d", i)), []byte("value")); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func damageSlot(t *testing.T, path string, slot uint64) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0, 0, 0, 0}, int64(slot*pageSize)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenAllowsOneDamagedMetaSlot(t *testing.T) {
	for _, slot := range []uint64{metaSlotA, metaSlotB} {
		t.Run(fmt.Sprintf("slot-%d", slot), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store.db")
			makeStore(t, path)
			damageSlot(t, path, slot)
			db, err := Open(path)
			if err != nil {
				t.Fatalf("one damaged slot %d: Open: %v", slot, err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOpenRejectsBothDamagedMetaSlots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	makeStore(t, path)
	damageSlot(t, path, metaSlotA)
	damageSlot(t, path, metaSlotB)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Open(path)
	var corrupt *CorruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("Open error = %v, want CorruptError", err)
	}
	msg := err.Error()
	for _, want := range []string{"slot A", "slot B"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error missing %q: %s", want, msg)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("Open modified file with two damaged meta slots")
	}
}

func TestOpenInitializesBrandNewFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set([]byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

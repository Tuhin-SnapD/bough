package kv

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestFailedSetRestoresTransactionState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 500; i++ {
		if err := db.Set([]byte(fmt.Sprintf("key-%04d", i)), []byte("value")); err != nil {
			t.Fatal(err)
		}
	}
	keysBefore, err := db.Verify()
	if err != nil {
		t.Fatal(err)
	}
	statsBefore := db.Stats()
	rootBefore := db.root

	origGet := db.tree.get
	db.tree.get = func(id uint64) (node, error) {
		if id != db.root {
			db.newPage(newLeaf())
			db.release(db.root)
			return nil, errors.New("injected read failure")
		}
		return origGet(id)
	}
	err = db.Set([]byte("key-new"), []byte("value"))
	db.tree.get = origGet
	var corrupt *CorruptError
	if err == nil || errors.As(err, &corrupt) {
		t.Fatalf("Set error = %v, want injected read failure", err)
	}
	if got := db.Stats(); got != statsBefore {
		t.Fatalf("Stats after failed Set = %+v, want %+v", got, statsBefore)
	}
	if db.root != rootBefore {
		t.Fatalf("root after failed Set = %d, want %d", db.root, rootBefore)
	}
	keysAfter, err := db.Verify()
	if err != nil {
		t.Fatalf("Verify after failed Set: %v", err)
	}
	if keysAfter != keysBefore {
		t.Fatalf("keys after failed Set = %d, want %d", keysAfter, keysBefore)
	}
	if _, ok, err := db.Get([]byte("key-new")); err != nil || ok {
		t.Fatalf("failed Set left key-new visible: ok=%v err=%v", ok, err)
	}

	if err := db.Set([]byte("key-new"), []byte("value")); err != nil {
		t.Fatalf("subsequent Set: %v", err)
	}
	if _, err := db.Verify(); err != nil {
		t.Fatalf("Verify after subsequent Set: %v", err)
	}
}

func TestFailedDelRestoresTransactionState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 500; i++ {
		if err := db.Set([]byte(fmt.Sprintf("key-%04d", i)), []byte("value")); err != nil {
			t.Fatal(err)
		}
	}
	keysBefore, err := db.Verify()
	if err != nil {
		t.Fatal(err)
	}
	statsBefore := db.Stats()
	rootBefore := db.root

	origGet := db.tree.get
	db.tree.get = func(id uint64) (node, error) {
		if id != db.root {
			db.newPage(newLeaf())
			db.release(db.root)
			return nil, errors.New("injected read failure")
		}
		return origGet(id)
	}
	_, err = db.Del([]byte("key-0001"))
	db.tree.get = origGet
	if err == nil {
		t.Fatal("Del returned nil error")
	}
	if got := db.Stats(); got != statsBefore {
		t.Fatalf("Stats after failed Del = %+v, want %+v", got, statsBefore)
	}
	if db.root != rootBefore {
		t.Fatalf("root after failed Del = %d, want %d", db.root, rootBefore)
	}
	keysAfter, err := db.Verify()
	if err != nil {
		t.Fatalf("Verify after failed Del: %v", err)
	}
	if keysAfter != keysBefore {
		t.Fatalf("keys after failed Del = %d, want %d", keysAfter, keysBefore)
	}
	if _, ok, err := db.Get([]byte("key-0001")); err != nil || !ok {
		t.Fatalf("failed Del removed key-0001: ok=%v err=%v", ok, err)
	}
}

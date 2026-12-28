package kv

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestUpdateBuffersWritesAndCommitsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.Update(func(tx *Tx) error {
		if err := tx.Set([]byte("a"), []byte("1")); err != nil {
			return err
		}
		if err := tx.Set([]byte("b"), []byte("2")); err != nil {
			return err
		}
		v, ok, err := tx.Get([]byte("a"))
		if err != nil || !ok || string(v) != "1" {
			return fmt.Errorf("buffered read = %q ok=%v err=%v", v, ok, err)
		}
		deleted, err := tx.Del([]byte("a"))
		if err != nil || !deleted {
			return fmt.Errorf("buffered delete = %v err=%v", deleted, err)
		}
		return tx.Set([]byte("a"), []byte("3"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, err := db.Get([]byte("a")); err != nil || !ok || string(v) != "3" {
		t.Fatalf("a = %q ok=%v err=%v", v, ok, err)
	}
	if v, ok, err := db.Get([]byte("b")); err != nil || !ok || string(v) != "2" {
		t.Fatalf("b = %q ok=%v err=%v", v, ok, err)
	}
	if _, err := db.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateErrorAbortsAndLeavesStoreUntouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Set([]byte("existing"), []byte("value")); err != nil {
		t.Fatal(err)
	}
	statsBefore := db.Stats()
	rootBefore := db.root
	boom := errors.New("abort update")
	err = db.Update(func(tx *Tx) error {
		if err := tx.Set([]byte("new"), []byte("value")); err != nil {
			return err
		}
		if _, err := tx.Del([]byte("existing")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Update error = %v, want boom", err)
	}
	if got := db.Stats(); got != statsBefore {
		t.Fatalf("Stats after abort = %+v, want %+v", got, statsBefore)
	}
	if db.root != rootBefore {
		t.Fatalf("root after abort = %d, want %d", db.root, rootBefore)
	}
	if _, ok, err := db.Get([]byte("new")); err != nil || ok {
		t.Fatalf("aborted new key visible: ok=%v err=%v", ok, err)
	}
	if v, ok, err := db.Get([]byte("existing")); err != nil || !ok || string(v) != "value" {
		t.Fatalf("existing = %q ok=%v err=%v", v, ok, err)
	}
	if _, err := db.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestReadOnlyTxRejectsWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.View(func(tx *Tx) error {
		if err := tx.Set([]byte("a"), []byte("1")); err == nil {
			t.Fatal("read-only Set succeeded")
		}
		if _, err := tx.Del([]byte("a")); err == nil {
			t.Fatal("read-only Del succeeded")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUpdateCrashLeavesBothOrNeitherKey(t *testing.T) {
	for point := 0; point < 8; point++ {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("update-%d.db", point))
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		db.crashAfter = point
		crashed := func() (hit bool) {
			defer func() {
				if recover() != nil {
					hit = true
				}
			}()
			err := db.Update(func(tx *Tx) error {
				if err := tx.Set([]byte("a"), []byte("1")); err != nil {
					return err
				}
				return tx.Set([]byte("b"), []byte("2"))
			})
			if err != nil {
				t.Fatalf("point %d: Update: %v", point, err)
			}
			return false
		}()
		db.crashAfter = -1
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(path)
		if err != nil {
			t.Fatalf("point %d reopen: %v", point, err)
		}
		if _, err := reopened.Verify(); err != nil {
			t.Fatalf("point %d Verify: %v", point, err)
		}
		_, okA, errA := reopened.Get([]byte("a"))
		_, okB, errB := reopened.Get([]byte("b"))
		if errA != nil || errB != nil {
			t.Fatalf("point %d Get: a=%v b=%v", point, errA, errB)
		}
		if okA != okB {
			t.Fatalf("point %d: a=%v b=%v, want both or neither", point, okA, okB)
		}
		reopened.Close()
		if !crashed {
			break
		}
	}
}

package kv

import (
	"fmt"
	"path/filepath"
	"testing"
)

// The kill loop in crash_test.go lands wherever the scheduler puts it. This
// test is the deterministic version: it stops the commit at every single point
// in its sequence and checks that reopening the file yields the previous
// version, sound, with every acknowledged key present.

func TestCrashAtEveryCommitPoint(t *testing.T) {
	for point := 0; point < 12; point++ {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("kv-%d.db", point))
		db, err := Open(path)
		if err != nil {
			t.Fatalf("point %d: open: %v", point, err)
		}
		acked := map[string]string{}
		for i := 0; i < 40; i++ {
			k := fmt.Sprintf("key-%04d", i)
			v := fmt.Sprintf("value-%d", i)
			if err := db.Set([]byte(k), []byte(v)); err != nil {
				t.Fatalf("point %d: set %d: %v", point, i, err)
			}
			acked[k] = v
		}

		// Now commit once more with the crash scheduled inside it.
		db.crashAfter, db.crashCount = point, 0
		crashed := func() (hit bool) {
			defer func() {
				if r := recover(); r != nil {
					hit = true
				}
			}()
			if err := db.Set([]byte("key-crash"), []byte("value-crash")); err != nil {
				t.Fatalf("point %d: set: %v", point, err)
			}
			return false
		}()
		db.crashAfter = -1
		if err := db.Close(); err != nil {
			t.Fatalf("point %d: close: %v", point, err)
		}

		db, err = Open(path)
		if err != nil {
			t.Fatalf("point %d (crashed=%v): reopen: %v", point, crashed, err)
		}
		keys, err := db.Verify()
		if err != nil {
			t.Fatalf("point %d (crashed=%v): verify after reopening: %v", point, crashed, err)
		}
		for k, want := range acked {
			v, ok, err := db.Get([]byte(k))
			if err != nil || !ok || string(v) != want {
				t.Fatalf("point %d (crashed=%v): acknowledged key %s lost or wrong: %q %v %v",
					point, crashed, k, v, ok, err)
			}
		}
		if keys < len(acked) || keys > len(acked)+1 {
			t.Fatalf("point %d (crashed=%v): %d keys, %d acknowledged", point, crashed, keys, len(acked))
		}
		if err := db.Close(); err != nil {
			t.Fatalf("point %d: final close: %v", point, err)
		}
	}
}

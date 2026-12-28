package kv

import (
	"fmt"
	"sync"
	"testing"
)

func TestConcurrentViewAndCommitsKeepSnapshotsReadable(t *testing.T) {
	path := t.TempDir() + "/store.db"
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Set([]byte("base"), []byte("v")); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := db.Set([]byte(fmt.Sprintf("k-%d", i)), []byte("v")); err != nil {
				t.Error(err)
				return
			}
		}
	}()

	for i := 0; i < 100; i++ {
		if err := db.View(func(tx *Tx) error {
			if _, ok, err := tx.Get([]byte("base")); err != nil || !ok {
				return fmt.Errorf("base key missing: ok=%v err=%v", ok, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	if _, err := db.Verify(); err != nil {
		t.Fatal(err)
	}
}

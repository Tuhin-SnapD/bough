package kv

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// A snapshot must stay put while the writer keeps committing. If the writer
// reused a page a reader could reach, the second read inside the same View would
// come back different, or fail outright.
func TestSnapshotDoesNotMove(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const keys = 120
	key := func(i int) []byte { return []byte(fmt.Sprintf("key-%04d", i)) }
	for i := 0; i < keys; i++ {
		if err := db.Set(key(i), []byte("v0")); err != nil {
			t.Fatal(err)
		}
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // writer: keeps rewriting every key
		defer wg.Done()
		for round := 1; ; round++ {
			select {
			case <-stop:
				return
			default:
			}
			for i := 0; i < keys; i++ {
				if err := db.Set(key(i), []byte(fmt.Sprintf("v%d", round))); err != nil {
					return
				}
			}
		}
	}()

	var readers sync.WaitGroup
	errs := make(chan error, 4)
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for iter := 0; iter < 40; iter++ {
				err := db.View(func(tx *Tx) error {
					first := make([]string, keys)
					for i := 0; i < keys; i++ {
						v, ok, err := tx.Get(key(i))
						if err != nil {
							return err
						}
						if !ok {
							return fmt.Errorf("key %d missing from the snapshot", i)
						}
						first[i] = string(v)
					}
					time.Sleep(time.Millisecond)
					for i := 0; i < keys; i++ {
						v, ok, err := tx.Get(key(i))
						if err != nil {
							return err
						}
						if !ok {
							return fmt.Errorf("key %d vanished mid-read", i)
						}
						if string(v) != first[i] {
							return fmt.Errorf("key %d changed inside one snapshot: %q then %q", i, first[i], v)
						}
					}
					return nil
				})
				if err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	readers.Wait()
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if _, err := db.Verify(); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

// A reader that stays open for a long time must keep seeing its own version,
// and the store must stay sound after it closes.
func TestLongLivedReader(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 200; i++ {
		if err := db.Set([]byte(fmt.Sprintf("k-%04d", i)), []byte("old")); err != nil {
			t.Fatal(err)
		}
	}

	err = db.View(func(tx *Tx) error {
		root := tx.Root()
		for round := 0; round < 300; round++ {
			if err := db.Set([]byte(fmt.Sprintf("k-%04d", round%200)), []byte(fmt.Sprintf("new-%d", round))); err != nil {
				return err
			}
			if round%100 == 0 {
				for i := 0; i < 200; i++ {
					v, ok, err := tx.Get([]byte(fmt.Sprintf("k-%04d", i)))
					if err != nil || !ok || string(v) != "old" {
						return fmt.Errorf("round %d: snapshot at root %d lost key %d: %q %v %v", round, root, i, v, ok, err)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Verify(); err != nil {
		t.Fatalf("verify after the reader closed: %v", err)
	}
	// With no readers left, reuse must resume and the file must stop growing.
	before := db.Stats().Pages
	for i := 0; i < 500; i++ {
		if err := db.Set([]byte(fmt.Sprintf("k-%04d", i%200)), []byte("after")); err != nil {
			t.Fatal(err)
		}
	}
	after := db.Stats().Pages
	if after > before*2+8 {
		t.Fatalf("pages went from %d to %d after the readers drained", before, after)
	}
}

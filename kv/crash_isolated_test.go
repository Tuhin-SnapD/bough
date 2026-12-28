package kv

import (
	"fmt"
	"path/filepath"
	"testing"
)

func TestCrashPointsOnScratchStoreDoNotAffectAnotherStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "real.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	done := make(chan error, 1)
	go func() {
		_, err := SimulateCrashPoints()
		done <- err
	}()
	for i := 0; i < 200; i++ {
		if err := db.Set([]byte(fmt.Sprintf("key-%03d", i)), []byte("value")); err != nil {
			t.Fatalf("real store commit failed while crash lab ran: %v", err)
		}
	}
	if err := <-done; err != nil {
		t.Fatalf("SimulateCrashPoints: %v", err)
	}
	if _, err := db.Verify(); err != nil {
		t.Fatalf("real store is not sound after concurrent crash lab: %v", err)
	}
}

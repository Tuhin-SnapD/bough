package kv

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"
)

func TestSetGetDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ref := map[string]string{}
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 4000; i++ {
		k := fmt.Sprintf("key-%05d", rng.Intn(600))
		switch rng.Intn(4) {
		case 0, 1:
			v := fmt.Sprintf("value-%d", i)
			if err := db.Set([]byte(k), []byte(v)); err != nil {
				t.Fatalf("set %s: %v", k, err)
			}
			ref[k] = v
		case 2:
			deleted, err := db.Del([]byte(k))
			if err != nil {
				t.Fatalf("del %s: %v", k, err)
			}
			_, want := ref[k]
			if deleted != want {
				t.Fatalf("del %s reported %v, key present was %v", k, deleted, want)
			}
			delete(ref, k)
		case 3:
			v, ok, err := db.Get([]byte(k))
			if err != nil {
				t.Fatalf("get %s: %v", k, err)
			}
			want, wantOK := ref[k]
			if ok != wantOK || (ok && string(v) != want) {
				t.Fatalf("get %s = %q,%v want %q,%v", k, v, ok, want, wantOK)
			}
		}
		if i%500 == 0 {
			if _, err := db.Verify(); err != nil {
				t.Fatalf("verify after %d ops: %v", i, err)
			}
		}
	}

	n, err := db.Verify()
	if err != nil {
		t.Fatal(err)
	}
	if n != len(ref) {
		t.Fatalf("tree holds %d keys, reference has %d", n, len(ref))
	}
	for k, want := range ref {
		v, ok, err := db.Get([]byte(k))
		if err != nil || !ok || string(v) != want {
			t.Fatalf("after the run: get %s = %q,%v,%v want %q", k, v, ok, err, want)
		}
	}
}

func TestReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const n = 2000
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("k-%06d", i)
		v := fmt.Sprintf("v-%06d", i)
		if err := db.Set([]byte(k), []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, err := db.Verify()
	if err != nil {
		t.Fatal(err)
	}
	if got != n {
		t.Fatalf("reopened tree holds %d keys, want %d", got, n)
	}
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("k-%06d", i)
		v, ok, err := db.Get([]byte(k))
		if err != nil || !ok {
			t.Fatalf("get %s after reopen: %v %v", k, ok, err)
		}
		if want := fmt.Sprintf("v-%06d", i); string(v) != want {
			t.Fatalf("get %s = %q, want %q", k, v, want)
		}
	}
}

func TestEmptyValueAndBigEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Set([]byte("empty"), nil); err != nil {
		t.Fatalf("setting an empty value: %v", err)
	}
	if v, ok, err := db.Get([]byte("empty")); err != nil || !ok || len(v) != 0 {
		t.Fatalf("empty value round trip: %q %v %v", v, ok, err)
	}
	if err := db.Set([]byte("big"), make([]byte, pageSize)); err == nil {
		t.Fatal("a value larger than a page was accepted")
	}
	if err := db.Set(nil, []byte("x")); err == nil {
		t.Fatal("an empty key was accepted")
	}
}

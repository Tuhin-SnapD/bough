package kv

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCorruptLengthFieldsReturnCorruptError(t *testing.T) {
	cases := []struct {
		name string
		role string
		off  int
		val  []byte
	}{
		{"leaf key length", "leaf", headSize, []byte{0xff, 0xff}},
		{"leaf value length", "leaf", headSize + 2, []byte{0xff, 0xff, 0xff, 0xff}},
		{"internal key length", "internal", headSize + 8, []byte{0xff, 0xff}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store.db")
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 1000; i++ {
				if err := db.Set([]byte(fmt.Sprintf("key-%06d", i)), []byte("value")); err != nil {
					t.Fatal(err)
				}
			}
			info, err := db.Inspect()
			if err != nil {
				t.Fatal(err)
			}
			var pageID uint64
			for _, pi := range info.PageMap {
				if pi.Role == tt.role {
					pageID = pi.ID
					break
				}
			}
			if pageID == 0 {
				t.Fatalf("no %s page found", tt.role)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_RDWR, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt(tt.val, int64(pageID)*pageSize+int64(tt.off)); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			_, err = db.Verify()
			var corrupt *CorruptError
			if !errors.As(err, &corrupt) {
				t.Fatalf("Verify error = %v, want CorruptError", err)
			}
			if _, err := db.ReadPage(pageID, false); !errors.As(err, &corrupt) {
				t.Fatalf("ReadPage error = %v, want CorruptError", err)
			}
		})
	}
}

func TestNodeOffsetOverflowReturnsCorruptError(t *testing.T) {
	var n node = make([]byte, pageSize)
	n[0] = bnLeaf
	binary.LittleEndian.PutUint16(n[1:3], 0xffff)
	err := validateNodeAt(7, n)
	var corrupt *CorruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("validateNodeAt error = %v, want CorruptError", err)
	}
}

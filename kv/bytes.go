package kv

import "bytes"

func less(a, b []byte) bool { return bytes.Compare(a, b) < 0 }

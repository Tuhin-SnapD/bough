package kv

import "fmt"

// CorruptError reports that the file on disk does not obey the format. It is
// what a torn or truncated file surfaces as, rather than a panic.
type CorruptError struct{ msg string }

func (e *CorruptError) Error() string { return "kv: corrupt file: " + e.msg }

func errCorrupt(format string, args ...any) error {
	return &CorruptError{msg: fmt.Sprintf(format, args...)}
}

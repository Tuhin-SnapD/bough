package kv

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The crash test runs the store in a child process and kills that process with
// SIGKILL while it is writing. SIGKILL cannot be caught, so the child gets no
// chance to flush, close or clean up: whatever is on disk at that instant is
// what a real power loss would leave.
//
// The child appends the index of every key to an ack file *after* Set returns,
// and Set returns only after fsync. So the ack file is the set of writes the
// store promised were durable. The parent then reopens the file and checks that
// every acknowledged write is there, that the tree is structurally sound, and
// that the store still accepts writes.

func TestMain(m *testing.M) {
	if dir := os.Getenv("KV_CRASH_WORKER"); dir != "" {
		if err := runWorker(dir); err != nil {
			fmt.Fprintln(os.Stderr, "crash worker:", err)
			os.Exit(3)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func crashKey(i int) []byte { return []byte(fmt.Sprintf("key-%08d", i)) }

func crashVal(i int) []byte {
	return []byte(fmt.Sprintf("value-%08d-%s", i, strings.Repeat("x", i%40)))
}

// runWorker writes keys as fast as it can, acking each one after its commit.
// It is meant to be killed, so it never stops on its own.
func runWorker(dir string) error {
	db, err := Open(filepath.Join(dir, "kv.db"))
	if err != nil {
		return err
	}
	ackPath := filepath.Join(dir, "ack.log")
	next := 0
	if b, err := os.ReadFile(ackPath); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			next = len(strings.Split(s, "\n"))
		}
	}
	ack, err := os.OpenFile(ackPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	for i := next; ; i++ {
		if err := db.Set(crashKey(i), crashVal(i)); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(ack, "%d\n", i); err != nil {
			return err
		}
		if err := ack.Sync(); err != nil {
			return err
		}
	}
}

func readAck(t *testing.T, path string) []int {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("reading the ack file: %v", err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	out := make([]int, len(lines))
	for i, line := range lines {
		n, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			t.Fatalf("ack line %d (%q) is not an index: %v", i, line, err)
		}
		if n != i {
			t.Fatalf("ack line %d says %d, want %d", i, n, i)
		}
		out[i] = n
	}
	return out
}

func TestCrashRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("crash test skipped in -short mode")
	}
	iterations := 20
	if s := os.Getenv("KV_CRASH_ITERATIONS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("KV_CRASH_ITERATIONS=%q: %v", s, err)
		}
		iterations = n
	}

	dir := t.TempDir()
	ackPath := filepath.Join(dir, "ack.log")
	rng := rand.New(rand.NewSource(20261225))
	start := time.Now()
	lastAcked := 0

	for i := 0; i < iterations; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=TestNoSuchTestRunsInTheWorker")
		cmd.Env = append(os.Environ(), "KV_CRASH_WORKER="+dir)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatalf("starting the worker: %v", err)
		}
		time.Sleep(time.Duration(20+rng.Intn(130)) * time.Millisecond)
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("killing the worker: %v", err)
		}
		_ = cmd.Wait()

		db, err := Open(filepath.Join(dir, "kv.db"))
		if err != nil {
			t.Fatalf("iteration %d: reopening after SIGKILL: %v\nworker output:\n%s", i, err, out.String())
		}
		acked := readAck(t, ackPath)
		for _, idx := range acked {
			v, ok, err := db.Get(crashKey(idx))
			if err != nil {
				t.Fatalf("iteration %d: get of acknowledged key %d: %v", i, idx, err)
			}
			if !ok {
				t.Fatalf("iteration %d: acknowledged key %d is gone after the kill", i, idx)
			}
			if want := crashVal(idx); !bytes.Equal(v, want) {
				t.Fatalf("iteration %d: key %d = %q, want %q", i, idx, v, want)
			}
		}
		keys, err := db.Verify()
		if err != nil {
			t.Fatalf("iteration %d: tree is not sound after the kill: %v", i, err)
		}
		// The worker can land one extra unacknowledged write between its last
		// ack and the kill; anything else means a write was lost or duplicated.
		if keys < len(acked) || keys > len(acked)+1 {
			t.Fatalf("iteration %d: tree holds %d keys, %d were acknowledged", i, keys, len(acked))
		}
		if len(acked) < lastAcked {
			t.Fatalf("iteration %d: ack log went backwards, %d then %d", i, lastAcked, len(acked))
		}
		lastAcked = len(acked)
		if err := db.Close(); err != nil {
			t.Fatalf("iteration %d: closing: %v", i, err)
		}
	}

	if lastAcked == 0 {
		t.Fatal("no key was ever acknowledged, the worker never got to write")
	}

	// The file must still be a working store after all of that.
	db, err := Open(filepath.Join(dir, "kv.db"))
	if err != nil {
		t.Fatalf("reopening after the loop: %v", err)
	}
	defer db.Close()
	for i := 0; i < 200; i++ {
		idx := lastAcked + i
		if err := db.Set(crashKey(idx), crashVal(idx)); err != nil {
			t.Fatalf("writing key %d after the crash loop: %v", idx, err)
		}
	}
	keys, err := db.Verify()
	if err != nil {
		t.Fatalf("tree is not sound after the final writes: %v", err)
	}
	if want := lastAcked + 200; keys != want {
		t.Fatalf("after the final writes the tree holds %d keys, want %d", keys, want)
	}
	t.Logf("%d SIGKILLs, %d acknowledged writes survived, %d keys in the tree, %s",
		iterations, lastAcked, keys, time.Since(start).Round(time.Millisecond))
}

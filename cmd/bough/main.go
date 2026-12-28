// Command bough is a small command line front end for the store, plus the
// crash demo: it kills its own writer with SIGKILL in a loop and then checks
// that every write the store acknowledged is still there.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/Tuhin-SnapD/bough/kv"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	db := flag.NewFlagSet("bough", flag.ExitOnError)
	path := db.String("db", "durable.db", "path of the store file")
	args := os.Args[2:]
	switch os.Args[1] {
	case "set":
		if err := db.Parse(args); err != nil || db.NArg() != 2 {
			fmt.Fprintln(os.Stderr, "usage: bough set -db FILE KEY VALUE")
			os.Exit(2)
		}
		store, err := kv.Open(*path)
		check(err)
		check(store.Set([]byte(db.Arg(0)), []byte(db.Arg(1))))
		check(store.Close())
		fmt.Printf("set %s\n", db.Arg(0))
	case "get":
		if err := db.Parse(args); err != nil || db.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: bough get -db FILE KEY")
			os.Exit(2)
		}
		store, err := kv.Open(*path)
		check(err)
		v, ok, err := store.Get([]byte(db.Arg(0)))
		check(err)
		check(store.Close())
		if !ok {
			fmt.Fprintln(os.Stderr, "not found")
			os.Exit(1)
		}
		os.Stdout.Write(v)
		fmt.Println()
	case "del":
		if err := db.Parse(args); err != nil || db.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: bough del -db FILE KEY")
			os.Exit(2)
		}
		store, err := kv.Open(*path)
		check(err)
		deleted, err := store.Del([]byte(db.Arg(0)))
		check(err)
		check(store.Close())
		fmt.Printf("deleted: %v\n", deleted)
	case "keys":
		if err := db.Parse(args); err != nil {
			os.Exit(2)
		}
		store, err := kv.Open(*path)
		check(err)
		defer store.Close()
		n := 0
		check(store.View(func(tx *kv.Tx) error {
			return tx.Ascend(func(k, v []byte) bool {
				fmt.Printf("%s\t%s\n", k, v)
				n++
				return true
			})
		}))
		fmt.Fprintf(os.Stderr, "%d keys\n", n)
	case "stats":
		if err := db.Parse(args); err != nil {
			os.Exit(2)
		}
		store, err := kv.Open(*path)
		check(err)
		defer store.Close()
		st := store.Stats()
		keys, err := store.Verify()
		check(err)
		fmt.Printf("keys          %d\npages         %d\nreusable      %d\npending       %d\nlist pages    %d\n",
			keys, st.Pages, st.FreePages, st.PendingPages, st.ChainPages)
	case "verify":
		if err := db.Parse(args); err != nil {
			os.Exit(2)
		}
		store, err := kv.Open(*path)
		check(err)
		defer store.Close()
		keys, err := store.Verify()
		check(err)
		fmt.Printf("ok: %d keys, %d pages\n", keys, store.Stats().Pages)
	case "crash":
		n := db.Int("n", 20, "how many times to kill the writer")
		force := db.Bool("force", false, "allow replacing an existing store")
		if err := db.Parse(args); err != nil {
			os.Exit(2)
		}
		check(crashDemo(*path, *n, *force))
	case "ui":
		addr := db.String("addr", "127.0.0.1:8080", "listen address for the web UI")
		openBrowser := db.Bool("open", false, "open the UI in the default browser")
		if err := db.Parse(args); err != nil {
			os.Exit(2)
		}
		check(runUI(*path, *addr, *openBrowser))
	case "crash-worker":
		ack := db.String("ack", "", "ack file the worker appends to")
		if err := db.Parse(args); err != nil || *ack == "" {
			os.Exit(2)
		}
		check(worker(*path, *ack))
	default:
		usage()
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: bough <command> [-db FILE] [args]

  set KEY VALUE   store a value and wait for it to be durable
  get KEY         print a value
  del KEY         delete a key
  keys            print every key in order
  stats           print page and key counts
  verify          check every structural invariant
  crash -n N [-force]
                  kill the writer with SIGKILL N times and check nothing acknowledged was lost;
                  refuses to replace an existing store with more than two pages unless -force
  ui -addr ADDR   launch the interactive web UI to inspect and operate the store

`)
	os.Exit(2)
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func crashKey(i int) []byte { return []byte(fmt.Sprintf("key-%08d", i)) }

func crashVal(i int) []byte {
	return []byte(fmt.Sprintf("value-%08d-%s", i, strings.Repeat("x", i%40)))
}

// worker writes until it is killed, acking each key only after Set returns.
func worker(path, ackPath string) error {
	store, err := kv.Open(path)
	if err != nil {
		return err
	}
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
		if err := store.Set(crashKey(i), crashVal(i)); err != nil {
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

func crashDemo(path string, iterations int, force bool) error {
	if info, err := os.Stat(path); err == nil {
		pageSize := int64(kv.PageSizeBytes)
		pages := (info.Size() + pageSize - 1) / pageSize
		if pages > 2 && !force {
			return fmt.Errorf("%s contains an existing store (%d pages); crash would delete it "+
				"and replace it with a demo store; use -force to allow this", path, pages)
		}
	}
	ackPath := path + ".ack"
	_ = os.Remove(path)
	_ = os.Remove(ackPath)
	defer os.Remove(ackPath)

	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	self, err := os.Executable()
	if err != nil {
		return err
	}
	start := time.Now()
	acked := 0
	for i := 0; i < iterations; i++ {
		cmd := exec.Command(self, "crash-worker", "-db", path, "-ack", ackPath)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Start(); err != nil {
			return err
		}
		time.Sleep(time.Duration(20+rng.Intn(130)) * time.Millisecond)
		if err := cmd.Process.Kill(); err != nil {
			return err
		}
		_ = cmd.Wait()

		store, err := kv.Open(path)
		if err != nil {
			return fmt.Errorf("iteration %d: reopening after SIGKILL: %w", i+1, err)
		}
		indexes, err := readAck(ackPath)
		if err != nil {
			store.Close()
			return err
		}
		for _, idx := range indexes {
			v, ok, err := store.Get(crashKey(idx))
			if err != nil {
				store.Close()
				return fmt.Errorf("iteration %d: key %d: %w", i+1, idx, err)
			}
			if !ok {
				store.Close()
				return fmt.Errorf("iteration %d: acknowledged key %d is gone", i+1, idx)
			}
			if !bytes.Equal(v, crashVal(idx)) {
				store.Close()
				return fmt.Errorf("iteration %d: key %d has the wrong value", i+1, idx)
			}
		}
		keys, err := store.Verify()
		store.Close()
		if err != nil {
			return fmt.Errorf("iteration %d: tree is not sound: %w", i+1, err)
		}
		if keys < len(indexes) || keys > len(indexes)+1 {
			return fmt.Errorf("iteration %d: %d keys, %d acknowledged", i+1, keys, len(indexes))
		}
		acked = len(indexes)
		fmt.Printf("kill %2d: %d keys acknowledged, %d in the tree, file sound\n", i+1, len(indexes), keys)
	}
	fmt.Printf("\n%d SIGKILLs, %d acknowledged writes survived, %s\n", iterations, acked, time.Since(start).Round(time.Millisecond))
	return nil
}

func readAck(path string) ([]int, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil, nil
	}
	lines := strings.Split(s, "\n")
	out := make([]int, len(lines))
	for i, line := range lines {
		n, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			return nil, fmt.Errorf("ack line %d is not an index: %w", i, err)
		}
		out[i] = n
	}
	return out, nil
}

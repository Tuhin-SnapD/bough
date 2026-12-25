# durable-kv

An embedded key-value store in Go, on one file, built to survive `kill -9`.

A copy-on-write B+tree, two meta pages, a two-phase commit, a free list that
reuses pages without breaking the version a crash falls back to, and snapshot
readers that keep seeing their own version while writers commit. No
dependencies outside the standard library: 1,300 lines of library, 630 of
tests, 260 of command line.

The point of the repo is the evidence: every durability claim below comes from a
run you can repeat in a few seconds.

## The evidence

```
$ go test ./kv/ -v
=== RUN   TestCrashRecovery
    crash_test.go:194: 20 SIGKILLs, 10477 acknowledged writes survived, 10677 keys in the tree, 2.459s
--- PASS: TestCrashRecovery (2.46s)
=== RUN   TestCrashAtEveryCommitPoint
--- PASS: TestCrashAtEveryCommitPoint (0.03s)
=== RUN   TestSetGetDelete
--- PASS: TestSetGetDelete (0.18s)
=== RUN   TestReopen
--- PASS: TestReopen (0.18s)
=== RUN   TestEmptyValueAndBigEntry
--- PASS: TestEmptyValueAndBigEntry (0.00s)
=== RUN   TestSnapshotDoesNotMove
--- PASS: TestSnapshotDoesNotMove (0.22s)
=== RUN   TestLongLivedReader
--- PASS: TestLongLivedReader (0.13s)
=== RUN   TestFileSizeBounded
    space_test.go:60: 3000 keys, 10 rewrites: file 167936 -> 167936 bytes, pages 41 -> 41, reusable pages 2, pending 4, list pages 2
--- PASS: TestFileSizeBounded (3.07s)
PASS
ok  	github.com/Tuhin-SnapD/durable-kv/kv	6.277s
```

Read those three lines as three separate claims:

- **No acknowledged write is lost.** 20 SIGKILLs landed in the middle of the
  commit path while a writer was hammering the store. Afterwards every one of
  10,477 writes whose `Set` had returned was still there, with the right value,
  and the tree passed every structural check.
- **Every point in the commit path is covered, not just the ones a random kill
  hits.** `TestCrashAtEveryCommitPoint` stops the commit before the first page
  write, after each page write, after the data fsync, after the meta write and
  after the meta fsync, and reopens the file at each of those points.
- **Space is reused.** 3,000 keys in 41 pages (164 KB), and ten full rewrites of
  every key leave the file byte-for-byte the same size. Without the free list
  the same run grew to 136 MB.

There is also a demo you can run without reading any code:

```
$ go run ./cmd/durable-kv crash -db /tmp/demo.db -n 12
kill  1: 174 keys acknowledged, 174 in the tree, file sound
kill  2: 818 keys acknowledged, 818 in the tree, file sound
...
kill 12: 6120 keys acknowledged, 6120 in the tree, file sound

12 SIGKILLs, 6120 acknowledged writes survived, 1.171s
```

It forks its own writer, kills it with SIGKILL at a random moment, then reopens
the file and checks every key the writer had been told was durable. The "818
acknowledged, 818 in the tree" pairs are the point: the store never promises a
write it did not keep, and it never loses one it did.

## Use it

```go
db, err := kv.Open("data.db")
defer db.Close()

err = db.Set([]byte("user:1"), []byte("tuhin"))   // returns after fsync

v, ok, err := db.Get([]byte("user:1"))            // newest committed version

err = db.View(func(tx *kv.Tx) error {             // consistent snapshot
	return tx.Ascend(func(k, v []byte) bool {
		fmt.Printf("%s = %s\n", k, v)
		return true
	})
})
```

```
go run ./cmd/durable-kv set -db /tmp/x.db hello world
go run ./cmd/durable-kv get -db /tmp/x.db hello
go run ./cmd/durable-kv verify -db /tmp/x.db
```

## How it works

**Pages.** The file is an array of 4 KB pages. Page 0 and page 1 are meta pages.
Everything else is a B+tree node or a free-list page.

**Copy on write.** A write never touches a page the current version can reach.
It builds new nodes along the path from the root to the changed leaf, splits
them if they overflow, and leaves every other page alone. The old version stays
intact and readable until the new one is committed.

**Two meta pages.** A commit writes the new root, page count and free-list heads
into the meta slot it did not use last time, with a CRC-32 over the fields. A
torn meta write fails its checksum, and `Open` falls back to the other slot,
which is the previous version.

**Two-phase commit.** Pages first, then `fsync`, then the meta page, then
`fsync` again. The second fsync is what makes the order real: without it the
meta page can reach the disk before the nodes it points at.

**Free list, two generations.** A page freed by commit N is still reachable from
the meta page before it, which is exactly the page a crash falls back to. So
freed pages go on a pending list and only become allocatable one commit later.
Pages on the reusable list are ones no committed version can reach, so
overwriting one cannot damage a version anything can still read. The list itself
lives in chained pages, and those pages are paid for out of the reusable list, so
a healthy store does not grow just to describe its free space.

**Snapshot readers.** `View` pins the committed root and page count, then reads
pages straight from the file with no lock. Because a writer only ever writes
pages outside every committed version, a reader's pages cannot change under it.
While a reader holds a snapshot the writer stops reusing pages and appends
instead, so a long-lived reader costs file growth, not correctness.

**What is not checked at runtime.** There are no per-page checksums. They would
catch a failing disk, which is not the failure this store is built for: a page is
written and fsynced before any meta page can point at it, and a committed page is
never rewritten, so a torn write can only ever damage a version that was never
acknowledged. The meta page does carry a checksum, because that page is written
in place and a torn one has to be detectable.

## What it does not do

- One writer at a time. Writes take a mutex; readers do not.
- No write transactions. `Set` and `Del` each commit on their own, so there is no
  atomic multi-key update yet.
- Delete unlinks a node that empties out, but does not merge underfull siblings,
  so a store that has had a lot of deletes can sit below full occupancy.
- No range queries in the API beyond a full `Ascend` walk.
- Keys and values must fit in one page, with no overflow pages.
- No compression, no checksums per page, no repair tool.

The open issues list the ones worth doing next.

## Where this comes from

The free half of [Build Your Own Database From Scratch in Go](https://build-your-own.org/database/)
by James Smith: a B+tree, crash recovery, an append-only KV store, and the free
list. The paid half of that book (tables, transactions, SQL) is not here and
nothing in this repo pretends to be it. The code is written from the ideas in
those chapters, with the crash tests, the snapshot readers and the free-list
generation rule as additions.

## Licence

MIT. See [LICENSE](LICENSE).

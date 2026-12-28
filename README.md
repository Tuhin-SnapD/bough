<div align="center">

# bough

**A crash-safe, single-file embedded key-value store in pure Go — complete with a live 4 KB storage & B+tree explorer UI.**

[![Go Version](https://img.shields.io/badge/go-1.21%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![Dependencies](https://img.shields.io/badge/dependencies-stdlib_only-22c55e?style=flat-square)](go.mod)
[![CI](https://github.com/Tuhin-SnapD/bough/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Tuhin-SnapD/bough/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-38bdf8?style=flat-square)](LICENSE)

<br />

<img src="docs/cli-demo.gif" alt="bough set, get, keys and stats in a terminal" width="100%" />

<img src="docs/ui-storage.png" alt="bough Storage & Page Map Web UI showing active/fallback meta pages, two-phase commit pipeline, and two-generation free list" width="100%" />

<p><sub>Live Storage &amp; Page Map explorer backed directly by the real <code>kv</code> engine — inspecting active/fallback meta slots, CRC-32 checksums, the two-phase commit path, and the two-generation free list.</sub></p>

</div>

---

## Overview

**bough** is a zero-dependency embedded key-value store built on a single file of 4 KB pages, engineered to survive `kill -9` at any point in its commit path without losing an acknowledged write.

It pairs a compact, readable storage engine (`kv/`) with a CLI and an **embedded web UI** (`bough ui`) that renders the real file contents — meta pages, B+tree structure, lookup traces, free-list quarantine, MVCC snapshots, crash-recovery simulations, and reuse benchmarks — with zero npm tooling, zero CDNs, and zero external Go packages.

| Capability | Implementation |
| --- | --- |
| **Crash-safe writes** | Copy-on-write B+tree + dual meta pages (`seq % 2`) + IEEE CRC-32 |
| **Strict commit ordering** | Two-phase commit: write pages → `fsync` → write meta → `fsync` |
| **Bounded file size** | Two-generation free list (`pending` quarantine → `reusable` → chained `bnFree` pages) |
| **Consistent reads** | Lock-free MVCC snapshots via `db.View`; active readers automatically pause page reuse |
| **Self-verification** | `db.Verify()` validates depth, ordering, bounds, duplicates, and tree/freelist disjointness |
| **Visual debugger** | Embedded web UI (`embed.FS`) with live hex dumps, B+tree SVG tracer, MVCC lab & Crash Lab |
| **Dependencies** | Go standard library only |

---

## Quick Start

### Build from source

```bash
git clone https://github.com/Tuhin-SnapD/bough.git
cd bough
go build -o bough ./cmd/bough
```

*(On Windows PowerShell, use `go build -o bough.exe ./cmd/bough` and invoke `.\bough.exe`.)*

### Launch the Web UI

```bash
./bough ui -db data.db -addr 127.0.0.1:8088 -open
```

Click **Seed 60** in the top bar to populate sample data, trigger splits, and immediately inspect both meta pages, the two-generation free list, the B+tree, and the physical 4 KB page map.

### CLI Commands

| Command | Description |
| --- | --- |
| `bough set -db FILE KEY VALUE` | Store a key/value pair and return only after `fsync` |
| `bough get -db FILE KEY` | Read and print the latest committed value (exit `1` if missing) |
| `bough del -db FILE KEY` | Delete a key and report whether it existed |
| `bough keys -db FILE` | Stream every key/value pair in ascending order (`Tx.Ascend`) |
| `bough stats -db FILE` | Print key, page, reusable, pending, and chain-page counts |
| `bough verify -db FILE` | Walk the tree and free lists to verify every structural invariant |
| `bough crash -db FILE -n 20` | Fork a writer, `SIGKILL` it `N` times mid-write, and verify all acked keys |
| `bough ui -db FILE -addr ADDR [-open]` | Serve the embedded interactive storage explorer UI |

### Go Library API

```go
package main

import (
	"fmt"
	"log"

	"github.com/Tuhin-SnapD/bough/kv"
)

func main() {
	db, err := kv.Open("data.db")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	// Durable write: returns only after data fsync + meta flip + meta fsync.
	if err := db.Set([]byte("user:1"), []byte("tuhin")); err != nil {
		log.Fatal(err)
	}

	// Point lookup against the latest committed version.
	val, ok, err := db.Get([]byte("user:1"))
	if err != nil {
		log.Fatal(err)
	}
	if ok {
		fmt.Printf("user:1 = %s\n", val)
	}

	// Consistent, lock-free snapshot view (readers never block writers).
	err = db.View(func(tx *kv.Tx) error {
		return tx.Ascend(func(k, v []byte) bool {
			fmt.Printf("%s = %s\n", k, v)
			return true
		})
	})
	if err != nil {
		log.Fatal(err)
	}
}
```

---

## Interactive Web UI

Every panel in the web UI reads from and mutates the real `kv.DB` file — no mocks or precomputed demos.

<div align="center">
  <img src="docs/ui-tree.png" alt="bough KV Console & Live B+Tree Structure showing traced lookup path from internal root page #12 to leaf page #5" width="100%" />
  <p><sub>KV Console &amp; B+Tree tab with a traced <code>Get</code> lookup highlighting the exact root-to-leaf path (<code>#12 → #5</code>) and per-page byte occupancy.</sub></p>
</div>

| Tab | What it shows &amp; lets you do |
| --- | --- |
| **Storage &amp; Page Map** | Dual Meta Page cards (Slot A &amp; B with magic, `seq`, `root`, `npages`, free-list heads, and CRC-32 validation), 2PC pipeline, `Pending → Reusable → Chain` free-list flow, and an interactive 4 KB Page Map with **All Roles**, **Active Tree**, **Fallback Tree**, and **Last Commit Diff** overlays. |
| **KV Console &amp; B+Tree** | Full CRUD (`Set`, `Get &amp; Trace`, `Delete`, `Seed N`, `Rewrite N`), live byte-limit meters (`1024 B` key / `2048 B` val / `2039 B` entry), prefix-filtered `Tx.Ascend` table, and a zoomable SVG B+tree with lookup-path glow and click-to-inspect nodes. |
| **MVCC Snapshots** | Pin real live `*kv.Tx` snapshot goroutines via `db.View`, write mutations while pinned, watch the writer automatically pause page reuse and append instead, diff **Snapshot vs Live** key-by-key, and release to resume reuse. |
| **Crash Lab** | Three live proofs on scratch databases: (1) streaming real `SIGKILL` loop via `crash-worker`, (2) **Torn Meta Fallback** corrupting a single byte in `CRC-32`, `magic`, `seq`, or `root`, and (3) deterministic **Commit-Point Sweep** stopping at every point inside `commit()`. |
| **Reuse Benchmark** | Streams bulk insert + full rewrite rounds and charts actual file size (with free-list reuse) against estimated append-only growth. |
| **Commit Log** | Session history of every commit with slot flips, root transitions, reused/appended pages, pending/promoted counts, file-size delta, and `fsync` latency. |
| **Page Inspector Drawer** | Slide-over inspector triggered by clicking any page ID anywhere in the UI: decoded headers/cells/separators/free-list IDs, occupancy bar, reachability badges, and hex dump (compact used slice or full 4,096 bytes). |

---

## Durability Evidence

Every durability claim is backed by repeatable tests in [`kv/`](kv/) and the CLI demo:

```text
$ go test ./kv/ -v
=== RUN   TestCrashRecovery
    crash_test.go:194: 20 SIGKILLs, 1420 acknowledged writes survived, 1620 keys in the tree, 2.652s
--- PASS: TestCrashRecovery (2.65s)
=== RUN   TestCrashAtEveryCommitPoint
--- PASS: TestCrashAtEveryCommitPoint (0.55s)
=== RUN   TestSetGetDelete
--- PASS: TestSetGetDelete (2.01s)
=== RUN   TestReopen
--- PASS: TestReopen (1.63s)
=== RUN   TestEmptyValueAndBigEntry
--- PASS: TestEmptyValueAndBigEntry (0.00s)
=== RUN   TestSnapshotDoesNotMove
--- PASS: TestSnapshotDoesNotMove (1.46s)
=== RUN   TestLongLivedReader
--- PASS: TestLongLivedReader (0.78s)
=== RUN   TestFileSizeBounded
    space_test.go:60: 3000 keys, 10 rewrites: file 167936 -> 167936 bytes, pages 41 -> 41, reusable pages 2, pending 4, list pages 2
--- PASS: TestFileSizeBounded (32.08s)
PASS
ok  	github.com/Tuhin-SnapD/bough/kv	41.723s
```

- **No acknowledged write is lost.** Under random `SIGKILL`s (CI runs 60 iterations with `KV_CRASH_ITERATIONS=60`), every key whose `Set` returned is recovered with the exact value and passes `db.Verify()`.
- **Every commit point is tested deterministically.** `TestCrashAtEveryCommitPoint` panics at commit start, after each page write, after data `fsync`, after meta write, and after meta `fsync`, reopening and verifying at each point.
- **File size stays bounded.** Rewriting 3,000 keys 10 times keeps the file byte-for-byte identical (`167,936 → 167,936` bytes, `41 → 41` pages).

Run the standalone CLI crash demo anytime:

```bash
$ ./bough crash -db /tmp/demo.db -n 12
kill  1: 63 keys acknowledged, 63 in the tree, file sound
kill  2: 106 keys acknowledged, 106 in the tree, file sound
...
kill 12: 534 keys acknowledged, 535 in the tree, file sound

12 SIGKILLs, 534 acknowledged writes survived, 1.448s
```

*(A tree count one higher than acknowledged simply means the worker completed `Set` and was killed before flushing the ack file line — the store never promises a write it did not keep, and never loses one it did.)*

---

## Architecture & On-Disk Format

```mermaid
flowchart LR
    W["1. Write CoW Pages\n(leaves, internals, bnFree chains)"] --> S1["2. fsync(data)\n(pages durable on disk)"]
    S1 --> M["3. Write Meta Slot (seq % 2)\n(page 0 or 1 + IEEE CRC-32)"]
    M --> S2["4. fsync(meta)\n(commit acknowledged)"]
    S2 -. "next commit promotes" .-> FL["Pending List\n(quarantined 1 commit)\n→ Reusable List"]
```

The entire database lives in one file of contiguous **4,096-byte pages**:

| Page Type | Byte Layout (Little-Endian) |
| --- | --- |
| **Meta Page** (Pages `0` &amp; `1`) | `0–3`: magic `"KVD1"` · `4–11`: `seq` · `12–19`: `root` (`0` = empty) · `20–27`: `npages` · `28–35`: `freeHead` · `36–43`: `pendingHead` · `44–47`: IEEE CRC-32 over bytes `0–43` |
| **Leaf Node** (`type = 1`) | `0`: `1` · `1–2`: `nkeys` · packed entries: `uint16 keyLen`, `uint32 valLen`, `key`, `val` |
| **Internal Node** (`type = 2`) | `0`: `2` · `1–2`: `nkeys` · packed entries: `uint64 pageID`, `uint16 keyLen`, smallest `key` in child |
| **Free-List Chain** (`type = 3`) | `0`: `3` · `1–8`: `next` page ID · `9–10`: `count` · `11+`: up to `510` × `uint64` page IDs |

### Why two generations on the free list?
A page freed by commit `N` is still reachable from meta page `N-1` — the exact version `Open` falls back to if commit `N` is interrupted. Freed pages (including the previous free-list chain pages) therefore sit on the **pending** list for one commit and only move to the **reusable** list after commit `N` is durable. Chain pages are allocated from the reusable list whenever possible so tracking free space does not cause steady-state file growth.

### Why snapshot readers never see torn writes
`View` pins the committed `{root, npages}` snapshot and reads straight from the file without acquiring the writer mutex. While any reader holds a live snapshot (`snapCount > 0`), `newPage()` refuses to pop from the reusable list and appends new pages instead. Long-lived readers trade temporary file growth for correctness — never blocking writers and never seeing mutated pages.

### Entry limits
Because keys and values must fit inside a single 4 KB page without overflow pages:
- Max key size: **1,024 bytes** (`pageSize / 4`)
- Max value size: **2,048 bytes** (`pageSize / 2`)
- Max combined entry payload (`key + value`): **2,039 bytes** (`pageSize/2 - 3 - 6`)

---

## Repository Layout

```text
bough/
├── kv/
│   ├── db.go               # Open/Close, Set/Get/Del, View/Tx, 2PC commit, Stats, Verify
│   ├── btree.go            # Pure copy-on-write B+tree insert, delete, split, lookup
│   ├── node.go             # 4 KB leaf & internal node binary encoding and size limits
│   ├── meta.go             # Dual meta pages (KVD1) and IEEE CRC-32 checksums
│   ├── freelist.go         # Two-generation free list & chained bnFree page allocator
│   ├── pager.go            # Bounds-checked ReadAt/WriteAt/Sync wrapper
│   ├── errors.go           # CorruptError type
│   ├── bytes.go            # Byte-order comparison helper
│   ├── inspect.go          # Read-only page/tree/meta inspection, lookup trace & crash-lab helpers
│   ├── db_test.go          # CRUD, reopen, empty value & entry-limit tests
│   ├── mvcc_test.go        # Snapshot isolation & long-lived reader tests
│   ├── space_test.go       # Bounded file size under repeated full rewrites
│   ├── crash_test.go       # Randomized SIGKILL recovery loop
│   └── crashpoints_test.go # Deterministic crash at every commit point
├── cmd/bough/
│   ├── main.go             # CLI commands (set, get, del, keys, stats, verify, crash, ui)
│   ├── ui.go               # Embedded HTTP/SSE server, CoW diff engine & live snapshot manager
│   └── web/
│       ├── index.html      # 6-tab explorer layout & Page Inspector drawer
│       ├── style.css       # Dark engineering debugger theme
│       └── app.js          # Page map, SVG B+tree tracer, MVCC diff, Crash Lab & benchmark chart
├── docs/
│   ├── ui-storage.png      # Populated Storage & Page Map screenshot
│   └── ui-tree.png         # Populated KV Console & B+Tree screenshot
└── .github/workflows/ci.yml
```

---

## Testing & Verification

```bash
# Format, vet, and build
gofmt -l .
go vet ./...
go build ./...

# Run the full kv test suite
go test ./kv/ -count=1 -v

# Run MVCC tests with the race detector
go test ./... -run 'TestSnapshotDoesNotMove|TestLongLivedReader' -count=1 -race

# Heavy crash-recovery sweep (matches CI)
KV_CRASH_ITERATIONS=60 go test ./... -run TestCrashRecovery -count=1 -v -timeout 300s
```

---

## Scope & Known Limitations

`bough` is intentionally the storage engine layer — honest about its boundaries rather than half-implementing layers above it:

- Single writer at a time: writes serialize on a mutex, snapshot readers are lock-free,
  and `Open` takes an exclusive `flock` on the file so a second process/store gets a
  clear error instead of silently losing acknowledged writes; `Close` releases it.
- No multi-key write transactions yet (`Set` and `Del` each commit individually).
- `Del` unlinks emptied nodes but does not merge underfull siblings.
- No range scan API beyond full ordered `Ascend`.
- No overflow pages (entries must fit within a single 4 KB page).
- No compression, no per-page checksums (only meta pages carry CRC-32), and no offline repair tool.

---

## Contributing & License

Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) and the open issues for planned next steps.

Released under the **MIT License**. See [LICENSE](LICENSE).

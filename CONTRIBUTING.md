# Contributing

Issues are small and labelled on purpose: pick one, say you are taking it, and
open a PR.

## Ground rules

- Every durability or space claim needs a test behind it. If you change the
  commit path, the free list or the copy-on-write rules, the crash tests have to
  stay green, and a new claim needs a new test that fails without your change.
- `gofmt -l .`, `go vet ./...` and `go test ./...` must be clean before you open
  a PR. CI runs all three plus the kill loop.
- A red crash test is a real regression, not a flake, unless you can show the
  same failure on `main`.
- Keep the README's evidence block true. If a number changes, rerun it and paste
  the new output rather than editing the old one.

## Layout

- `kv/` is the library. `kv/db.go` holds the commit path and the public API.
- `kv/*_test.go` are the tests that back the README, including the kill -9 loop
  and the deterministic crash-at-every-step test.
- `cmd/bough/` is the command line front end and the `crash` demo.

## Ideas that fit

The open issues are the ones worth doing first. Beyond them: a prefix iterator,
a `Stats()` call, and a repair command that walks the tree and reports damage.

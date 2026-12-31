# Documentation

- [Public API inventory](api.md) lists the exported surface.
- [Write a grammar](writing-a-grammar.md) shows how to parse and evaluate
  a statement language and links to the reference grammars.
- [Compose three SQL dialects](sql-example.md) walks through shared trees,
  bounded translation and reproducible checks.
- [Branch-local parser state](specs/parser.md#branch-local-state) explains
  scoped declarations and predicates during recognition.
- [Computed lexical requests](specs/parser.md#computed-lexical-requests)
  explains how to select a lexer profile from a captured opener.
- [Writing the documentation](writing.md) describes where to put information
  and how to support claims about current behavior.
- [Specifications](specs/README.md) describes how to record the exact
  contracts.
- [bytescan adapter](specs/adapter.md) describes connecting a scanner or mode
  driver to the parser.

## Checking a change

From the module root, run `make fmt-check`, `make vet`, and `make test`.
Use Go 1.23 or later and a C compiler for the race detector. The
[Makefile](../Makefile) defines the checks. The test target runs the suite with
the race detector and disables cached test results.

## Measuring parser work

Run from the module root with the same Go toolchain and flags for each
comparison.

```sh
go version
go test ./parser -run '^TestParserWorkFixtures$' -count=1
go test ./parser -run '^$' -bench '^BenchmarkParserWork$' -benchmem -cpu=1 -benchtime=100ms -count=3
```

[BenchmarkParserWork](../parser/work_bench_test.go) uses three fixture sizes
with 4, 8 and 16 items or operands. Each ASCII byte is one prebuilt token.

- `disjoint` alternates `a` and `b`. `overlap` alternates `xy` and `xz`, which
  share a first token. Compare `first`, `longest` and `all` within the same
  workload and size. `First` has a lookahead of one token for `disjoint` and
  two tokens for `overlap`. Every policy must produce the same item kinds,
  byte spans and child counts.
- `packed` parses `1+1+…+1` with `expr = expr + expr | 1` under `All`. The
  fixture checks all binary splits and their spans through the shared tree.
  `malformed` appends `+` and requires a single file diagnostic at EOF with
  the expected operand and the skipped input. For each of these workloads,
  `whole` and `split` must produce the same outcome. `split` pauses at the
  halfway byte before exposing the rest of the input and final EOF.

Each timed operation opens a new source and session and runs through final EOF
and tree construction. Grammar configuration, token preparation and outcome
validation run before timing. All variants use empty parser state and the
same limits from `workLimits` in the benchmark source. `input-B/op` gives the
source length. `reads/op` counts calls to `Source.Read`, including EOF and
requests that return `NeedInput`. Go reports allocated bytes and allocations
as `B/op` and `allocs/op`.

An untimed run records the VM's step count or the chart's charged work,
allocated descriptor count (`len(cells)`) and charged forest edges. The VM
and the chart charge different operations. Compare each counter across sizes
within one variant. The three sizes give empirical growth under these limits.
See the [parser specification](specs/parser.md#packed-complexity-and-publication) for the
packed representation and its bounds. Keep machine-specific measurements
with the tracking issue.

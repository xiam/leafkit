# Bounded choice model

[Choice.tla](../../specs/Choice.tla) checks the deterministic `First` cases
in the [choice decision table](parser.md#choice-decisions). The model uses
the grammar `First(a First(b x q, c) !, a b z)` followed by final EOF.
Both choices have a lookahead budget of two accepted tokens. The inner
choice commits on the second accepted token of `b x q`, or when `c` succeeds.
Either event also commits the first outer arm. If both inner arms fail before
commitment, their tentative consumption spends none of the outer budget.

## Bound and checks

`Choice.cfg` starts TLC at `Init` and explores `Next` with deadlock checking
enabled. Eight input fixtures cover up to five one-byte tokens each. Every
input starts at each possible feed boundary, including complete input with
EOF already available. At most one pause occurs per run. Resuming supplies
all remaining tokens and final EOF. Separate steps let the source retire
bytes as the cursor advances after the outer choice commits. The tentative
outer checkpoint pins both retry positions.

- `TypeOK` checks the bounds on positions, captures and choice state.
- `NoLeakedCapture` checks that the live capture slots exclude slots
  belonging to any arm that has failed and rolled back.
- `NoReplayBeforeFloor` checks each read against the floor at the time of
  the read. It also checks the restored cursor immediately after rollback.
- `NoRetryAfterCommit` checks that each committed choice stays on its
  selected arm. For example, `a b x z` fails at the inner `q` after
  commitment, and `a c z` fails in the outer continuation after clean
  inner success. An extra token after `a b z` fails the EOF check.

The states represent lexical marks as byte offsets and capture recipes as
sets of arm-specific slots. This check is limited to the listed fixtures,
the fixed grammar and the modeled transitions. It gives no proof for the Go
implementation or arbitrary grammars, deeper nesting, multiple pauses,
liveness, recovery, virtual tokens, request-sensitive lexical replay,
`Longest`, or `All`.

## Run TLC

From the repository root, pull the image by its
[published release digest][release]. Run it with Docker using the
[toolchain integration guide][integration] settings below. The command
sets a 2 GiB memory limit with swap disabled, 256 MiB scratch space,
two workers and the wrapper's default 30-minute limit per model. The
wrapper allocated 1165 MiB for the Java heap and 416 MiB for the off-heap
fingerprint set.

```sh
choice_image=ghcr.io/xiam/tlaplus-toolchain@sha256:3ca114821724ad2d445c203dbe65ab03d6a342799fda0579ab9023ff93d48584
docker pull "$choice_image"

docker run --rm \
  --network none --read-only --tmpfs /tmp:size=256m,mode=1777 \
  --cap-drop ALL --security-opt no-new-privileges \
  --user "$(id -u):$(id -g)" \
  --memory 2g --memory-swap 2g --cpus 2 --pids-limit 512 \
  -v "${CHOICE_SPEC_DIR:-$PWD/specs}:/specs:ro" \
  "$choice_image" tlc-check /specs
```

The published digest matched the pull. With `tlc-check 0.1.0` and
TLC v1.7.4 (TLC2 2.19, revision `5a47802`), the default configuration
passed. TLC generated 488 states, found 357 distinct states, and emptied the
queue at search depth 12. `Choice.cfg` records the distinct-state count
as the toolchain's state-growth guard.

## Rollback control and Go trace

Copy `Choice.tla` and `Choice.cfg` to a scratch directory. In the copy
of `Reject`, delete the `!.captures = @ \ FirstCaptures,` update. This
keeps the losing outer capture while preserving the other rollback steps.
Run the same Docker command with `CHOICE_SPEC_DIR` set to the absolute
scratch directory. TLC finds a `NoLeakedCapture` violation and
`tlc-check` returns status 1 (TLC status 12).

To reproduce the counterexample with a pause, also set the copied `Init`
predicates to `input = <<"a", "b", "z">>` and `available = 2`.
TLC finds the same invariant violation at state 7. In that trace,
the first arm has accepted `a` and the tentative inner arm has
accepted `b`. The source pauses at byte 2 with floor 0. After feeding
`z` and EOF, `z` rejects `x`, so the inner choice restores byte 1 and
drops its capture. The other inner arm rejects `b`, so the outer
choice restores byte 0. The broken transition leaves `outer-a` in the
live captures when the outer fallback begins.

[`TestNestedChoiceRollbackAfterPause`][go-trace] runs the same `abz`
grammar and feed boundary against the Go engine. It checks the paused
floor, the replay at bytes 1 and 0, and the winning field in the final
tree's build recipe. Its fixture rejects reads below the source floor.
[`TestNestedFirstCommitment`][go-nested] covers commitment from nested
success and nested budget exhaustion. [`TestChoiceTokenTraces`][go-trace]
exercises the three policies and checks their results at final EOF.

[release]: https://github.com/xiam/tlaplus-toolchain/releases/tag/v0.1.0
[integration]: https://github.com/xiam/tlaplus-toolchain/blob/v0.1.0/docs/INTEGRATION.md
[go-trace]: ../../parser/choice_trace_test.go
[go-nested]: ../../parser/engine_test.go

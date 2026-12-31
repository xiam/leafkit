------------------------------- MODULE Choice -------------------------------
EXTENDS Integers, Sequences

\* Grammar: First(a First(b x q, c) !, a b z), followed by final EOF.
\* Both First budgets are two accepted tokens. Each token is one byte.
Inputs ==
    { <<>>, <<"a", "b">>, <<"a", "b", "z">>, <<"a", "b", "z", "!">>,
      <<"a", "b", "x", "z">>, <<"a", "b", "x", "q", "!">>,
      <<"a", "c", "z">>, <<"a", "c", "!">> }

Phases ==
    {"outer-a", "inner-b", "inner-x", "inner-q", "inner-c", "outer-bang",
     "fallback-a", "fallback-b", "fallback-z", "eof", "done", "failed"}
InnerCaptures == {"inner-b", "inner-x", "inner-q"}
FirstCaptures == {"outer-a", "inner-c", "outer-bang"} \union InnerCaptures
CaptureSlots == FirstCaptures \union {"fallback-a", "fallback-b", "fallback-z"}
VARIABLES input, available, paused, vm, floor, lastRead
vars == <<input, available, paused, vm, floor, lastRead>>

Init ==
    /\ input \in Inputs
    \* The extra unit makes final EOF available at Len(input).
    /\ available \in 0..(Len(input) + 1)
    /\ paused = FALSE
    /\ vm = [pc |-> "outer-a", mark |-> 0, captures |-> {}, discarded |-> {},
              outerArm |-> "first", innerArm |-> "first",
              outerWinner |-> "none", innerWinner |-> "none"]
    /\ floor = 0
    /\ lastRead = [mark |-> 0, floor |-> 0]

Terminal == vm.pc \in {"done", "failed"}
Offer == IF vm.mark = Len(input) THEN "EOF" ELSE input[vm.mark + 1]
Expected ==
    CASE vm.pc \in {"outer-a", "fallback-a"} -> "a"
      [] vm.pc \in {"inner-b", "fallback-b"} -> "b"
      [] vm.pc = "inner-x"    -> "x"
      [] vm.pc = "inner-q"    -> "q"
      [] vm.pc = "inner-c"    -> "c"
      [] vm.pc = "outer-bang" -> "!"
      [] vm.pc = "fallback-z" -> "z"
      [] vm.pc = "eof"        -> "EOF"
ReadFrom == [mark |-> vm.mark, floor |-> floor]

Pause ==
    /\ ~Terminal /\ ~paused /\ vm.mark = available
    /\ paused' = TRUE
    /\ lastRead' = ReadFrom
    /\ UNCHANGED <<input, available, vm, floor>>

Resume ==
    /\ paused
    /\ available' = Len(input) + 1
    /\ paused' = FALSE
    /\ UNCHANGED <<input, vm, floor, lastRead>>

\* An outer checkpoint at byte 0 pins the floor while any outer retry is
\* possible. If the inner choice can retry, the outer checkpoint is live too.
Discard ==
    /\ vm.outerWinner /= "none"
    /\ floor < vm.mark
    /\ floor' = vm.mark
    /\ UNCHANGED <<input, available, paused, vm, lastRead>>

Take(next) ==
    [vm EXCEPT !.pc = next, !.mark = @ + 1, !.captures = @ \union {vm.pc}]

Match ==
    CASE vm.pc = "outer-a"     -> Take("inner-b")
      [] vm.pc = "inner-b"     -> Take("inner-x")
      \* The pending b counts toward the outer budget only now.
      [] vm.pc = "inner-x"     ->
         [Take("inner-q") EXCEPT !.outerWinner = "first", !.innerWinner = "first"]
      [] vm.pc = "inner-q"     -> Take("outer-bang")
      \* Clean local success after c selects the inner arm. This also spends
      \* the second accepted token of the outer arm.
      [] vm.pc = "inner-c"     ->
         [Take("outer-bang") EXCEPT !.outerWinner = "first", !.innerWinner = "second"]
      [] vm.pc = "outer-bang"  -> Take("eof")
      [] vm.pc = "fallback-a"  -> Take("fallback-b")
      [] vm.pc = "fallback-b"  ->
         [Take("fallback-z") EXCEPT !.outerWinner = "second"]
      [] vm.pc = "fallback-z"  -> Take("eof")
      [] vm.pc = "eof"         -> [vm EXCEPT !.pc = "done"]

Reject ==
    CASE vm.pc \in {"inner-b", "inner-x"} ->
         [vm EXCEPT !.pc = "inner-c", !.mark = 1, !.innerArm = "second",
                    !.captures = @ \ InnerCaptures,
                    !.discarded = @ \union InnerCaptures]
      [] vm.pc \in {"outer-a", "inner-c"} ->
         [vm EXCEPT !.pc = "fallback-a", !.mark = 0, !.outerArm = "second",
                    !.captures = @ \ FirstCaptures,
                    !.discarded = @ \union FirstCaptures]
      [] OTHER -> [vm EXCEPT !.pc = "failed"]

Read ==
    /\ ~Terminal /\ ~paused /\ vm.mark < available
    /\ vm' = IF Offer = Expected THEN Match ELSE Reject
    /\ lastRead' = ReadFrom
    /\ UNCHANGED <<input, available, paused, floor>>

Next == Pause \/ Resume \/ Discard \/ Read \/ (Terminal /\ UNCHANGED vars)

TypeOK ==
    /\ input \in Inputs
    /\ available \in 0..(Len(input) + 1)
    /\ paused \in BOOLEAN
    /\ vm \in [pc: Phases, mark: 0..Len(input),
               captures: SUBSET CaptureSlots, discarded: SUBSET CaptureSlots,
               outerArm: {"first", "second"}, innerArm: {"first", "second"},
               outerWinner: {"none", "first", "second"},
               innerWinner: {"none", "first", "second"}]
    /\ floor \in 0..Len(input)
    /\ lastRead \in [mark: 0..Len(input), floor: 0..Len(input)]

NoLeakedCapture == vm.captures \cap vm.discarded = {}
NoReplayBeforeFloor == /\ lastRead.mark >= lastRead.floor
                       /\ vm.mark >= floor
NoRetryAfterCommit ==
    /\ vm.outerWinner \in {"none", vm.outerArm}
    /\ vm.innerWinner \in {"none", vm.innerArm}
=============================================================================

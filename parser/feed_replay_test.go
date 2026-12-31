package parser

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xiam/leafkit/tree"
)

func TestChoiceCaptureReplayAcrossFeeds(t *testing.T) {
	name := Token{Kind: "name", Text: "color", Span: workSpan(0, 5)}
	equals := Token{Kind: "equals", Text: "=", Span: workSpan(5, 6)}
	value := Token{Kind: "name", Text: "red", Span: workSpan(6, 9)}
	suffix := Token{Kind: Invalid, Text: "?", Span: workSpan(9, 10)}
	probe := Request{Goal: "colon"}
	token := func(kind TokenKind) Rule { return Tok(Kind(kind)) }

	for _, policy := range []struct {
		name          string
		spec          ChoiceSpec
		maxResumeWork int
		wantOpenReads int
	}{
		{"first-budget-two", ChoiceSpec{Policy: First, Lookahead: 2}, 0, 16},
		// At a feed boundary Longest can revisit its two choice dependencies
		// while checking if both arms have settled.
		{"longest", ChoiceSpec{Policy: Longest}, 2, 20},
	} {
		t.Run(policy.name, func(t *testing.T) {
			lost := Lex(probe, Seq(
				Bind("label", Make("label", "colon-name", token("colon-name"))),
				Drop(token("colon")),
			))
			won := Make("assignment", "assignment", Seq(
				Bind("key", token("name")),
				Drop(token("equals")),
				Bind("value", token("name")),
			))
			grammar := Grammar{Start: "item", Rules: map[string]Rule{"item": Choose(policy.spec, lost, won)}}
			type counts struct{ work, reads, polls int }

			run := func(t *testing.T, streamed bool) counts {
				t.Helper()
				var calls []Build[tree.Node]
				build := workBuilders()
				node := build.Node
				build.Node = func(in Build[tree.Node]) (tree.Node, error) {
					calls = append(calls, in)
					return node(in)
				}
				engine, err := Configure(grammar, build, Limits{})
				require.NoError(t, err)

				source := &choiceFeed{
					first: name, tokens: map[int]Token{5: equals, 6: value, 9: suffix},
					end: 10, probe: probe,
				}
				if !streamed {
					source.available, source.final = source.end, true
				}
				session := engine.Start(source, "")
				// Keep the chart counter available after Run clears the session.
				activeChart := session.chart
				work := func() int {
					if activeChart != nil {
						return activeChart.work
					}
					return session.steps
				}
				if streamed {
					for _, cut := range []int{5, 6, 9, 10} {
						source.available = cut
						root, status, err := session.Run()
						require.NoError(t, err)
						require.Equal(t, Paused, status, "after feeding %d bytes", cut)
						require.Nil(t, root)
						require.Empty(t, calls)
						if cut == name.Span.End {
							require.Zero(t, source.floor, "the fallback still needs the initial mark")
						}
						before, reads := work(), source.reads
						for range 3 {
							root, status, err := session.Run()
							require.NoError(t, err)
							require.Equal(t, Paused, status)
							require.Nil(t, root)
							require.Empty(t, calls)
						}
						require.Equal(t, before, work(), "idle polls charged parser work")
						require.Equal(t, reads, source.reads, "idle polls repeated a completed read")
					}
					if policy.spec.Policy == First {
						require.Equal(t, source.end, source.floor, "recovery released the consumed suffix")
					}
					source.final = true
				}

				root, status, err := session.Run()
				require.NoError(t, err)
				require.Equal(t, Done, status)
				require.Equal(t, workSpan(0, 10), root.Info().Span)
				workChildCount(t, root, 2)
				assignment := workChild(t, root, 0).Info()
				require.Equal(t, tree.Kind("assignment"), assignment.Kind)
				require.Equal(t, workSpan(0, 9), assignment.Span)
				require.Len(t, calls, 1, "only the winning assignment reaches build")
				got := calls[0]
				require.Equal(t, "assignment", got.Slot)
				require.Equal(t, workSpan(0, 9), got.Span)
				require.Equal(t, TokenRange{tokens: []Token{name, equals, value}}, got.Tokens)
				require.Len(t, got.Fields, 2)
				for i, expected := range []struct {
					name string
					tok  Token
				}{{"key", name}, {"value", value}} {
					field := got.Fields[i]
					require.Equal(t, expected.name, field.Name)
					require.Equal(t, TokenRange{tokens: []Token{expected.tok}}, field.Tokens)
					require.Empty(t, field.Nodes)
				}
				diagnostic, ok := workChild(t, root, 1).(*ErrorNode)
				require.True(t, ok, "expected a file diagnostic")
				require.Equal(t, "file", diagnostic.Slot())
				require.Equal(t, Problem{
					Span: suffix.Span, Expected: []Pattern{EndOfFile()},
					Found: Look{Token: suffix, Point: workSpan(9, 9)}, Skipped: []Token{suffix},
				}, diagnostic.Problem())
				require.Equal(t, 2, source.probeReads, "the losing arm read the name and rejected the equals")
				return counts{work: work(), reads: source.reads, polls: source.polls}
			}

			whole := run(t, false)
			streamed := run(t, true)
			require.Positive(t, whole.work)
			require.Zero(t, whole.polls)
			require.GreaterOrEqual(t, streamed.work, whole.work)
			require.LessOrEqual(t, streamed.work-whole.work, policy.maxResumeWork)
			require.Equal(t, whole.reads, streamed.reads)
			require.Equal(t, policy.wantOpenReads, streamed.polls)
			t.Logf("whole work=%d, streamed work=%d; %d completed reads in each, %d open reads with streamed input",
				whole.work, streamed.work, streamed.reads, streamed.polls)
		})
	}
}

// choiceFeed rejects reads before the discard floor and supplies a distinct
// lexical reading for the losing arm at the shared starting byte.
type choiceFeed struct {
	first                    Token
	tokens                   map[int]Token
	end, available, floor    int
	reads, polls, probeReads int
	final                    bool
	probe                    Request
}

func (*choiceFeed) Begin() (tree.SourceID, Mark) { return workSnapshot, Mark{} }

func (f *choiceFeed) Read(mark Mark, req Request) (Read, error) {
	if mark.Byte < f.floor || mark != (Mark{Byte: mark.Byte}) || (req != (Request{}) && req != f.probe) {
		return Read{}, fmt.Errorf("unexpected read at %+v under %+v with discard floor %d", mark, req, f.floor)
	}
	tok, ok := f.tokens[mark.Byte]
	if mark.Byte == 0 {
		tok, ok = f.first, true
		if req == f.probe {
			tok.Kind = "colon-name"
		}
	}
	if ok && tok.Span.End <= f.available {
		f.reads++
		if req == f.probe {
			f.probeReads++
		}
		return Read{Status: TokenReady, Token: tok, Next: Mark{Byte: tok.Span.End}}, nil
	}
	if f.final && mark.Byte == f.end {
		f.reads++
		return Read{Status: EndOfInput, Next: mark}, nil
	}
	f.polls++
	return Read{Status: NeedInput}, nil
}

func (f *choiceFeed) DiscardBefore(offset int) { f.floor = offset }

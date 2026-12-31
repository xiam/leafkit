package parser_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	p "github.com/xiam/leafkit/parser"
	"github.com/xiam/leafkit/tree"
)

func TestChoiceTokenTraces(t *testing.T) {
	name, open, close := tagged("Name"), tagged("("), tagged(")")
	statement := func(spec p.ChoiceSpec) p.Rule {
		return p.Choose(spec,
			p.Make("choice", "assignment", p.Seq(name, tagged("="), name)),
			p.Make("choice", "call", p.Seq(name, open, close)))
	}
	withSuffix := func(spec p.ChoiceSpec) p.Rule {
		return p.Seq(p.Choose(spec,
			p.Make("choice", "short", name),
			p.Make("choice", "long", p.Seq(name, open))),
			open, close)
	}
	first := p.ChoiceSpec{}
	budgetTwo := p.ChoiceSpec{Policy: p.First, Lookahead: 2}
	longest := p.ChoiceSpec{Policy: p.Longest}
	all := p.ChoiceSpec{Policy: p.All, Slot: "choice"}

	tests := []struct {
		name     string
		grammar  func(p.ChoiceSpec) p.Rule
		spec     p.ChoiceSpec
		input    string
		choice   tree.Kind
		end      int
		expected p.TokenKind
		found    p.TokenKind // Empty when the failed offer is final EOF.
	}{
		{"assignment/first", statement, first, "color=blue", "assignment", 10, "", ""},
		{"assignment/longest", statement, longest, "color=blue", "assignment", 10, "", ""},
		{"assignment/all", statement, all, "color=blue", "assignment", 10, "", ""},
		{"call/first", statement, first, "color()", "", 5, "=", "("},
		{"call/budget-two", statement, budgetTwo, "color()", "call", 7, "", ""},
		{"call/longest", statement, longest, "color()", "call", 7, "", ""},
		{"call/all", statement, all, "color()", "call", 7, "", ""},
		{"incomplete-call/longest", statement, longest, "color(", "", 6, ")", ""},
		{"suffix/first", withSuffix, first, "color()", "short", 5, "", ""},
		{"suffix/budget-two", withSuffix, budgetTwo, "color()", "short", 5, "", ""},
		{"suffix/longest", withSuffix, longest, "color()", "long", 6, "(", ")"},
		{"suffix/all", withSuffix, all, "color()", "short", 5, "", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			final := false
			src := &fixture{read: func(mark p.Mark, _ p.Request) (p.Read, error) {
				rest := test.input[mark.Byte:]
				if rest == "" {
					if !final {
						return shortage(), nil
					}
					return eof(mark.Byte), nil
				}
				end := strings.IndexAny(rest, "=()")
				kind := p.TokenKind("Name")
				switch end {
				case -1:
					end = len(rest)
				case 0:
					end = 1
					kind = p.TokenKind(rest[:end])
				}
				next := mark.Byte + end
				return ready(token(kind, rest[:end], mark.Byte, next), p.Mark{Byte: next}), nil
			}}
			engine := configured(t, single(test.grammar(test.spec)), builders(), p.Limits{})
			session := engine.Start(src, "")
			paused(t, session)
			final = true
			root := done(t, session)

			require.Equal(t, tree.Kind("file"), root.Info().Kind)
			require.Equal(t, span(0, len(test.input)), root.Info().Span)
			var want []tree.Kind
			if test.choice != "" {
				want = append(want, test.choice)
				child, ok := root.Child(0)
				require.True(t, ok)
				require.Equal(t, span(0, test.end), child.Info().Span)
			}
			if test.expected != "" {
				problem := problemAt(t, root, len(want), "file")
				require.Equal(t, []p.Pattern{p.Kind(test.expected)}, problem.Expected)
				require.Equal(t, span(test.end, test.end), problem.Found.Point)
				require.Equal(t, test.found == "", problem.Found.End)
				require.Equal(t, test.found, problem.Found.Token.Kind)
				want = append(want, tree.KindError)
			}
			require.Equal(t, want, chartKinds(t, root))
		})
	}
}

func TestNestedChoiceRollbackAfterPause(t *testing.T) {
	first := p.ChoiceSpec{Lookahead: 2}
	choice := p.Choose(first,
		p.Seq(
			p.Bind("losing-outer", tagged("a")),
			p.Choose(first,
				p.Seq(p.Bind("losing-inner", tagged("b")), tagged("x"), tagged("q")),
				tagged("c"),
			),
			tagged("!"),
		),
		p.Seq(p.Bind("winner", tagged("a")), skip("b"), skip("z")),
	)
	build := builders()
	node := build.Node
	build.Node = func(in p.Build[tree.Node]) (tree.Node, error) {
		require.Equal(t, tree.Kind("result"), in.Kind)
		require.Len(t, in.Fields, 1)
		require.Equal(t, "winner", in.Fields[0].Name)
		tok, ok := in.Fields[0].Tokens.At(0)
		require.True(t, ok)
		require.Equal(t, span(0, 1), tok.Span)
		return node(in)
	}

	const input = "abz"
	available := 2
	var marks []int
	src := &fixture{read: func(mark p.Mark, _ p.Request) (p.Read, error) {
		marks = append(marks, mark.Byte)
		switch mark.Byte {
		case len(input):
			return eof(len(input)), nil
		case available:
			return shortage(), nil
		default:
			next := mark.Byte + 1
			offer := input[mark.Byte:next]
			return ready(token(p.TokenKind(offer), offer, mark.Byte, next), p.Mark{Byte: next}), nil
		}
	}}

	engine := configured(t, single(p.Make("choice", "result", choice)), build, p.Limits{})
	session := engine.Start(src, "")
	paused(t, session)
	require.Equal(t, []int{0, 1, 2}, marks)
	require.Zero(t, src.discarded)

	available = len(input)
	root := done(t, session)
	require.Equal(t, []tree.Kind{"result"}, chartKinds(t, root))
	require.Equal(t, []int{0, 1, 2, 2, 1, 0, 1, 2, 3}, marks)
	require.Equal(t, len(input), src.discarded)
}

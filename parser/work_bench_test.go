package parser

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xiam/leafkit/tree"
)

const workSnapshot tree.SourceID = "parser-work"

var workLimits = Limits{
	Depth: 256, ZeroMoves: 4096, VirtualTokens: 16, Steps: 500_000,
	RetainedBytes: 1024, Descriptors: 20_000, ForestEdges: 100_000,
}

type workSource struct {
	tokens               []Token
	available, discarded int
	reads                int
	final                bool
}

func (*workSource) Begin() (tree.SourceID, Mark) { return workSnapshot, Mark{} }

func (s *workSource) Read(mark Mark, request Request) (Read, error) {
	s.reads++
	if mark.Byte < s.discarded || mark.Byte > s.available || mark != (Mark{Byte: mark.Byte}) || request != (Request{}) {
		return Read{}, fmt.Errorf("unexpected read at %+v, request %+v", mark, request)
	}
	if mark.Byte < s.available {
		tok := s.tokens[mark.Byte]
		return Read{Status: TokenReady, Token: tok, Next: Mark{Byte: mark.Byte + 1}}, nil
	}
	if s.final {
		return Read{Status: EndOfInput, Next: mark}, nil
	}
	return Read{Status: NeedInput}, nil
}

func (s *workSource) DiscardBefore(offset int) { s.discarded = offset }

type workCase struct {
	name     string
	input    string
	grammar  Grammar
	streamed bool
	check    func(testing.TB, tree.Node)
}

func workSpan(start, end int) tree.Span {
	return tree.Span{Source: workSnapshot, Start: start, End: end}
}

func workTokens(input string) []Token {
	tokens := make([]Token, len(input))
	for i := range tokens {
		text := input[i : i+1]
		tokens[i] = Token{Kind: TokenKind(text), Text: text, Span: workSpan(i, i+1)}
	}
	return tokens
}

func (c workCase) parse(engine *Engine[tree.Node], tokens []Token, stats *workStats) (tree.Node, int, error) {
	source := &workSource{tokens: tokens, available: len(tokens), final: true}
	if c.streamed {
		source.available, source.final = len(tokens)/2, false
	}
	session := engine.Start(source, "")
	// Finish clears the chart from the session. Keep a reference only for the
	// untimed probe so the timed iterations use the normal lifetime.
	var activeChart *chart[tree.Node]
	if stats != nil {
		activeChart = session.chart
	}
	if c.streamed {
		root, status, err := session.Run()
		if err != nil || status != Paused || root != nil {
			return nil, 0, fmt.Errorf("prefix Run() = %v, %v, %v", root, status, err)
		}
		source.available, source.final = len(tokens), true
	}
	root, status, err := session.Run()
	if err != nil || status != Done || root == nil {
		return nil, 0, fmt.Errorf("final Run() = %v, %v, %v", root, status, err)
	}
	if stats != nil {
		stats.vmSteps = session.steps
		if activeChart != nil {
			stats.chartWork = activeChart.work
			stats.descriptors = len(activeChart.cells)
			stats.forestEdges = activeChart.edges
		}
	}
	return root, source.reads, nil
}

type workStats struct {
	vmSteps, chartWork, descriptors, forestEdges int
}

func workBuilders() Builders[tree.Node] {
	return Builders[tree.Node]{
		Node: func(in Build[tree.Node]) (tree.Node, error) {
			var children []tree.Node
			for _, field := range in.Fields {
				children = append(children, field.Nodes...)
			}
			return tree.NewContainer(in.Kind, in.Span, children...), nil
		},
		File: func(span tree.Span, children []tree.Node, _ []Trivia) (tree.Node, error) {
			return tree.NewContainer("file", span, children...), nil
		},
	}
}

func workChild(t testing.TB, node tree.Node, i int) tree.Node {
	t.Helper()
	child, ok := node.Child(i)
	require.True(t, ok, "missing child %d of %v", i, node.Info())
	return child
}

func workChildCount(t testing.TB, node tree.Node, n int) {
	t.Helper()
	if n > 0 {
		workChild(t, node, n-1)
	}
	_, extra := node.Child(n)
	require.False(t, extra, "unexpected child %d of %v", n, node.Info())
}

func workChoiceCase(family string, armText [2]string, n int, variant string, policy Policy) workCase {
	var arms [2]Rule
	for i, text := range armText {
		var tokens []Rule
		for j := range text {
			tokens = append(tokens, Drop(Tok(Kind(TokenKind(text[j:j+1])))))
		}
		arms[i] = Make("item", tree.Kind(text), Seq(tokens...))
	}
	spec := ChoiceSpec{Policy: policy}
	switch policy {
	case First:
		spec.Lookahead = len(armText[0])
	case All:
		spec.Slot = "item"
	}
	choice := Choose(spec, arms[:]...)
	return workCase{
		name:    fmt.Sprintf("%s/n=%d/%s", family, n, variant),
		input:   strings.Repeat(armText[0]+armText[1], n/2),
		grammar: Grammar{Start: "items", Rules: map[string]Rule{"items": Many(choice)}},
		check: func(t testing.TB, root tree.Node) {
			workChildCount(t, root, n)
			width := len(armText[0])
			for i := 0; i < n; i++ {
				node := workChild(t, root, i)
				require.Equal(t, tree.Kind(armText[i%2]), node.Info().Kind)
				require.Equal(t, workSpan(i*width, (i+1)*width), node.Info().Span)
				workChildCount(t, node, 0)
			}
		},
	}
}

func workPackedGrammar() Grammar {
	expr := Ref("expr")
	return Grammar{Start: "expr", Rules: map[string]Rule{
		"expr": Choose(ChoiceSpec{Policy: All, Slot: "expr"},
			Make("expr", "binary", Seq(Bind("left", expr), Drop(Tok(Kind("+"))), Bind("right", expr))),
			Make("expr", "operand", Drop(Tok(Kind("1")))),
		),
	}}
}

func checkWorkPacked(t testing.TB, root tree.Node, n int) {
	t.Helper()
	seen := make(map[tree.Node]bool)
	var check func(tree.Node, int, int)
	check = func(node tree.Node, start, count int) {
		t.Helper()
		end := start + 2*count - 1
		require.Equal(t, workSpan(start, end), node.Info().Span)
		if seen[node] {
			return
		}
		seen[node] = true
		if count == 1 {
			require.Equal(t, tree.Kind("operand"), node.Info().Kind)
			workChildCount(t, node, 0)
			return
		}
		if count > 2 {
			require.Equal(t, tree.KindAmbiguity, node.Info().Kind)
			workChildCount(t, node, count-1)
		}
		for split := 1; split < count; split++ {
			alternative := node
			if count > 2 {
				alternative = workChild(t, node, split-1)
			}
			require.Equal(t, tree.Kind("binary"), alternative.Info().Kind)
			require.Equal(t, workSpan(start, end), alternative.Info().Span)
			workChildCount(t, alternative, 2)
			check(workChild(t, alternative, 0), start, split)
			check(workChild(t, alternative, 1), start+2*split, count-split)
		}
	}
	workChildCount(t, root, 1)
	check(workChild(t, root, 0), 0, n)
}

func checkWorkSuffix(t testing.TB, root tree.Node, input string) {
	t.Helper()
	workChildCount(t, root, 1)
	node, ok := workChild(t, root, 0).(*ErrorNode)
	require.True(t, ok, "missing file diagnostic")
	require.Equal(t, "file", node.Slot())
	problem := node.Problem()
	require.Equal(t, workSpan(0, len(input)), problem.Span)
	require.Equal(t, Look{End: true, Point: workSpan(len(input), len(input))}, problem.Found)
	require.Equal(t, []Pattern{Kind("1")}, problem.Expected)
	require.Equal(t, workTokens(input), problem.Skipped)
}

func workCases() []workCase {
	var cases []workCase
	for _, n := range []int{4, 8, 16} {
		for _, variant := range []struct {
			name   string
			policy Policy
		}{{"first", First}, {"longest", Longest}, {"all", All}} {
			cases = append(cases,
				workChoiceCase("disjoint", [2]string{"a", "b"}, n, variant.name, variant.policy),
				workChoiceCase("overlap", [2]string{"xy", "xz"}, n, variant.name, variant.policy),
			)
		}
		for _, schedule := range []struct {
			name     string
			streamed bool
		}{{"whole", false}, {"split", true}} {
			input := strings.Repeat("1+", n-1) + "1"
			malformed := input + "+"
			cases = append(cases, workCase{
				name: fmt.Sprintf("packed/n=%d/%s", n, schedule.name), input: input,
				grammar: workPackedGrammar(), streamed: schedule.streamed,
				check: func(t testing.TB, root tree.Node) { checkWorkPacked(t, root, n) },
			}, workCase{
				name: fmt.Sprintf("malformed/n=%d/%s", n, schedule.name), input: malformed,
				grammar: workPackedGrammar(), streamed: schedule.streamed,
				check: func(t testing.TB, root tree.Node) { checkWorkSuffix(t, root, malformed) },
			})
		}
	}
	return cases
}

func (c workCase) prepare(t testing.TB) (*Engine[tree.Node], []Token, workStats) {
	t.Helper()
	engine, err := Configure(c.grammar, workBuilders(), workLimits)
	require.NoError(t, err)
	tokens := workTokens(c.input)
	var stats workStats
	root, reads, err := c.parse(engine, tokens, &stats)
	require.NoError(t, err)
	require.Positive(t, reads)
	require.NoError(t, tree.Validate(root))
	require.Equal(t, tree.Kind("file"), root.Info().Kind)
	require.Equal(t, workSpan(0, len(c.input)), root.Info().Span)
	c.check(t, root)
	return engine, tokens, stats
}

func TestParserWorkFixtures(t *testing.T) {
	for _, c := range workCases() {
		t.Run(c.name, func(t *testing.T) { c.prepare(t) })
	}
}

func TestBuilderPreservesEmptySlices(t *testing.T) {
	t.Run("no-fields", func(t *testing.T) {
		var sawFields []Field[tree.Node]
		builders := workBuilders()
		origNode := builders.Node
		builders.Node = func(in Build[tree.Node]) (tree.Node, error) {
			sawFields = in.Fields
			return origNode(in)
		}
		engine, err := Configure(Grammar{
			Start: "start",
			Rules: map[string]Rule{"start": Make("item", "tok", Tok(Kind("a")))},
		}, builders, workLimits)
		require.NoError(t, err)

		tokens := workTokens("a")
		source := &workSource{tokens: tokens, available: len(tokens), final: true}
		root, status, err := engine.Start(source, "").Run()
		require.NoError(t, err)
		require.Equal(t, Done, status)
		require.NotNil(t, root)
		require.NotNil(t, sawFields, "Build.Fields must be non-nil empty slice")
		require.Empty(t, sawFields)
	})

	t.Run("token-only-bind", func(t *testing.T) {
		var sawFieldNodes []tree.Node
		builders := workBuilders()
		origNode := builders.Node
		builders.Node = func(in Build[tree.Node]) (tree.Node, error) {
			require.Len(t, in.Fields, 1)
			sawFieldNodes = in.Fields[0].Nodes
			return origNode(in)
		}
		engine, err := Configure(Grammar{
			Start: "start",
			Rules: map[string]Rule{"start": Make("item", "tok", Bind("val", Tok(Kind("a"))))},
		}, builders, workLimits)
		require.NoError(t, err)

		tokens := workTokens("a")
		source := &workSource{tokens: tokens, available: len(tokens), final: true}
		root, status, err := engine.Start(source, "").Run()
		require.NoError(t, err)
		require.Equal(t, Done, status)
		require.NotNil(t, root)
		require.NotNil(t, sawFieldNodes, "Field.Nodes must be non-nil empty slice")
		require.Empty(t, sawFieldNodes)
	})
}

func TestRejectPreservesEmptyExpectedPatterns(t *testing.T) {
	for _, tc := range []struct {
		name     string
		expected []Pattern
		wantNil  bool
	}{
		{name: "nil", expected: nil, wantNil: true},
		{name: "empty", expected: []Pattern{}, wantNil: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []Pattern
			var called bool
			builders := workBuilders()
			builders.Error = func(slot string, problem Problem) (tree.Node, error) {
				called = true
				got = problem.Expected
				return &ErrorNode{errorLeaf: tree.NewError(problem.Span, "rejected"), slot: slot, problem: problem}, nil
			}
			prog := Program("start", map[string]ProgramState{
				"start": {
					Step: func(Look, View) Move {
						return Reject(tc.expected...)
					},
				},
			})
			engine, err := Configure(Grammar{
				Start: "start",
				Rules: map[string]Rule{"start": prog},
			}, builders, workLimits)
			require.NoError(t, err)

			tokens := workTokens("a")
			source := &workSource{tokens: tokens, available: len(tokens), final: true}
			root, status, err := engine.Start(source, "").Run()
			require.NoError(t, err)
			require.Equal(t, Done, status)
			require.NotNil(t, root)
			require.True(t, called)
			if tc.wantNil {
				require.Nil(t, got)
			} else {
				require.NotNil(t, got)
				require.Empty(t, got)
			}
		})
	}
}

var workRoot tree.Node

func BenchmarkParserWork(b *testing.B) {
	for _, c := range workCases() {
		b.Run(c.name, func(b *testing.B) {
			engine, tokens, stats := c.prepare(b)
			b.ReportAllocs()
			b.SetBytes(int64(len(c.input)))
			var reads int64
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				root, count, err := c.parse(engine, tokens, nil)
				if err != nil {
					b.Fatal(err)
				}
				reads += int64(count)
				workRoot = root
			}
			b.StopTimer()
			b.ReportMetric(float64(len(c.input)), "input-B/op")
			b.ReportMetric(float64(reads)/float64(b.N), "reads/op")
			if stats.chartWork > 0 {
				b.ReportMetric(float64(stats.chartWork), "chart-work/op")
				b.ReportMetric(float64(stats.descriptors), "descriptors/op")
				b.ReportMetric(float64(stats.forestEdges), "forest-edges/op")
			} else {
				b.ReportMetric(float64(stats.vmSteps), "vm-steps/op")
			}
		})
	}
}

func BenchmarkSessionLarge(b *testing.B) {
	// Exercises Many, Choose (with speculative backtracking), Seq, Bind, Drop,
	// Make, and Expr across 256 statements (~2048 tokens) to measure per-step
	// and per-node allocations in parser.Session.
	atom := Choose(ChoiceSpec{Policy: First, Lookahead: 1},
		Make("atom", "ident", Bind("name", Tok(Kind("id")))),
		Make("atom", "num", Bind("val", Tok(Kind("num")))),
	)
	expr := Expr("expr", atom,
		Operator{Form: Infix, Match: Kind("+"), Power: 10, Assoc: Left, Kind: "add"},
		Operator{Form: Infix, Match: Kind("*"), Power: 20, Assoc: Left, Kind: "mul"},
	)
	stmt := Choose(ChoiceSpec{Policy: First, Lookahead: 2},
		Make("stmt", "let", Seq(
			Drop(Tok(Kind("let"))),
			Bind("name", Tok(Kind("id"))),
			Drop(Tok(Kind("="))),
			Bind("value", Ref("expr")),
			Drop(Tok(Kind(";"))),
		)),
		Make("stmt", "assign", Seq(
			Bind("name", Tok(Kind("id"))),
			Drop(Tok(Kind("="))),
			Bind("value", Ref("expr")),
			Drop(Tok(Kind(";"))),
		)),
	)
	grammar := Grammar{
		Start: "file",
		Rules: map[string]Rule{
			"file": Many(stmt),
			"expr": expr,
		},
	}
	limits := Limits{
		Depth: 256, ZeroMoves: 4096, VirtualTokens: 16, Steps: 1_000_000,
		RetainedBytes: 1 << 20, Descriptors: 20_000, ForestEdges: 100_000,
	}
	engine, err := Configure(grammar, workBuilders(), limits)
	require.NoError(b, err)

	// Build 256 statements alternating between the two choice arms so the
	// second arm exercises speculative backtracking on every other statement.
	const stmts = 256
	var tokens []Token
	pos := 0
	addTok := func(kind, text string) {
		tokens = append(tokens, Token{Kind: TokenKind(kind), Text: text, Span: workSpan(pos, pos+len(text))})
		pos += len(text)
	}
	for i := 0; i < stmts; i++ {
		if i%2 == 0 {
			addTok("let", "L")
		}
		addTok("id", "x")
		addTok("=", "=")
		addTok("id", "a")
		addTok("+", "+")
		addTok("num", "1")
		addTok("*", "*")
		addTok("num", "2")
		addTok(";", ";")
	}

	b.ReportAllocs()
	b.SetBytes(int64(pos))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		source := &workSource{tokens: tokens, available: len(tokens), final: true}
		session := engine.Start(source, "")
		root, status, err := session.Run()
		if err != nil || status != Done || root == nil {
			b.Fatalf("Run() = %v, %v, %v", root, status, err)
		}
		workRoot = root
	}
}

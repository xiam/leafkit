package parser

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/xiam/leafkit/tree"
)

// Parts offers read-only access to named recognition results during a step.
type Parts struct {
	output *output
	tokens []Token
}

func (p Parts) Tokens(name string) []Token {
	var tokens []Token
	visit(p.output, func(piece *output) {
		if piece.name == name && (piece.kind == capturedOutput || piece.kind == nodeOutput) {
			tokens = append(tokens, piece.tokens.from(p.tokens)...)
		}
	})
	return tokens
}

func (p Parts) Kinds(name string) []tree.Kind {
	var kinds []tree.Kind
	visit(p.output, func(piece *output) {
		if piece.name != name {
			return
		}
		switch piece.kind {
		case nodeOutput:
			kinds = append(kinds, piece.recipe.kind)
		case capturedOutput:
			contents(piece.left, func(item *output) {
				if item.kind == nodeOutput {
					kinds = append(kinds, item.recipe.kind)
				}
			})
		}
	})
	return kinds
}

// TokenRange is an immutable sequence of matched token records.
type TokenRange struct{ tokens []Token }

func (r TokenRange) Len() int { return len(r.tokens) }
func (r TokenRange) At(index int) (Token, bool) {
	if index < 0 || index >= len(r.tokens) {
		return Token{}, false
	}
	return r.tokens[index], true
}

// Field is an ordered result. An empty Name denotes unnamed output.
type Field[N tree.Node] struct {
	Name   string
	Nodes  []N
	Tokens TokenRange
}

// Build describes one retained production. Tokens lists directly owned tokens,
// including dropped punctuation. Built children own their own token records.
type Build[N tree.Node] struct {
	Slot   string
	Kind   tree.Kind
	Span   tree.Span
	Fields []Field[N]
	Tokens TokenRange
}

// Builders construct read-only nodes on final success. Callbacks may retain
// their immutable inputs and must have no external effects.
type Builders[N tree.Node] struct {
	Node      func(Build[N]) (N, error)
	Error     func(slot string, problem Problem) (N, error)
	File      func(full tree.Span, children []N, trailing []Trivia) (N, error)
	Ambiguity func(slot string, span tree.Span, alternatives []N) (N, error)
}

type tokenInterval struct{ start, end int }

func (i tokenInterval) from(tokens []Token) []Token { return tokens[i.start:i.end:i.end] }

type outputKind uint8

const (
	joinedOutput outputKind = iota
	tokenOutput
	nodeOutput
	capturedOutput
)

// Output segments concatenate without copying. A wrapper can replace a whole
// segment with a recipe, a named capture, or just its dropped token interval.
type output struct {
	kind        outputKind
	hasNode     bool
	hasError    bool
	left, right *output
	tokens      tokenInterval
	name        string
	recipe      *recipe
}

type recipe struct {
	index   int
	slot    string
	kind    tree.Kind
	span    tree.Span
	output  *output
	problem *Problem
}

func (s *Session[N]) allocOutput(o output) *output {
	if s.noSlab {
		ptr := new(output)
		*ptr = o
		return ptr
	}
	if len(s.outputSlab) == 0 {
		s.outputSlab = make([]output, 32)
	}
	ptr := &s.outputSlab[0]
	s.outputSlab = s.outputSlab[1:]
	*ptr = o
	return ptr
}

func (s *Session[N]) allocRecipe(r recipe) *recipe {
	if s.noSlab {
		ptr := new(recipe)
		*ptr = r
		return ptr
	}
	if len(s.recipeSlab) == 0 {
		s.recipeSlab = make([]recipe, 16)
	}
	ptr := &s.recipeSlab[0]
	s.recipeSlab = s.recipeSlab[1:]
	*ptr = r
	return ptr
}

func (s *Session[N]) join(left, right *output) *output {
	if left == nil {
		return right
	}
	if right == nil {
		return left
	}
	return s.allocOutput(output{kind: joinedOutput, hasNode: left.hasNode || right.hasNode, hasError: left.hasError || right.hasError, left: left, right: right})
}

func (s *Session[N]) captured(name string, tokens tokenInterval, child *output) *output {
	return s.allocOutput(output{kind: capturedOutput, hasNode: child != nil && child.hasNode, hasError: child != nil && child.hasError, name: name, tokens: tokens, left: child})
}

// visit unfolds only sequencing. Callers can also inspect the contents of a
// named capture without including the internals of a built child.
func visit(segment *output, yield func(*output)) {
	scanOutput(segment, false, yield)
}

func contents(segment *output, yield func(*output)) {
	scanOutput(segment, true, yield)
}

func scanOutput(segment *output, insideCaptures bool, yield func(*output)) {
	if segment == nil {
		return
	}
	var stack [16]*output
	pending := append(stack[:0], segment)
	for len(pending) > 0 {
		last := len(pending) - 1
		current := pending[last]
		pending = pending[:last]
		switch {
		case current.kind == joinedOutput:
			pending = append(pending, current.right, current.left)
		case insideCaptures && current.kind == capturedOutput:
			if current.left != nil {
				pending = append(pending, current.left)
			}
		default:
			yield(current)
		}
	}
}

// Dropping a production keeps its diagnostics and the tokens that would
// otherwise have been owned by its discarded nodes.
func (s *Session[N]) dropped(body *output, tokens tokenInterval) *output {
	if body == nil || !body.hasError {
		return s.allocOutput(output{kind: tokenOutput, tokens: tokens})
	}
	var out *output
	start := tokens.start
	var stack [16]*output
	pending := append(stack[:0], body)
	for len(pending) != 0 {
		last := len(pending) - 1
		piece := pending[last]
		pending = pending[:last]
		if piece == nil || !piece.hasError {
			continue
		}
		switch piece.kind {
		case joinedOutput, capturedOutput:
			pending = append(pending, piece.right, piece.left)
		case nodeOutput:
			if piece.recipe.problem == nil {
				pending = append(pending, piece.recipe.output)
				continue
			}
			if start < piece.tokens.start {
				out = s.join(out, s.allocOutput(output{kind: tokenOutput, tokens: tokenInterval{start, piece.tokens.start}}))
			}
			out = s.join(out, piece)
			start = piece.tokens.end
		}
	}
	if start < tokens.end || out == nil {
		out = s.join(out, s.allocOutput(output{kind: tokenOutput, tokens: tokenInterval{start, tokens.end}}))
	}
	return out
}

type fieldPlan struct {
	name       string
	nodesStart int
	nodesEnd   int
	tokens     tokenInterval
}

type buildPlan struct {
	fieldsStart  int
	fieldsEnd    int
	tokStart     int
	tokEnd       int
	tokNonContig bool
}

func (s *Session[N]) recordNode(slot string, kind tree.Kind, start int, tokens tokenInterval, body *output) *output {
	r := s.allocRecipe(recipe{
		index: len(s.recipes), slot: slot, kind: kind, output: body,
		span: tree.Span{Source: s.sourceID, Start: start, End: s.mark.Byte},
	})
	s.recipes = append(s.recipes, r)
	return s.allocOutput(output{kind: nodeOutput, hasNode: true, hasError: body != nil && body.hasError, tokens: tokens, recipe: r})
}

func (s *Session[N]) recordError(slot string, problem Problem, tokens tokenInterval) *output {
	r := s.allocRecipe(recipe{index: len(s.recipes), slot: slot, kind: tree.KindError, span: problem.Span, problem: &problem})
	s.recipes = append(s.recipes, r)
	return s.allocOutput(output{kind: nodeOutput, hasNode: true, hasError: true, tokens: tokens, recipe: r})
}

func checkConstructedNode(node tree.Node, span tree.Span) error {
	value := reflect.ValueOf(node)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return fmt.Errorf("factory returned %T, expected a non-nil node pointer", node)
	}
	if node.Info().Span != span {
		return fmt.Errorf("node must have span %+v", span)
	}
	return nil
}

func checkAmbiguityNode[N tree.Node](node N, span tree.Span, choices []N) error {
	if err := checkConstructedNode(node, span); err != nil {
		return err
	}
	if node.Info().Kind != tree.KindAmbiguity {
		return fmt.Errorf("ambiguity node must have kind %q", tree.KindAmbiguity)
	}
	for index, want := range choices {
		if got, ok := node.Child(index); !ok || got != tree.Node(want) {
			return fmt.Errorf("ambiguity alternative %d must preserve the supplied child", index)
		}
	}
	if _, ok := node.Child(len(choices)); ok {
		return fmt.Errorf("ambiguity node has extra alternatives")
	}
	return nil
}

func checkErrorNode(node tree.Node, span tree.Span) error {
	value := reflect.ValueOf(node)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return fmt.Errorf("error factory returned %T, expected a non-nil node pointer", node)
	}
	if info := node.Info(); info.Kind != tree.KindError || info.Span != span {
		return fmt.Errorf("error node must have kind %q and diagnostic span %+v", tree.KindError, span)
	}
	if _, ok := node.Child(0); ok {
		return fmt.Errorf("error node must be a leaf")
	}
	return nil
}

func (s *Session[N]) construct(result *output, end Read) (N, error) {
	// Recipes are recorded after their descendants. Mark reachable recipes in
	// reverse order, then invoke factories in the recorded order.
	live := make([]bool, len(s.recipes))
	var fileChildren []*recipe
	var pendingBuf [16]*output
	pending := pendingBuf[:0]
	if result != nil {
		pending = append(pending, result)
		for len(pending) > 0 {
			last := len(pending) - 1
			piece := pending[last]
			pending = pending[:last]
			switch piece.kind {
			case joinedOutput:
				pending = append(pending, piece.right, piece.left)
			case capturedOutput:
				if piece.left != nil {
					pending = append(pending, piece.left)
				}
			case nodeOutput:
				fileChildren = append(fileChildren, piece.recipe)
				live[piece.recipe.index] = true
			}
		}
	}

	plans := make([]buildPlan, len(s.recipes))
	planFields := make([]fieldPlan, 0, len(s.recipes)*2)
	planFieldNodes := make([]*recipe, 0, len(s.recipes))
	var nonContigTokens []Token
	var innerPendingBuf [16]*output
	innerPending := innerPendingBuf[:0]

	addTokens := func(plan *buildPlan, iv tokenInterval) {
		if iv.start == iv.end {
			return
		}
		if !plan.tokNonContig {
			if plan.tokStart == plan.tokEnd {
				plan.tokStart, plan.tokEnd = iv.start, iv.end
				return
			}
			if plan.tokEnd == iv.start {
				plan.tokEnd = iv.end
				return
			}
			bufStart := len(nonContigTokens)
			nonContigTokens = append(nonContigTokens, s.tokens[plan.tokStart:plan.tokEnd]...)
			nonContigTokens = append(nonContigTokens, s.tokens[iv.start:iv.end]...)
			plan.tokStart, plan.tokEnd = bufStart, len(nonContigTokens)
			plan.tokNonContig = true
			return
		}
		nonContigTokens = append(nonContigTokens, s.tokens[iv.start:iv.end]...)
		plan.tokEnd = len(nonContigTokens)
	}

	for i := len(s.recipes) - 1; i >= 0; i-- {
		if !live[i] {
			continue
		}
		plan := buildPlan{fieldsStart: len(planFields)}
		seg := s.recipes[i].output
		if seg != nil {
			pending = append(pending[:0], seg)
			for len(pending) > 0 {
				last := len(pending) - 1
				piece := pending[last]
				pending = pending[:last]
				switch piece.kind {
				case joinedOutput:
					pending = append(pending, piece.right, piece.left)
				case tokenOutput:
					addTokens(&plan, piece.tokens)
				case nodeOutput:
					nStart := len(planFieldNodes)
					planFieldNodes = append(planFieldNodes, piece.recipe)
					live[piece.recipe.index] = true
					planFields = append(planFields, fieldPlan{
						nodesStart: nStart, nodesEnd: nStart + 1, tokens: piece.tokens,
					})
				case capturedOutput:
					nStart := len(planFieldNodes)
					if piece.left != nil {
						innerPending = append(innerPending[:0], piece.left)
						for len(innerPending) > 0 {
							ilast := len(innerPending) - 1
							item := innerPending[ilast]
							innerPending = innerPending[:ilast]
							switch item.kind {
							case joinedOutput:
								innerPending = append(innerPending, item.right, item.left)
							case capturedOutput:
								if item.left != nil {
									innerPending = append(innerPending, item.left)
								}
							case tokenOutput:
								addTokens(&plan, item.tokens)
							case nodeOutput:
								planFieldNodes = append(planFieldNodes, item.recipe)
								live[item.recipe.index] = true
							}
						}
					}
					planFields = append(planFields, fieldPlan{
						name: piece.name, nodesStart: nStart, nodesEnd: len(planFieldNodes), tokens: piece.tokens,
					})
				}
			}
		}
		plan.fieldsEnd = len(planFields)
		plans[i] = plan
	}

	var zero N
	nodes := make([]N, len(s.recipes))
	allFields := make([]Field[N], 0, len(planFields))
	allFieldNodes := make([]N, 0, len(planFieldNodes))

	for i, r := range s.recipes {
		if !live[i] {
			continue
		}
		if r.problem != nil {
			node, err := s.engine.build.Error(r.slot, *r.problem)
			if err == nil {
				err = checkErrorNode(node, r.span)
			}
			if err != nil {
				return zero, fmt.Errorf("%w in recovery slot %q: %w", ErrBuild, r.slot, err)
			}
			nodes[i] = node
			continue
		}

		plan := plans[i]
		fStart := len(allFields)
		for _, field := range planFields[plan.fieldsStart:plan.fieldsEnd] {
			nStart := len(allFieldNodes)
			for _, child := range planFieldNodes[field.nodesStart:field.nodesEnd] {
				allFieldNodes = append(allFieldNodes, nodes[child.index])
			}
			nEnd := len(allFieldNodes)
			allFields = append(allFields, Field[N]{
				Name:   field.name,
				Nodes:  allFieldNodes[nStart:nEnd:nEnd],
				Tokens: TokenRange{field.tokens.from(s.tokens)},
			})
		}
		fEnd := len(allFields)
		fields := allFields[fStart:fEnd:fEnd]
		var planTokens []Token
		if plan.tokStart < plan.tokEnd {
			if plan.tokNonContig {
				planTokens = nonContigTokens[plan.tokStart:plan.tokEnd:plan.tokEnd]
			} else {
				planTokens = s.tokens[plan.tokStart:plan.tokEnd:plan.tokEnd]
			}
		}

		node, err := s.engine.build.Node(Build[N]{
			Slot: r.slot, Kind: r.kind, Span: r.span, Fields: fields,
			Tokens: TokenRange{planTokens},
		})
		if err != nil {
			return zero, fmt.Errorf("%w in slot %q: %w", ErrBuild, r.slot, err)
		}
		nodes[i] = node
	}

	span := tree.Span{Source: s.sourceID, Start: s.start, End: end.Next.Byte}
	root, err := s.engine.build.File(span, builtNodes(nodes, fileChildren), slices.Clone(end.Trailing))
	if err != nil {
		return zero, fmt.Errorf("%w building file: %w", ErrBuild, err)
	}
	if err := tree.Validate(root); err != nil {
		return zero, fmt.Errorf("%w validating file: %w", ErrBuild, err)
	}
	return root, nil
}

func builtNodes[N tree.Node](nodes []N, recipes []*recipe) []N {
	result := make([]N, 0, len(recipes))
	for _, child := range recipes {
		result = append(result, nodes[child.index])
	}
	return result
}

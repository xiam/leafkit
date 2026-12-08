package parser

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/xiam/leafkit/tree"
)

var (
	ErrStaleRevision = errors.New("parser edit: stale revision")
	ErrEditRange     = errors.New("parser edit: invalid byte range")
	ErrEditEncoding  = errors.New("parser edit: invalid UTF-8")
)

// Revision is an opaque process-local identity for one published buffer.
// Compare revisions for equality. A revision from another buffer is stale.
type Revision struct{ source tree.SourceID }

// Snapshot holds the immutable bytes and source identity of a buffer revision.
type Snapshot struct {
	id   tree.SourceID
	text string
}

func (s Snapshot) ID() tree.SourceID { return s.id }
func (s Snapshot) Text() string      { return s.text }

// Slice resolves a byte span in this snapshot, including empty spans.
func (s Snapshot) Slice(span tree.Span) (string, error) {
	if s.id == "" || !inRange(span, s.id, 0, len(s.text)) {
		return "", fmt.Errorf("parser edit: span outside snapshot: %+v", span)
	}
	return s.text[span.Start:span.End], nil
}

// Lookup implements tree.SourceLookup for this snapshot. It returns a copy.
func (s Snapshot) Lookup(id tree.SourceID) ([]byte, bool) {
	if s.id == "" || id != s.id {
		return nil, false
	}
	return []byte(s.text), true
}

// Edit replaces the half-open byte range [Start, End) of Base with Text.
type Edit struct {
	Base       Revision
	Start, End int
	Text       string
}

// EditBinding supplies a configured engine, fresh final source and initial
// state for a snapshot. Begin must use the snapshot ID and byte zero. The
// source and factories must use the snapshot bytes and coordinates.
type EditBinding[N tree.Node] func(Snapshot) (*Engine[N], Source, State, error)

// Diagnostic describes one completed recovery, including recoveries built by
// a custom Error factory.
type Diagnostic struct {
	Slot    string
	Problem Problem
}

// EditResult holds one immutable publication. Retain it to resolve the root's
// spans after future edits or after dropping the session.
type EditResult[N tree.Node] struct {
	snapshot    Snapshot
	root        N
	diagnostics []Diagnostic
}

func (r EditResult[N]) Revision() Revision { return Revision{r.snapshot.id} }
func (r EditResult[N]) Snapshot() Snapshot { return r.snapshot }
func (r EditResult[N]) Root() N            { return r.root }

// Diagnostics returns a detached copy in parser construction order. Shared
// recovery nodes in an ambiguity forest are built once.
func (r EditResult[N]) Diagnostics() []Diagnostic {
	result := slices.Clone(r.diagnostics)
	for index := range result {
		problem := &result[index].Problem
		problem.Expected = slices.Clone(problem.Expected)
		problem.Found.Token.Leading = slices.Clone(problem.Found.Token.Leading)
		problem.Skipped = slices.Clone(problem.Skipped)
		for i := range problem.Skipped {
			problem.Skipped[i].Leading = slices.Clone(problem.Skipped[i].Leading)
		}
	}
	return result
}

// EditSession holds one editable buffer. Open it with OpenEdit and use it by
// pointer. Current and Apply may run concurrently. Apply serializes calls to
// the binding and publishes after a complete parse.
type EditSession[N tree.Node] struct {
	bind    EditBinding[N]
	apply   sync.Mutex
	current atomic.Pointer[EditResult[N]]
}

var editSourceSerial atomic.Uint64

// OpenEdit parses initial UTF-8 text as complete input and publishes the first
// result. Syntax diagnostics are part of the result.
func OpenEdit[N tree.Node](initial string, bind EditBinding[N]) (*EditSession[N], error) {
	if !utf8.ValidString(initial) {
		return nil, ErrEditEncoding
	}
	if bind == nil {
		return nil, fmt.Errorf("%w: nil edit binding", ErrGrammar)
	}
	first, err := parseEdit(initial, bind)
	if err != nil {
		return nil, err
	}
	session := &EditSession[N]{bind: bind}
	session.current.Store(first)
	return session, nil
}

// Current returns the latest complete publication at the time of the call.
func (s *EditSession[N]) Current() EditResult[N] { return *s.current.Load() }

// Apply returns the new publication, or the same publication for a
// byte-identical replacement. On error it returns a zero result.
func (s *EditSession[N]) Apply(edit Edit) (EditResult[N], error) {
	s.apply.Lock()
	defer s.apply.Unlock()

	previous := s.Current()
	if edit.Base != previous.Revision() {
		return EditResult[N]{}, ErrStaleRevision
	}
	text := previous.Snapshot().Text()
	if edit.Start < 0 || edit.End < edit.Start || edit.End > len(text) ||
		!runeBoundary(text, edit.Start) || !runeBoundary(text, edit.End) {
		return EditResult[N]{}, ErrEditRange
	}
	if !utf8.ValidString(edit.Text) {
		return EditResult[N]{}, ErrEditEncoding
	}
	if text[edit.Start:edit.End] == edit.Text {
		return previous, nil
	}

	updated := strings.Join([]string{text[:edit.Start], edit.Text, text[edit.End:]}, "")
	next, err := parseEdit(updated, s.bind)
	if err != nil {
		return EditResult[N]{}, err
	}
	s.current.Store(next)
	return *next, nil
}

func runeBoundary(text string, at int) bool {
	return at == len(text) || utf8.RuneStart(text[at])
}

func parseEdit[N tree.Node](text string, bind EditBinding[N]) (*EditResult[N], error) {
	snapshot := Snapshot{
		id:   tree.SourceID("leafkit:edit:" + strconv.FormatUint(editSourceSerial.Add(1), 10)),
		text: text,
	}
	engine, source, initial, err := bind(snapshot)
	if err != nil {
		return nil, err
	}
	if engine == nil || engine.build.Error == nil {
		return nil, fmt.Errorf("%w: edit binding requires a configured engine", ErrGrammar)
	}

	// Wrap this copy so the caller can also use the configured engine outside
	// this parse. Both recognizers use the same recovery factory contract.
	runEngine := *engine
	result := &EditResult[N]{snapshot: snapshot}
	runEngine.build.Error = func(slot string, problem Problem) (N, error) {
		result.diagnostics = append(result.diagnostics, Diagnostic{Slot: slot, Problem: problem})
		return engine.build.Error(slot, problem)
	}
	run := runEngine.Start(source, initial)
	if run.err != nil {
		return nil, run.err
	}
	if run.sourceID != snapshot.ID() || run.start != 0 {
		return nil, fmt.Errorf("%w: edit source must begin at byte zero in %q", ErrSource, snapshot.ID())
	}
	root, status, err := run.Run()
	if err != nil {
		return nil, err
	}
	if status != Done {
		return nil, fmt.Errorf("%w: edit source paused on complete input", ErrSource)
	}
	if root.Info().Span != (tree.Span{Source: snapshot.ID(), End: len(text)}) {
		return nil, fmt.Errorf("%w: edit root must span the whole snapshot", ErrBuild)
	}
	result.root = root
	return result, nil
}

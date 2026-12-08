package parser_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	p "github.com/xiam/leafkit/parser"
	"github.com/xiam/leafkit/tree"
)

type editSource struct{ snapshot p.Snapshot }

func (s editSource) Begin() (tree.SourceID, p.Mark) { return s.snapshot.ID(), p.Mark{} }
func (editSource) DiscardBefore(int)                {}
func (s editSource) Read(mark p.Mark, _ p.Request) (p.Read, error) {
	text := s.snapshot.Text()
	if text == "pause" {
		return p.Read{Status: p.NeedInput}, nil
	}
	if mark.Byte == len(text) {
		return p.Read{Status: p.EndOfInput, Next: mark}, nil
	}
	token := p.Token{
		Kind: "word", Text: text, Span: tree.Span{Source: s.snapshot.ID(), End: len(text)},
	}
	if text == " ?" {
		token.Kind, token.Text, token.Span.Start = p.Invalid, "?", 1
		token.Leading = []p.Trivia{{Kind: "space", Span: tree.Span{Source: token.Span.Source, End: 1}}}
	}
	return p.Read{Status: p.TokenReady, Token: token, Next: p.Mark{Byte: len(text)}}, nil
}

var errBuildEdit = errors.New("test factory failure")
var errBindEdit = errors.New("test binding failure")

func testEditBinding(s p.Snapshot) (*p.Engine[tree.Node], p.Source, p.State, error) {
	if s.Text() == "unbound" {
		return nil, nil, "", errBindEdit
	}
	engine, err := p.Configure(p.Grammar{Start: "file", Rules: map[string]p.Rule{
		"file": p.Make("word", "word", p.Tok(p.Kind("word"))),
	}}, p.Builders[tree.Node]{
		Node: func(b p.Build[tree.Node]) (tree.Node, error) {
			token, _ := b.Tokens.At(0)
			return tree.NewValue(b.Kind, b.Span, token.Text), nil
		},
		Error: func(_ string, problem p.Problem) (tree.Node, error) {
			return tree.NewError(problem.Span, "custom diagnostic"), nil
		},
		File: func(span tree.Span, children []tree.Node, _ []p.Trivia) (tree.Node, error) {
			if s.Text() == "fail" {
				return nil, errBuildEdit
			}
			return tree.NewContainer("file", span, children...), nil
		},
	}, p.Limits{})
	return engine, editSource{s}, "", err
}

func TestEditFailureKeepsPublication(t *testing.T) {
	session, err := p.OpenEdit(" ?", testEditBinding)
	require.NoError(t, err)
	before := session.Current()
	other, err := p.OpenEdit(" ?", testEditBinding)
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		edit p.Edit
		err  error
	}{
		{"different session", p.Edit{Base: other.Current().Revision()}, p.ErrStaleRevision},
		{"negative start", p.Edit{Base: before.Revision(), Start: -1}, p.ErrEditRange},
		{"reversed", p.Edit{Base: before.Revision(), Start: 1}, p.ErrEditRange},
		{"past end", p.Edit{Base: before.Revision(), End: 3}, p.ErrEditRange},
		{"bad UTF-8", p.Edit{Base: before.Revision(), Text: "\xff"}, p.ErrEditEncoding},
		{"binding error", p.Edit{Base: before.Revision(), End: 2, Text: "unbound"}, errBindEdit},
		{"paused source", p.Edit{Base: before.Revision(), End: 2, Text: "pause"}, p.ErrSource},
		{"failed factory", p.Edit{Base: before.Revision(), End: 2, Text: "fail"}, p.ErrBuild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejected, err := session.Apply(tc.edit)
			require.ErrorIs(t, err, tc.err)
			require.Zero(t, rejected)
			require.Equal(t, before, session.Current())
		})
	}

	diagnostics := before.Diagnostics()
	require.Len(t, diagnostics, 1)
	require.Equal(t, "file", diagnostics[0].Slot)
	problem := diagnostics[0].Problem
	require.Equal(t, []p.Pattern{p.Kind("word")}, problem.Expected)
	require.Equal(t, "?", problem.Found.Token.Text)
	require.Len(t, problem.Skipped, 1)
	id := before.Snapshot().ID()

	start, end, err := tree.Positions(problem.Found.Token.Span, before.Snapshot().Lookup)
	require.NoError(t, err)
	require.Equal(t, tree.Position{Line: 1, Column: 2}, start)
	require.Equal(t, tree.Position{Line: 1, Column: 3}, end)
	bytes, ok := before.Snapshot().Lookup(id)
	require.True(t, ok)
	bytes[0] = '!'
	require.Equal(t, " ?", before.Snapshot().Text())

	problem.Expected[0] = p.Kind("changed")
	problem.Found.Token.Leading[0].Kind = "changed"
	problem.Skipped[0].Leading[0].Kind = "changed"
	problem.Skipped[0].Text = "changed"
	diagnostics[0].Slot = "changed"
	require.Equal(t, []p.Pattern{p.Kind("word")}, before.Diagnostics()[0].Problem.Expected)
	require.Equal(t, p.TokenKind("space"), before.Diagnostics()[0].Problem.Found.Token.Leading[0].Kind)
	require.Equal(t, p.TokenKind("space"), before.Diagnostics()[0].Problem.Skipped[0].Leading[0].Kind)
	require.Equal(t, "?", before.Diagnostics()[0].Problem.Skipped[0].Text)
	require.Equal(t, "file", before.Diagnostics()[0].Slot)

	repaired, err := session.Apply(p.Edit{Base: before.Revision(), End: 2, Text: "λ"})
	require.NoError(t, err)
	require.Equal(t, "λ", repaired.Snapshot().Text())
	require.Empty(t, repaired.Diagnostics())
	require.Equal(t, repaired, session.Current())
	require.NotEqual(t, id, repaired.Snapshot().ID())
	require.Len(t, before.Diagnostics(), 1)

	_, err = session.Apply(p.Edit{Base: before.Revision()})
	require.ErrorIs(t, err, p.ErrStaleRevision)
	for _, edit := range []p.Edit{
		{Base: repaired.Revision(), End: 1},
		{Base: repaired.Revision(), Start: 1, End: 2},
	} {
		_, err = session.Apply(edit)
		require.ErrorIs(t, err, p.ErrEditRange)
	}
	for _, edit := range []p.Edit{
		{Base: repaired.Revision(), End: 2, Text: "λ"},
		{Base: repaired.Revision(), Start: 2, End: 2},
	} {
		same, err := session.Apply(edit)
		require.NoError(t, err)
		require.Equal(t, repaired, same)
	}
	require.Equal(t, repaired, session.Current())
	_, err = p.OpenEdit("\xff", testEditBinding)
	require.ErrorIs(t, err, p.ErrEditEncoding)
}

func TestEditPublishesAtomically(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	session, err := p.OpenEdit("before", func(s p.Snapshot) (*p.Engine[tree.Node], p.Source, p.State, error) {
		if s.Text() == " ?" {
			close(entered)
			<-release
		}
		return testEditBinding(s)
	})
	require.NoError(t, err)
	before := session.Current()

	type outcome struct {
		result p.EditResult[tree.Node]
		err    error
	}
	first := make(chan outcome, 1)
	go func() {
		result, err := session.Apply(p.Edit{Base: before.Revision(), End: len("before"), Text: " ?"})
		first <- outcome{result, err}
	}()

	<-entered
	require.Equal(t, before, session.Current())
	second := make(chan error, 1)
	go func() {
		_, err := session.Apply(p.Edit{Base: before.Revision(), End: len("before"), Text: "lost"})
		second <- err
	}()
	unblock()

	after := <-first
	require.NoError(t, after.err)
	require.ErrorIs(t, <-second, p.ErrStaleRevision)
	require.Equal(t, after.result, session.Current())
	require.Equal(t, " ?", after.result.Snapshot().Text())
	require.Len(t, after.result.Diagnostics(), 1)
}

package sql_test

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	scan "github.com/xiam/bytescan"
	"github.com/xiam/bytescan/cursor"
	p "github.com/xiam/leafkit/parser"
	"github.com/xiam/leafkit/tests/sql/core"
	"github.com/xiam/leafkit/tests/sql/mysql"
	"github.com/xiam/leafkit/tests/sql/postgres"
	"github.com/xiam/leafkit/tests/sql/tsql"
	"github.com/xiam/leafkit/tree"
)

func TestQuoteEdits(t *testing.T) {
	const (
		where = "SELECT id FROM t WHERE v = "
		from  = "SELECT id FROM "
		order = " ORDER BY id"

		projection = `(sql:projection (sql:identifier (sql:name "id")))`
		table      = `(sql:table (sql:identifier (sql:name "t")))`
		comparison = `(sql:comparison (sql:identifier (sql:name "v")) (sql:operator "=") (leafkit:error))`

		partialWhere = "(sql:file (sql:select " + projection + " " + table + " " + comparison + "))"
		partialFrom  = "(sql:file (sql:select " + projection + " (leafkit:error)))"
	)
	for _, tc := range []struct {
		name                 string
		dialect              dialect
		prefix, body, closer string
		kind                 scan.TokenType
		value, partial, slot string
	}{
		{"postgres/apostrophe", dialects[1], where, "'can''t λ ORDER BY", "'", scan.TokenType(postgres.QuotedStringToken), "can't λ ORDER BY", partialWhere, "quoted-operand"},
		{"mysql/apostrophe", dialects[2], where, "'can''t λ ORDER BY", "'", scan.TokenType(core.StringToken), "can't λ ORDER BY", partialWhere, "quoted-operand"},
		{"tsql/apostrophe", dialects[3], where, "'can''t λ ORDER BY", "'", scan.TokenType(core.StringToken), "can't λ ORDER BY", partialWhere, "quoted-operand"},
		{"postgres/dollar", dialects[1], where, "$tag$λ $TAG$ $ta$ ORDER BY $tag X", "$tag$", scan.TokenType(postgres.DollarStringToken), "λ $TAG$ $ta$ ORDER BY $tag X", partialWhere, "quoted-operand"},
		{"mysql/backtick", dialects[2], from, "`a``b λ ORDER BY", "`", scan.TokenType(mysql.BacktickNameToken), "a`b λ ORDER BY", partialFrom, "quoted-table"},
		{"tsql/bracket", dialects[3], from, "[a]]b λ ORDER BY", "]", scan.TokenType(tsql.BracketNameToken), "a]b λ ORDER BY", partialFrom, "quoted-table"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := len(tc.prefix)
			closer := open + len(tc.body)
			original := tc.prefix + tc.body + tc.closer + order
			deleted := original[:closer] + original[closer+len(tc.closer):]
			restored := deleted[:closer] + tc.closer + deleted[closer:]
			require.Equal(t, original, restored)

			type region struct {
				kind       tree.Kind
				start, end int
			}
			var originalShape string
			var originalSpans []region
			for _, revision := range []struct {
				name, text string
				unfinished bool
			}{{"closed", original, false}, {"delete", deleted, true}, {"restore", restored, false}} {
				t.Run(revision.name, func(t *testing.T) {
					quoteEnd := closer + len(tc.closer)
					kind := tc.kind
					if revision.unfinished {
						quoteEnd = len(revision.text)
						kind = scan.TokenType(core.UnterminatedStringToken)
						if tc.slot == "quoted-table" {
							kind = scan.TokenType(core.UnterminatedNameToken)
						}
					}
					assertQuoteTokens(t, tc.dialect, revision.text, open, quoteEnd, kind, !revision.unfinished)
					var deletedSpans []region
					for _, chunked := range []bool{false, true} {
						root := parse(t, tc.dialect, revision.text, chunked)
						source := root.Info().Span.Source
						require.Equal(t, tree.Span{Source: source, End: len(revision.text)}, root.Info().Span)
						var spans []region
						var orders []tree.Span
						var quoted []string
						for n := range tree.Walk(root) {
							info := n.Info()
							require.Equal(t, source, info.Span.Source)
							spans = append(spans, region{info.Kind, info.Span.Start, info.Span.End})
							if info.Kind == core.OrderKind {
								orders = append(orders, info.Span)
							}
							if leaf, ok := n.(*core.Lexeme); ok && leaf.Quoted() {
								require.Equal(t, tree.Span{Source: source, Start: open, End: quoteEnd}, leaf.Range())
								require.Equal(t, revision.text[open:quoteEnd], leaf.Raw())
								quoted = append(quoted, leaf.Value())
							}
						}
						shape := core.Canonical(root)
						if revision.unfinished {
							require.Equal(t, tc.partial, shape)
							if !chunked {
								deletedSpans = spans
							}
							require.Equal(t, deletedSpans, spans)
							require.Empty(t, orders)
							require.Empty(t, quoted)
							problems := core.Diagnostics(root)
							require.Len(t, problems, 1)
							require.Equal(t, tc.slot, problems[0].Slot())
							problem := problems[0].Problem()
							require.Equal(t, tree.Span{Source: source, Start: open, End: open}, problem.Found.Point)
							require.Equal(t, tree.Span{Source: source, Start: open, End: quoteEnd}, problem.Found.Token.Span)
							require.Equal(t, tree.Span{Source: source, Start: open - 1, End: quoteEnd}, problem.Span)
							require.Equal(t, revision.text[open:], problem.Found.Token.Text)
							require.Equal(t, []p.Token{problem.Found.Token}, problem.Skipped)
							if tc.slot == "quoted-operand" {
								require.Equal(t, []string{"t"}, tableNames(root), "preceding table lost")
							}
							continue
						}
						require.Empty(t, core.Diagnostics(root))
						require.Equal(t, []string{tc.value}, quoted)
						require.Equal(t, []tree.Span{{Source: source, Start: len(revision.text) - len(" id"), End: len(revision.text)}}, orders)
						if revision.name == "closed" && !chunked {
							originalShape, originalSpans = shape, spans
						}
						require.Equal(t, originalShape, shape)
						require.Equal(t, originalSpans, spans)
					}
				})
			}
		})
	}
}

func assertQuoteTokens(t *testing.T, d dialect, text string, start, end int, kind scan.TokenType, ordered bool) {
	t.Helper()
	lexer := d.scanner(cursor.NewReader(strings.NewReader(text)))
	var count, orders, bys int
	for {
		token, err := lexer.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		startAt := token.Span().Start().ByteOffset()
		if startAt >= start && startAt < end {
			count++
			require.Equal(t, start, startAt)
			require.Equal(t, end, token.Span().End().ByteOffset())
			require.Equal(t, text[start:end], token.Text())
			require.Equal(t, kind, token.Type())
		}
		switch token.Type() {
		case scan.TokenType(core.Keyword("ORDER")):
			orders++
		case scan.TokenType(core.Keyword("BY")):
			bys++
		}
	}
	require.Equal(t, 1, count)
	wantClauses := 0
	if ordered {
		wantClauses = 1
	}
	require.Equal(t, wantClauses, orders)
	require.Equal(t, wantClauses, bys)
}

func TestQuoteBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name         string
		dialect      dialect
		quoted, tail string
		kind         p.TokenKind
		ordered      bool
	}{
		{"mysql CR", dialects[2], "'a'' ORDER BY", "\rORDER BY id", core.UnterminatedStringToken, true},
		{"tsql LF", dialects[3], "[a]] ORDER BY", "\nORDER BY id", core.UnterminatedNameToken, true},
		{"mysql backtick CRLF", dialects[2], "`a`` ORDER BY", "\r\nORDER BY id", core.UnterminatedNameToken, true},
		{"postgres multiline apostrophe", dialects[1], "'a''\r\nORDER BY", "", core.UnterminatedStringToken, false},
		{"postgres dollar NUL", dialects[1], "$tag$\nORDER BY $ta", "\x00 ORDER BY id", core.UnterminatedStringToken, true},
		{"string escaped closer at EOF", dialects[1], "'a''", "", core.UnterminatedStringToken, false},
		{"backtick escaped closer at EOF", dialects[2], "`a``", "", core.UnterminatedNameToken, false},
		{"bracket escaped closer at EOF", dialects[3], "[a]]", "", core.UnterminatedNameToken, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertQuoteTokens(t, tc.dialect, tc.quoted+tc.tail, 0, len(tc.quoted), scan.TokenType(tc.kind), tc.ordered)
		})
	}
}

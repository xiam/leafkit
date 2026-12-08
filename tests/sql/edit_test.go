package sql_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xiam/bytescan/cursor"
	adapter "github.com/xiam/leafkit/adapter/bytescan"
	p "github.com/xiam/leafkit/parser"
	"github.com/xiam/leafkit/tests/sql/core"
	"github.com/xiam/leafkit/tree"
)

func editBinding(d dialect) p.EditBinding[tree.Node] {
	return func(snapshot p.Snapshot) (*p.Engine[tree.Node], p.Source, p.State, error) {
		engine, err := d.engine(core.NewSnapshot(snapshot.ID(), snapshot.Text()))
		if err != nil {
			return nil, nil, "", err
		}
		cur := cursor.NewReader(strings.NewReader(snapshot.Text()))
		source, err := adapter.New(snapshot.ID(), d.scanner(cur), cur, p.Request{}, core.Trivia())
		return engine, source, "", err
	}
}

const editableSelect = "SELECT id FROM users ORDER BY id"

func TestSQLEditRevisions(t *testing.T) {
	const (
		before = "SELECT id FROM "
		after  = " ORDER BY id"
		prefix = "-- note\n"
		pasted = `"名"`

		incompleteTree = `(sql:file (sql:select (sql:projection (sql:identifier (sql:name "id"))) (leafkit:error) (sql:order (sql:identifier (sql:name "id")))))`
	)
	for _, d := range dialects[1:] {
		t.Run(d.name, func(t *testing.T) {
			session, err := p.OpenEdit(editableSelect, editBinding(d))
			require.NoError(t, err)
			first := session.Current()
			checkFreshSQL(t, d, first, editableSelect)

			var incomplete p.EditResult[tree.Node]
			seen := map[p.Revision]bool{first.Revision(): true}
			current := first
			for _, step := range []struct {
				name       string
				start, end int
				insert     string
				want       string
			}{
				{"delete table", len(before), len(before + "users"), "", before + after},
				{"restore table", len(before), len(before), "users", editableSelect},
				{"insert prefix", 0, 0, prefix, prefix + editableSelect},
				{"paste name", len(prefix + before), len(prefix + before + "users"), pasted, prefix + before + pasted + after},
				{"undo paste", len(prefix + before), len(prefix + before + pasted), "users", prefix + editableSelect},
				{"undo prefix", 0, len(prefix), "", editableSelect},
			} {
				t.Run(step.name, func(t *testing.T) {
					next, err := session.Apply(p.Edit{Base: current.Revision(), Start: step.start, End: step.end, Text: step.insert})
					require.NoError(t, err)
					current = next
					require.False(t, seen[next.Revision()])
					seen[next.Revision()] = true
					require.Equal(t, next, session.Current())
					checkFreshSQL(t, d, next, step.want)
					if step.name == "delete table" {
						incomplete = next
						require.Equal(t, incompleteTree, core.Canonical(next.Root()))
						diagnostics := next.Diagnostics()
						require.Len(t, diagnostics, 1)
						diagnostic := diagnostics[0]
						order := len(before + " ")
						point := tree.Span{Source: next.Snapshot().ID(), Start: order, End: order}
						require.Equal(t, "missing-table", diagnostic.Slot)
						require.Equal(t, point, diagnostic.Problem.Span)
						require.Equal(t, point, diagnostic.Problem.Found.Point)
						require.Equal(t, core.Keyword("ORDER"), diagnostic.Problem.Found.Token.Kind)
						require.Empty(t, diagnostic.Problem.Skipped)
						return
					}
					require.Empty(t, next.Diagnostics())
					if step.name == "insert prefix" || step.name == "paste name" {
						table := core.Tables(next.Root())[0].Name().Parts()[0]
						require.Equal(t, len(prefix+before), table.Range().Start)
						raw, err := next.Snapshot().Slice(table.Range())
						require.NoError(t, err)
						require.Equal(t, table.Raw(), raw)
						if step.name == "paste name" {
							require.Equal(t, "名", table.Value())
							require.Equal(t, pasted, raw)
						}
					}
				})
			}

			oldName := core.Tables(first.Root())[0].Name().Parts()[0]
			oldText, err := first.Snapshot().Slice(oldName.Range())
			require.NoError(t, err)
			require.Equal(t, "users", oldText)
			require.Equal(t, "users", oldName.Value())
			_, err = current.Snapshot().Slice(oldName.Range())
			require.Error(t, err)
			checkFreshSQL(t, d, first, editableSelect)
			checkFreshSQL(t, d, incomplete, before+after)
			require.Equal(t, incompleteTree, core.Canonical(incomplete.Root()))
		})
	}
}

func checkFreshSQL(t *testing.T, d dialect, result p.EditResult[tree.Node], text string) {
	t.Helper()
	require.Equal(t, text, result.Snapshot().Text())
	fresh := parse(t, d, text, false)
	require.Equal(t, core.Canonical(fresh), core.Canonical(result.Root()))

	type region struct {
		message    string
		kind       tree.Kind
		start, end int
		lexeme     tree.Span
		raw        string
		quoted     bool
	}
	regions := func(root tree.Node, id tree.SourceID) []region {
		var spans []region
		for node := range tree.Walk(root) {
			info := node.Info()
			require.Equal(t, id, info.Span.Source)
			item := region{kind: info.Kind, start: info.Span.Start, end: info.Span.End}
			if leaf, ok := node.(*core.Lexeme); ok {
				item.lexeme = leaf.Range()
				require.Equal(t, id, item.lexeme.Source)
				item.lexeme.Source = ""
				item.raw, item.quoted = leaf.Raw(), leaf.Quoted()
			}
			if diagnostic, ok := node.(*p.ErrorNode); ok {
				item.message = diagnostic.Message()
			}
			spans = append(spans, item)
		}
		return spans
	}
	id := fresh.Info().Span.Source
	require.NotEqual(t, id, result.Snapshot().ID())
	require.Equal(t, regions(fresh, id), regions(result.Root(), result.Snapshot().ID()))

	readDiagnostics := func(root tree.Node) []p.Diagnostic {
		var items []p.Diagnostic
		for _, node := range core.Diagnostics(root) {
			items = append(items, p.Diagnostic{Slot: node.Slot(), Problem: node.Problem()})
		}
		return items
	}
	require.Equal(t, normalizeDiagnostics(readDiagnostics(fresh)), normalizeDiagnostics(readDiagnostics(result.Root())))
	require.Equal(t, normalizeDiagnostics(readDiagnostics(fresh)), normalizeDiagnostics(result.Diagnostics()))
}

func normalizeDiagnostics(items []p.Diagnostic) []p.Diagnostic {
	if len(items) == 0 {
		return nil
	}
	stripSource := func(token *p.Token) {
		token.Span.Source = ""
		token.Leading = append([]p.Trivia(nil), token.Leading...)
		for i := range token.Leading {
			token.Leading[i].Span.Source = ""
		}
	}
	result := make([]p.Diagnostic, len(items))
	for i, item := range items {
		problem := item.Problem
		problem.Span.Source = ""
		problem.Found.Point.Source = ""
		stripSource(&problem.Found.Token)
		problem.Skipped = append([]p.Token(nil), problem.Skipped...)
		for j := range problem.Skipped {
			stripSource(&problem.Skipped[j])
		}
		result[i] = p.Diagnostic{Slot: item.Slot, Problem: problem}
	}
	return result
}

func Example_editSQL() {
	session, err := p.OpenEdit(editableSelect, editBinding(dialects[1]))
	if err != nil {
		panic(err)
	}
	before := session.Current()
	const start = len("SELECT id FROM ")
	after, err := session.Apply(p.Edit{Base: before.Revision(), Start: start, End: start + len("users")})
	if err != nil {
		panic(err)
	}
	diagnostic := after.Diagnostics()[0]
	oldTable := core.Tables(before.Root())[0]
	original, err := before.Snapshot().Slice(oldTable.Name().Parts()[0].Range())
	if err != nil {
		panic(err)
	}
	fmt.Printf("%s at byte %d\n", diagnostic.Slot, diagnostic.Problem.Span.Start)
	fmt.Println(original)
	// Output:
	// missing-table at byte 16
	// users
}

// BenchmarkApplySQL replaces the first projection with a different name on
// every iteration, alternating between equal-length inputs in the same session.
func BenchmarkApplySQL(b *testing.B) {
	const before = "SELECT "
	const after = " FROM users WHERE id = 1 ORDER BY id"
	for _, size := range []struct {
		name        string
		projections string
	}{
		{"short", "id"},
		{"long", "id" + strings.Repeat(", id", 99)},
	} {
		text := before + size.projections + after
		b.Run(fmt.Sprintf("%s-%dB", size.name, len(text)), func(b *testing.B) {
			session, err := p.OpenEdit(text, editBinding(dialects[1]))
			if err != nil {
				b.Fatal(err)
			}
			current := session.Current()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				replacement := "ix"
				if i%2 == 1 {
					replacement = "id"
				}
				current, err = session.Apply(p.Edit{
					Base: current.Revision(), Start: len(before), End: len(before) + len(replacement), Text: replacement,
				})
				if err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if len(current.Diagnostics()) != 0 {
				b.Fatal("expected valid SQL")
			}
		})
	}
}

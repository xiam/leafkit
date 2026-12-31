package bytescan

import (
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	scan "github.com/xiam/bytescan"
	"github.com/xiam/bytescan/cursor"
	"github.com/xiam/bytescan/rules/core"
	"github.com/xiam/leafkit/parser"
	"github.com/xiam/leafkit/tree"
)

func TestReplayFeedsKeepLiveReads(t *testing.T) {
	build := func(cur *cursor.Reader, _ struct{}, _ parser.Request) (scan.Source, func() struct{}, error) {
		lexer := scan.NewWithCursor(cur)
		lexer.MustAddRule("name", core.RuneRun(core.UnicodeLetter))
		lexer.MustAddRule("equals", core.Literal("="))
		return lexer, nil, nil
	}
	const id tree.SourceID = "assignments"
	for _, fixture := range []struct {
		language, input string
		ends            [4]int
	}{
		{"english", "color=red?", [4]int{5, 6, 9, 10}},
		{"arabic", "لون=أحمر؟", [4]int{6, 7, 15, 17}},
		{"japanese", "色=赤？", [4]int{3, 4, 7, 10}},
	} {
		t.Run(fixture.language, func(t *testing.T) {
			var want []parser.Token
			start := 0
			for i, kind := range []parser.TokenKind{"name", "equals", "name", parser.Invalid} {
				end := fixture.ends[i]
				want = append(want, parser.Token{
					Kind: kind, Text: fixture.input[start:end], Span: tree.Span{Source: id, Start: start, End: end},
				})
				start = end
			}
			require.Equal(t, len(fixture.input), start)

			run := func(t *testing.T, streamed bool) []parser.Token {
				t.Helper()
				available, sealed := len(fixture.input), !streamed
				if streamed {
					available = 0
				}
				src, err := NewReplay(id, func(offset int) io.Reader {
					return readerFunc(func(buf []byte) (int, error) {
						if offset == available {
							if sealed {
								return 0, io.EOF
							}
							return 0, scan.ErrMoreInput
						}
						n := copy(buf, fixture.input[offset:available])
						offset += n
						return n, nil
					})
				}, struct{}{}, build, Options{})
				require.NoError(t, err)
				_, mark := src.Begin()
				request := parser.Request{}
				var tokens []parser.Token
				readAvailable := func() {
					t.Helper()
					for {
						read, err := src.Read(mark, request)
						require.NoError(t, err)
						if sealed && read.Status == parser.EndOfInput {
							require.Equal(t, parser.Read{Status: parser.EndOfInput, Next: parser.Mark{Byte: mark.Byte}}, read)
							require.Equal(t, len(fixture.input), mark.Byte)
							require.Equal(t, read, requireRead(t, src, mark, request, parser.EndOfInput))
							return
						}
						if !sealed && read.Status == parser.NeedInput {
							require.Equal(t, parser.Read{Status: parser.NeedInput}, read)
							for range 3 {
								require.Equal(t, read, requireRead(t, src, mark, request, parser.NeedInput))
							}
							return
						}
						require.Equal(t, parser.TokenReady, read.Status)
						require.Less(t, len(tokens), len(want), "extra token after feeding %d bytes", available)
						require.Equal(t, want[len(tokens)], read.Token, "token after feeding %d bytes", available)
						require.Equal(t, read.Token.Span.End, read.Next.Byte)
						require.Greater(t, read.Next.Byte, mark.Byte)
						require.Equal(t, read, requireRead(t, src, mark, request, parser.TokenReady))
						tokens = append(tokens, read.Token)
						src.DiscardBefore(read.Next.Byte)
						_, err = src.Read(mark, request)
						require.Error(t, err, "discard should retire the earlier mark")
						mark = read.Next
					}
				}

				if streamed {
					// Every byte boundary includes cuts inside Arabic and Japanese runes.
					for cut := 0; cut <= len(fixture.input); cut++ {
						available = cut
						readAvailable()
					}
					sealed = true
				}
				readAvailable()
				require.Equal(t, want, tokens, "returned token data must survive discard")
				return tokens
			}

			whole := run(t, false)
			streamed := run(t, true)
			require.Equal(t, whole, streamed)
			t.Logf("%d bytes, %d tokens, %d open-read polls", len(fixture.input), len(want), 4*(len(fixture.input)+1))
		})
	}
}

package core

import (
	scan "github.com/xiam/bytescan"
	lex "github.com/xiam/bytescan/rules/core"
	p "github.com/xiam/leafkit/parser"
)

// StringRules accepts empty strings and treats doubled apostrophes as escapes.
// PostgreSQL permits line breaks in the body.
func StringRules(kind p.TokenKind, multiline bool) []LexRule {
	return doubledQuoteRules(kind, UnterminatedStringToken, '\'', '\'', multiline, true)
}

// QuotedNameRules requires a nonempty body and stops at a line break.
func QuotedNameRules(kind p.TokenKind, open, close rune) []LexRule {
	return doubledQuoteRules(kind, UnterminatedNameToken, open, close, false, false)
}

// The two rules share the same delimiter logic. Only one can accept at a
// given boundary, so a doubled escape never leaves a shorter accepted token.
func doubledQuoteRules(closed, unfinished p.TokenKind, open, close rune, multiline, allowEmpty bool) []LexRule {
	rule := func(unfinished bool) scan.Rule {
		var body, afterClose, firstClose scan.Rule
		lookPastClose := func(nonempty bool) scan.Rule {
			return func(s scan.Symbol) (scan.Rule, scan.State) {
				if !s.IsEOF() && s.Rune() == close {
					return body, scan.StateContinue
				}
				if unfinished || !(nonempty || allowEmpty) {
					return nil, scan.StateReject
				}
				return lex.PushBack(1, scan.StateAccept) // exclude the symbol after the closer
			}
		}
		afterClose, firstClose = lookPastClose(true), lookPastClose(false)
		scanBody := func(next scan.Rule) scan.Rule {
			return func(s scan.Symbol) (scan.Rule, scan.State) {
				r := s.Rune()
				if s.IsEOF() || !multiline && (r == '\r' || r == '\n') {
					if unfinished {
						return lex.PushBack(1, scan.StateAccept) // exclude EOF or the line break
					}
					return nil, scan.StateReject
				}
				if r == close {
					return next, scan.StateContinue
				}
				return body, scan.StateContinue
			}
		}
		body = scanBody(afterClose)
		first := scanBody(firstClose)
		return func(s scan.Symbol) (scan.Rule, scan.State) {
			if s.IsEOF() || s.Rune() != open {
				return nil, scan.StateReject
			}
			return first, scan.StateContinue
		}
	}
	return []LexRule{
		{Kind: scan.TokenType(closed), Rule: rule(false)},
		{Kind: scan.TokenType(unfinished), Rule: rule(true)},
	}
}

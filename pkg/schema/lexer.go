package schema

import (
	"fmt"
)

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokIdent
	tokLBrace
	tokRBrace
	tokLParen
	tokRParen
	tokColon
	tokEq
	tokPipe
	tokAmp
	tokMinus
	tokArrow
	tokHash
	tokStar
)

type token struct {
	kind tokenKind
	lit  string
	span Span
}

type lexer struct {
	src  string
	pos  int
	line int
	col  int
}

func newLexer(src string) *lexer {
	return &lexer{src: src, line: 1, col: 1}
}

func (l *lexer) peek() byte {
	if l.pos >= len(l.src) {
		return 0
	}
	return l.src[l.pos]
}

func (l *lexer) peekNext() byte {
	if l.pos+1 >= len(l.src) {
		return 0
	}
	return l.src[l.pos+1]
}

func (l *lexer) advance() {
	c := l.src[l.pos]
	l.pos++
	if c == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
}

func (l *lexer) skipSpaceAndComments() error {
	for l.pos < len(l.src) {
		c := l.peek()
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';':
			l.advance()
		case c == '/' && l.peekNext() == '/':
			for l.pos < len(l.src) && l.peek() != '\n' {
				l.advance()
			}
		case c == '/' && l.peekNext() == '*':
			startLine, startCol := l.line, l.col
			l.advance()
			l.advance()
			closed := false
			for l.pos < len(l.src) {
				if l.peek() == '*' && l.peekNext() == '/' {
					l.advance()
					l.advance()
					closed = true
					break
				}
				l.advance()
			}
			if !closed {
				return fmt.Errorf("%w: %d:%d: unterminated block comment", ErrSyntax, startLine, startCol)
			}
		default:
			return nil
		}
	}
	return nil
}

func (l *lexer) next() (token, error) {
	if err := l.skipSpaceAndComments(); err != nil {
		return token{}, err
	}
	if l.pos >= len(l.src) {
		return token{kind: tokEOF, span: Span{Line: l.line, Col: l.col}}, nil
	}

	sp := Span{Line: l.line, Col: l.col}
	c := l.peek()

	switch c {
	case '{':
		l.advance()
		return token{kind: tokLBrace, lit: "{", span: sp}, nil
	case '}':
		l.advance()
		return token{kind: tokRBrace, lit: "}", span: sp}, nil
	case '(':
		l.advance()
		return token{kind: tokLParen, lit: "(", span: sp}, nil
	case ')':
		l.advance()
		return token{kind: tokRParen, lit: ")", span: sp}, nil
	case ':':
		l.advance()
		return token{kind: tokColon, lit: ":", span: sp}, nil
	case '=':
		l.advance()
		return token{kind: tokEq, lit: "=", span: sp}, nil
	case '|':
		l.advance()
		return token{kind: tokPipe, lit: "|", span: sp}, nil
	case '&':
		l.advance()
		return token{kind: tokAmp, lit: "&", span: sp}, nil
	case '#':
		l.advance()
		return token{kind: tokHash, lit: "#", span: sp}, nil
	case '*':
		l.advance()
		return token{kind: tokStar, lit: "*", span: sp}, nil
	case '-':
		l.advance()
		if l.peek() == '>' {
			l.advance()
			return token{kind: tokArrow, lit: "->", span: sp}, nil
		}
		return token{kind: tokMinus, lit: "-", span: sp}, nil
	}

	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
		start := l.pos
		for l.pos < len(l.src) {
			ch := l.peek()
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
				l.advance()
			} else {
				break
			}
		}
		return token{kind: tokIdent, lit: l.src[start:l.pos], span: sp}, nil
	}

	return token{}, fmt.Errorf("%w: %d:%d: unexpected character %q", ErrSyntax, sp.Line, sp.Col, c)
}

func tokenize(src string) ([]token, error) {
	l := newLexer(src)
	var toks []token
	for {
		tok, err := l.next()
		if err != nil {
			return nil, err
		}
		toks = append(toks, tok)
		if tok.kind == tokEOF {
			return toks, nil
		}
	}
}

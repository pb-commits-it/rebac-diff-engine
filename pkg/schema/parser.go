package schema

import (
	"fmt"
)

type parser struct {
	toks []token
	pos  int
}

func (p *parser) cur() token {
	if p.pos >= len(p.toks) {
		return token{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *parser) consume() token {
	t := p.cur()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *parser) expect(kind tokenKind, desc string) (token, error) {
	t := p.cur()
	if t.kind != kind {
		return token{}, fmt.Errorf("%w: %d:%d: expected %s, got %q", ErrSyntax, t.span.Line, t.span.Col, desc, t.lit)
	}
	p.pos++
	return t, nil
}

// Parse lexes, parses, and validates a Zanzibar schema DSL document.
func Parse(src string) (*Schema, error) {
	if len(src) > MaxInputBytes {
		return nil, fmt.Errorf("%w: %d bytes > %d", ErrInputTooLarge, len(src), MaxInputBytes)
	}
	toks, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	s := &Schema{}
	for p.cur().kind != tokEOF {
		if len(s.Types) >= MaxTypes {
			t := p.cur()
			return nil, fmt.Errorf("%w: %d:%d: exceeded maximum type count %d", ErrSyntax, t.span.Line, t.span.Col, MaxTypes)
		}
		td, err := p.parseTypeDef()
		if err != nil {
			return nil, err
		}
		s.Types = append(s.Types, td)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (p *parser) parseTypeDef() (*TypeDef, error) {
	kw, err := p.expect(tokIdent, "keyword 'type'")
	if err != nil {
		return nil, err
	}
	if kw.lit != "type" && kw.lit != "definition" {
		return nil, fmt.Errorf("%w: %d:%d: expected 'type', got %q", ErrSyntax, kw.span.Line, kw.span.Col, kw.lit)
	}
	nameTok, err := p.expect(tokIdent, "type name")
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tokLBrace, "'{'"); err != nil {
		return nil, err
	}

	td := &TypeDef{
		Name: nameTok.lit,
		Span: kw.span,
	}

	for p.cur().kind != tokRBrace && p.cur().kind != tokEOF {
		memberKw, err := p.expect(tokIdent, "'relation' or 'permission'")
		if err != nil {
			return nil, err
		}
		switch memberKw.lit {
		case "relation":
			r, err := p.parseRelationDef(memberKw.span)
			if err != nil {
				return nil, err
			}
			td.Relations = append(td.Relations, r)
		case "permission":
			perm, err := p.parsePermissionDef(memberKw.span)
			if err != nil {
				return nil, err
			}
			td.Permissions = append(td.Permissions, perm)
		default:
			return nil, fmt.Errorf("%w: %d:%d: expected 'relation' or 'permission', got %q", ErrSyntax, memberKw.span.Line, memberKw.span.Col, memberKw.lit)
		}
	}

	if _, err := p.expect(tokRBrace, "'}'"); err != nil {
		return nil, err
	}
	return td, nil
}

func (p *parser) parseRelationDef(start Span) (*RelationDef, error) {
	nameTok, err := p.expect(tokIdent, "relation name")
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tokColon, "':'"); err != nil {
		return nil, err
	}

	var refs []SubjectTypeRef
	for {
		ref, err := p.parseSubjectTypeRef()
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
		if p.cur().kind != tokPipe {
			break
		}
		p.consume()
	}

	return &RelationDef{
		Name:         nameTok.lit,
		SubjectTypes: refs,
		Span:         start,
	}, nil
}

func (p *parser) parseSubjectTypeRef() (SubjectTypeRef, error) {
	typeTok, err := p.expect(tokIdent, "subject type name")
	if err != nil {
		return SubjectTypeRef{}, err
	}
	ref := SubjectTypeRef{
		Type: typeTok.lit,
		Span: typeTok.span,
	}
	switch p.cur().kind {
	case tokColon:
		p.consume()
		if _, err := p.expect(tokStar, "'*' after ':'"); err != nil {
			return SubjectTypeRef{}, err
		}
		ref.Wildcard = true
	case tokHash:
		p.consume()
		relTok, err := p.expect(tokIdent, "userset relation name after '#'")
		if err != nil {
			return SubjectTypeRef{}, err
		}
		ref.Relation = relTok.lit
	}
	return ref, nil
}

func (p *parser) parsePermissionDef(start Span) (*PermissionDef, error) {
	nameTok, err := p.expect(tokIdent, "permission name")
	if err != nil {
		return nil, err
	}
	if _, err = p.expect(tokEq, "'='"); err != nil {
		return nil, err
	}
	expr, err := p.parseUnion(1)
	if err != nil {
		return nil, err
	}
	return &PermissionDef{
		Name: nameTok.lit,
		Expr: expr,
		Span: start,
	}, nil
}

// Grammar precedence (lowest -> highest):
//   union       := intersectExcl ( '|' intersectExcl )*
//   intersectExcl := primary ( ('&' | '-') primary )*
//   primary     := '(' union ')' | ident '->' ident | ident

func (p *parser) parseUnion(depth int) (*RewriteExpr, error) {
	if depth > MaxASTDepth {
		t := p.cur()
		return nil, fmt.Errorf("%w: %d:%d: depth %d > %d", ErrMaxASTDepth, t.span.Line, t.span.Col, depth, MaxASTDepth)
	}
	left, err := p.parseIntersectExcl(depth)
	if err != nil {
		return nil, err
	}
	for p.cur().kind == tokPipe {
		op := p.consume()
		right, err := p.parseIntersectExcl(depth)
		if err != nil {
			return nil, err
		}
		left = &RewriteExpr{
			Kind:  RewriteUnion,
			Left:  left,
			Right: right,
			Span:  op.span,
		}
	}
	return left, nil
}

func (p *parser) parseIntersectExcl(depth int) (*RewriteExpr, error) {
	if depth > MaxASTDepth {
		t := p.cur()
		return nil, fmt.Errorf("%w: %d:%d: depth %d > %d", ErrMaxASTDepth, t.span.Line, t.span.Col, depth, MaxASTDepth)
	}
	left, err := p.parsePrimary(depth)
	if err != nil {
		return nil, err
	}
	for p.cur().kind == tokAmp || p.cur().kind == tokMinus {
		op := p.consume()
		right, err := p.parsePrimary(depth)
		if err != nil {
			return nil, err
		}
		kind := RewriteIntersection
		if op.kind == tokMinus {
			kind = RewriteExclusion
		}
		left = &RewriteExpr{
			Kind:  kind,
			Left:  left,
			Right: right,
			Span:  op.span,
		}
	}
	return left, nil
}

func (p *parser) parsePrimary(depth int) (*RewriteExpr, error) {
	if depth > MaxASTDepth {
		t := p.cur()
		return nil, fmt.Errorf("%w: %d:%d: depth %d > %d", ErrMaxASTDepth, t.span.Line, t.span.Col, depth, MaxASTDepth)
	}
	switch p.cur().kind {
	case tokLParen:
		p.consume()
		expr, err := p.parseUnion(depth + 1)
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tokRParen, "')'"); err != nil {
			return nil, err
		}
		return expr, nil
	case tokIdent:
		idTok := p.consume()
		if p.cur().kind == tokArrow {
			p.consume()
			compTok, err := p.expect(tokIdent, "computed relation name after '->'")
			if err != nil {
				return nil, err
			}
			return &RewriteExpr{
				Kind:     RewriteArrow,
				Tupleset: idTok.lit,
				Computed: compTok.lit,
				Span:     idTok.span,
			}, nil
		}
		return &RewriteExpr{
			Kind:     RewriteDirect,
			Relation: idTok.lit,
			Span:     idTok.span,
		}, nil
	default:
		t := p.cur()
		return nil, fmt.Errorf("%w: %d:%d: unexpected token %q in permission expression", ErrSyntax, t.span.Line, t.span.Col, t.lit)
	}
}

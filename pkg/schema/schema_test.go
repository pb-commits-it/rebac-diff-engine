package schema_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
)

const enterpriseDSL = `
// Enterprise ReBAC schema
type user {}

type group {
  relation member: user | group#member
  permission members = member
}

type organization {
  relation admin: user
  relation member: user | group#member
  relation guest: user
}

type folder {
  relation org: organization
  relation parent: folder
  relation owner: user
  relation editor: user | group#member
  relation viewer: user | group#member | user:*
  relation blocked: user | group#member

  permission edit = owner | editor | org->admin | parent->edit
  permission view = (edit | viewer | parent->view) - blocked
}

type document {
  relation parent: folder
  relation owner: user
  relation editor: user | group#member
  relation viewer: user | group#member | user:*
  relation blocked: user | group#member
  relation reviewer: user
  relation security_cleared: user | group#member

  permission edit = (owner | editor | parent->edit) - blocked
  permission view = (edit | viewer | parent->view) - blocked
  permission approve = reviewer & security_cleared - blocked
}
`

func TestParseEnterpriseSchemaAndJSONRoundTrip(t *testing.T) {
	s, err := schema.Parse(enterpriseDSL)
	if err != nil {
		t.Fatalf("Parse(enterpriseDSL) failed: %v", err)
	}
	if len(s.Types) != 5 {
		t.Fatalf("got %d types, want 5", len(s.Types))
	}
	doc := s.Type("document")
	if doc == nil {
		t.Fatal("missing type document")
	}
	approve := doc.Permission("approve")
	if approve == nil {
		t.Fatal("missing permission approve")
	}
	// Precedence: left-associative & and - tighter than | -> ((reviewer & security_cleared) - blocked)
	if approve.Expr.Kind != schema.RewriteExclusion {
		t.Fatalf("approve root kind = %v, want RewriteExclusion", approve.Expr.Kind)
	}
	if approve.Expr.Left.Kind != schema.RewriteIntersection {
		t.Fatalf("approve left kind = %v, want RewriteIntersection", approve.Expr.Left.Kind)
	}
	if approve.Span.Line == 0 || approve.Span.Col == 0 {
		t.Fatalf("expected non-zero span on permission, got %+v", approve.Span)
	}

	// Leopard eligibility: group#member and group#members are pure direct/union; folder#view has exclusion -> not eligible
	elig := s.LeopardEligible()
	if !elig[schema.NodeRef{Type: "group", Name: "member"}] {
		t.Errorf("expected group#member to be Leopard-eligible")
	}
	if !elig[schema.NodeRef{Type: "group", Name: "members"}] {
		t.Errorf("expected group#members to be Leopard-eligible")
	}
	if elig[schema.NodeRef{Type: "folder", Name: "view"}] {
		t.Errorf("expected folder#view NOT to be Leopard-eligible (uses exclusion/arrow)")
	}
	if elig[schema.NodeRef{Type: "document", Name: "approve"}] {
		t.Errorf("expected document#approve NOT to be Leopard-eligible (uses intersection/exclusion)")
	}

	// JSON IR round-trip
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	s2, err := schema.ParseJSON(raw)
	if err != nil {
		t.Fatalf("ParseJSON failed: %v", err)
	}
	if s.Format() != s2.Format() {
		t.Fatalf("format mismatch after JSON round-trip:\n--- s ---\n%s\n--- s2 ---\n%s", s.Format(), s2.Format())
	}
}

func TestOperatorPrecedence(t *testing.T) {
	src := `
type user {}
type doc {
  relation a: user
  relation b: user
  relation c: user
  relation d: user
  permission p1 = a | b & c - d
  permission p2 = (a | b) & (c - d)
}
`
	s, err := schema.Parse(src)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	p1 := s.Type("doc").Permission("p1").Expr
	// | is lowest, & and - are left-associative at higher precedence -> a | ((b & c) - d)
	if p1.Kind != schema.RewriteUnion || p1.Right.Kind != schema.RewriteExclusion || p1.Right.Left.Kind != schema.RewriteIntersection {
		t.Fatalf("unexpected precedence AST for p1: %s", p1.String())
	}
	p2 := s.Type("doc").Permission("p2").Expr
	if p2.Kind != schema.RewriteIntersection || p2.Left.Kind != schema.RewriteUnion || p2.Right.Kind != schema.RewriteExclusion {
		t.Fatalf("unexpected precedence AST for p2: %s", p2.String())
	}
}

func TestFailClosedValidation(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr error
	}{
		{
			name: "direct_negative_cycle",
			src: `
type user {}
type doc {
  relation a: user
  permission p = a - p
}`,
			wantErr: schema.ErrNegativeCycle,
		},
		{
			name: "indirect_negative_cycle",
			src: `
type user {}
type doc {
  relation a: user
  permission p1 = p2
  permission p2 = a - p1
}`,
			wantErr: schema.ErrNegativeCycle,
		},
		{
			name: "cross_type_userset_negative_cycle",
			src: `
type user {}
type group {
  relation member: user | group#denied
  relation banned: user | group#member
  permission denied = member - banned
}`,
			wantErr: schema.ErrNegativeCycle,
		},
		{
			name: "cross_type_arrow_negative_cycle",
			src: `
type user {}
type folder {
  relation parent: folder
  relation base: user
  permission view = base - parent->view
}`,
			wantErr: schema.ErrNegativeCycle,
		},
		{
			name: "wildcard_tupleset_on_arrow",
			src: `
type user {}
type folder {
  relation viewer: user
}
type doc {
  relation parent: folder | folder:*
  permission view = parent->viewer
}`,
			wantErr: schema.ErrInvalidTupleset,
		},
		{
			name: "userset_tupleset_on_arrow",
			src: `
type user {}
type folder {
  relation viewer: user
  relation sub: user
}
type doc {
  relation parent: folder#sub
  permission view = parent->viewer
}`,
			wantErr: schema.ErrInvalidTupleset,
		},
		{
			name: "permission_as_arrow_tupleset",
			src: `
type user {}
type folder {
  relation viewer: user
}
type doc {
  relation p_rel: folder
  permission p_perm = p_rel
  permission view = p_perm->viewer
}`,
			wantErr: schema.ErrInvalidTupleset,
		},
		{
			name: "unknown_subject_type",
			src: `
type doc {
  relation viewer: ghost
}`,
			wantErr: schema.ErrUnknownReference,
		},
		{
			name: "unknown_userset_relation",
			src: `
type user {}
type group {
  relation member: user
}
type doc {
  relation viewer: group#nonexistent
}`,
			wantErr: schema.ErrUnknownReference,
		},
		{
			name: "duplicate_member_name",
			src: `
type user {}
type doc {
  relation view: user
  permission view = view
}`,
			wantErr: schema.ErrDuplicateName,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := schema.Parse(tc.src)
			if err == nil {
				t.Fatalf("expected error %v, got nil", tc.wantErr)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestBoundsAndDeadArrowDetection(t *testing.T) {
	// Input > 4 MiB rejected
	huge := strings.Repeat(" ", (4<<20)+16)
	if _, err := schema.Parse(huge); !errors.Is(err, schema.ErrInputTooLarge) {
		t.Fatalf("expected ErrInputTooLarge, got %v", err)
	}

	// Nesting depth > 64 rejected
	deep := "type user {}\ntype doc {\n  relation a: user\n  permission p = " +
		strings.Repeat("(", 70) + "a" + strings.Repeat(")", 70) + "\n}\n"
	if _, err := schema.Parse(deep); !errors.Is(err, schema.ErrMaxASTDepth) {
		t.Fatalf("expected ErrMaxASTDepth, got %v", err)
	}

	// Flat 70-term union chain MUST succeed (consistent depth accounting between parser & validator).
	var rels, terms []string
	for i := 0; i < 70; i++ {
		name := "r" + string(rune('a'+(i/26))) + string(rune('a'+(i%26)))
		rels = append(rels, "  relation "+name+": user")
		terms = append(terms, name)
	}
	flatSrc := "type user {}\ntype doc {\n" + strings.Join(rels, "\n") + "\n  permission p = " + strings.Join(terms, " | ") + "\n}\n"
	if _, err := schema.Parse(flatSrc); err != nil {
		t.Fatalf("flat 70-term union unexpectedly failed: %v", err)
	}

	// Dead arrow recorded cleanly
	deadArrowSrc := `
type user {}
type folder {
  relation owner: user
}
type doc {
  relation parent: folder
  permission view = parent->nonexistent_perm
}
`
	s, err := schema.Parse(deadArrowSrc)
	if err != nil {
		t.Fatalf("Parse(deadArrowSrc) failed: %v", err)
	}
	if len(s.DeadArrows()) != 1 {
		t.Fatalf("expected 1 dead arrow, got %+v", s.DeadArrows())
	}

	// Leopard eligibility transitively excludes relation referencing non-monotone userset
	nonMono := `
type user {}
type team {
  relation member: user
  relation suspended: user
  permission active = member - suspended
}
type group {
  relation member: user | team#active
}
`
	s2, err := schema.Parse(nonMono)
	if err != nil {
		t.Fatalf("Parse(nonMono) failed: %v", err)
	}
	if s2.LeopardEligible()[schema.NodeRef{Type: "group", Name: "member"}] {
		t.Fatal("group#member referencing team#active (exclusion) MUST NOT be Leopard-eligible")
	}
}

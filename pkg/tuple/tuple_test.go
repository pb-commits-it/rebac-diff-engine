package tuple_test

import (
	"strings"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

func TestParseCanonicalAndRoundTrip(t *testing.T) {
	cases := []struct {
		input   string
		objType string
		objID   string
		rel     string
		sType   string
		sID     string
		sRel    string
		wild    bool
		userset bool
	}{
		{"group:eng#member@user:alice", "group", "eng", "member", "user", "alice", "", false, false},
		{"doc:1#viewer@group:eng#member", "doc", "1", "viewer", "group", "eng", "member", false, true},
		{"doc:q4/plan.md#viewer@user:*", "doc", "q4/plan.md", "viewer", "user", "*", "", true, false},
		{"doc:org:2026:1#owner@service_account:ci-bot", "doc", "org:2026:1", "owner", "service_account", "ci-bot", "", false, false},
	}

	for _, tc := range cases {
		got, err := tuple.Parse(tc.input)
		if err != nil {
			t.Fatalf("Parse(%q) unexpected error: %v", tc.input, err)
		}
		if got.Object.Type != tc.objType || got.Object.ID != tc.objID || got.Relation != tc.rel ||
			got.Subject.Type != tc.sType || got.Subject.ID != tc.sID || got.Subject.Relation != tc.sRel {
			t.Fatalf("Parse(%q) = %+v, mismatch", tc.input, got)
		}
		if got.Subject.IsWildcard() != tc.wild {
			t.Fatalf("Parse(%q) IsWildcard = %v, want %v", tc.input, got.Subject.IsWildcard(), tc.wild)
		}
		if got.Subject.IsUserset() != tc.userset {
			t.Fatalf("Parse(%q) IsUserset = %v, want %v", tc.input, got.Subject.IsUserset(), tc.userset)
		}
		if got.String() != tc.input {
			t.Fatalf("round-trip mismatch: got %q, want %q", got.String(), tc.input)
		}
	}
}

func TestParseRejectsMalformedAndInjection(t *testing.T) {
	bad := []string{
		"",
		"doc:1#viewer",
		"doc:1@user:alice",
		"doc:*#viewer@user:alice",               // wildcard object illegal
		"doc:1#viewer@user:*#member",            // wildcard userset illegal
		"Doc:1#viewer@user:alice",               // uppercase type illegal
		"doc:1#Viewer@user:alice",               // uppercase relation illegal
		"doc:1#viewer@user:ali ce",              // whitespace illegal
		"doc:1#viewer@user:alice\x00",           // NUL illegal
		"doc:1#viewer@user:alice\xff\xfe",       // invalid UTF-8 illegal
		"doc:1#viewer@user:alice\n",             // control char illegal
		"doc:1#viewer@user:alice#member#extra",  // extra hash
		"doc:1#viewer@group:eng#member@extra:1", // multi-@ not allowed in strict Parse
		"doc:" + strings.Repeat("a", 513) + "#viewer@user:alice",
		strings.Repeat("a", 257) + ":1#viewer@user:alice",
	}

	for _, s := range bad {
		if _, err := tuple.Parse(s); err == nil {
			t.Errorf("Parse(%q) expected error, got nil", s)
		}
	}
}

func TestParseChainShorthand(t *testing.T) {
	// Spec seed chain: user:alice#member@group:eng#viewer@doc:1
	got, err := tuple.ParseChain("user:alice#member@group:eng#viewer@doc:1")
	if err != nil {
		t.Fatalf("ParseChain failed: %v", err)
	}
	want := []string{
		"group:eng#member@user:alice",
		"doc:1#viewer@group:eng#member",
	}
	if len(got) != len(want) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("hop %d = %q, want %q", i, got[i].String(), want[i])
		}
	}

	// 3-hop chain
	got3, err := tuple.ParseChain("user:alice#member@group:sub#member@group:eng#viewer@doc:42")
	if err != nil {
		t.Fatalf("3-hop ParseChain failed: %v", err)
	}
	want3 := []string{
		"group:sub#member@user:alice",
		"group:eng#member@group:sub#member",
		"doc:42#viewer@group:eng#member",
	}
	if len(got3) != len(want3) {
		t.Fatalf("len(got3) = %d, want %d", len(got3), len(want3))
	}
	for i := range want3 {
		if got3[i].String() != want3[i] {
			t.Errorf("3-hop %d = %q, want %q", i, got3[i].String(), want3[i])
		}
	}

	// Single-@ canonical tuple also works in ParseChain
	single, err := tuple.ParseChain("doc:1#viewer@user:bob")
	if err != nil || len(single) != 1 || single[0].String() != "doc:1#viewer@user:bob" {
		t.Fatalf("single-@ ParseChain unexpected: %v, err=%v", single, err)
	}

	// Trailing relation on terminal target must fail
	if _, err := tuple.ParseChain("user:alice#member@group:eng#viewer@doc:1#bad"); err == nil {
		t.Fatalf("expected error for terminal relation in chain")
	}
}

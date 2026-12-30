package leopard_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/leopard"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const groupSchemaDSL = `
type user {}

type group {
  relation member: user | user:* | group#member
  permission members = member
}

type doc {
  relation viewer: user | group#member | group#members
}
`

func mustT(t *testing.T, s string) tuple.Tuple {
	t.Helper()
	tup, err := tuple.Parse(s)
	if err != nil {
		t.Fatalf("parse tuple %q: %v", s, err)
	}
	return tup
}

func TestLeopardDeepHierarchyWildcardCycleDeleteAndRing(t *testing.T) {
	ctx := context.Background()
	s, err := schema.Parse(groupSchemaDSL)
	if err != nil {
		t.Fatalf("schema.Parse: %v", err)
	}
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()

	// Build 10-level nested group chain + diamond + cycle + wildcard group.
	var writes []tuple.Tuple
	writes = append(writes, mustT(t, "group:g0#member@user:alice"))
	for i := 1; i <= 10; i++ {
		writes = append(writes, mustT(t, fmt.Sprintf("group:g%d#member@group:g%d#member", i, i-1)))
	}
	// Diamond path g0 -> g_alt -> g10
	writes = append(writes,
		mustT(t, "group:g_alt#member@group:g0#member"),
		mustT(t, "group:g10#member@group:g_alt#member"),
		// Cycle g_cyc1 <-> g_cyc2 with bob inside g_cyc1
		mustT(t, "group:g_cyc1#member@group:g_cyc2#member"),
		mustT(t, "group:g_cyc2#member@group:g_cyc1#member"),
		mustT(t, "group:g_cyc1#member@user:bob"),
		// Wildcard group
		mustT(t, "group:public#member@user:*"),
		mustT(t, "group:public_parent#member@group:public#member"),
	)
	if _, err = st.WriteTuples(ctx, writes, nil); err != nil {
		t.Fatalf("WriteTuples: %v", err)
	}

	idx := leopard.NewIndex(s)
	tx1, err := st.BeginRead(ctx)
	if err != nil {
		t.Fatalf("BeginRead: %v", err)
	}
	snap1, err := idx.SnapshotFor(ctx, tx1)
	if err != nil {
		t.Fatalf("SnapshotFor: %v", err)
	}
	_ = tx1.Close()

	// Alice reaches g10#member AND schema-implied permission g10#members across 10 hops.
	alice := tuple.SubjectRef{Type: "user", ID: "alice"}
	if !snap1.HasMembership(alice, leopard.UsersetKey{Type: "group", ID: "g10", Rel: "member"}) {
		t.Fatal("alice must transitively belong to group:g10#member")
	}
	if !snap1.HasMembership(alice, leopard.UsersetKey{Type: "group", ID: "g10", Rel: "members"}) {
		t.Fatal("alice must transitively belong to permission group:g10#members")
	}
	// Reflexive userset query: group:g0#member is in group:g10#member and in itself.
	g0Subj := tuple.SubjectRef{Type: "group", ID: "g0", Relation: "member"}
	if !snap1.HasMembership(g0Subj, leopard.UsersetKey{Type: "group", ID: "g10", Rel: "member"}) {
		t.Fatal("userset group:g0#member must transitively belong to group:g10#member")
	}
	if !snap1.HasMembership(g0Subj, leopard.UsersetKey{Type: "group", ID: "g0", Rel: "member"}) {
		t.Fatal("reflexive userset group:g0#member must belong to itself")
	}
	// Cycle closure: bob reaches g_cyc2#member.
	bob := tuple.SubjectRef{Type: "user", ID: "bob"}
	if !snap1.HasMembership(bob, leopard.UsersetKey{Type: "group", ID: "g_cyc2", Rel: "member"}) {
		t.Fatal("bob must reach g_cyc2#member across cycle")
	}
	// Wildcard transitive membership: any user reaches group:public_parent#member.
	charlie := tuple.SubjectRef{Type: "user", ID: "charlie"}
	if !snap1.HasMembership(charlie, leopard.UsersetKey{Type: "group", ID: "public_parent", Rel: "member"}) {
		t.Fatal("wildcard user:* must grant charlie membership in group:public_parent#member")
	}

	// Delete one diamond arm (g9 -> g10): alice MUST STILL belong to g10 via g_alt!
	if _, err = st.WriteTuples(ctx, nil, []tuple.Tuple{mustT(t, "group:g10#member@group:g9#member")}); err != nil {
		t.Fatalf("delete diamond arm: %v", err)
	}
	tx2, _ := st.BeginRead(ctx)
	snap2, err := idx.SnapshotFor(ctx, tx2)
	_ = tx2.Close()
	if err != nil {
		t.Fatalf("SnapshotFor rev 2: %v", err)
	}
	if !snap2.HasMembership(alice, leopard.UsersetKey{Type: "group", ID: "g10", Rel: "member"}) {
		t.Fatal("deleting one diamond arm must NOT drop alice from g10#member")
	}

	// Delete second diamond arm (g_alt -> g10): alice MUST now lose g10#member, while snap1 stays immutable!
	if _, err = st.WriteTuples(ctx, nil, []tuple.Tuple{mustT(t, "group:g10#member@group:g_alt#member")}); err != nil {
		t.Fatalf("delete second diamond arm: %v", err)
	}
	tx3, _ := st.BeginRead(ctx)
	snap3, err := idx.SnapshotFor(ctx, tx3)
	_ = tx3.Close()
	if err != nil {
		t.Fatalf("SnapshotFor rev 3: %v", err)
	}
	if snap3.HasMembership(alice, leopard.UsersetKey{Type: "group", ID: "g10", Rel: "member"}) {
		t.Fatal("alice should no longer belong to g10#member after both diamond arms deleted")
	}
	if !snap1.HasMembership(alice, leopard.UsersetKey{Type: "group", ID: "g10", Rel: "member"}) {
		t.Fatal("historical immutable snap1 was mutated by later delete!")
	}

	// Concurrent snapshot reads & writes under -race (also advances past 16-rev ring).
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		_, err := st.WriteTuples(ctx, []tuple.Tuple{
			mustT(t, fmt.Sprintf("group:r%d#member@user:u%d", i, i)),
		}, nil)
		if err != nil {
			t.Fatalf("write rev bump %d: %v", i, err)
		}
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			rtx, rErr := st.BeginRead(ctx)
			if rErr != nil {
				return
			}
			defer func() { _ = rtx.Close() }()
			snap, sErr := idx.SnapshotFor(ctx, rtx)
			if sErr == nil && snap != nil {
				_ = snap.HasMembership(tuple.SubjectRef{Type: "user", ID: fmt.Sprintf("u%d", k)}, leopard.UsersetKey{Type: "group", ID: fmt.Sprintf("r%d", k), Rel: "member"})
			}
		}(i)
	}
	wg.Wait()
}

func TestLeopardIncrementalInsertMatchesFullRebuild(t *testing.T) {
	ctx := context.Background()
	s, err := schema.Parse(groupSchemaDSL)
	if err != nil {
		t.Fatalf("schema.Parse: %v", err)
	}
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()

	// Initial seed
	_, _ = st.WriteTuples(ctx, []tuple.Tuple{
		mustT(t, "group:g0#member@user:alice"),
		mustT(t, "group:g1#member@group:g0#member"),
	}, nil)

	idxInc := leopard.NewIndex(s)
	tx, _ := st.BeginRead(ctx)
	_, err = idxInc.WarmSnapshotFor(ctx, tx)
	_ = tx.Close()
	if err != nil {
		t.Fatalf("WarmSnapshotFor initial: %v", err)
	}

	// Perform incremental leaf + group edge inserts (no deletes)
	_, _ = st.WriteTuples(ctx, []tuple.Tuple{
		mustT(t, "group:g2#member@group:g1#member"),
		mustT(t, "group:g0#member@user:bob"),
		mustT(t, "group:g3#member@group:g2#member"),
	}, nil)

	tx2, _ := st.BeginRead(ctx)
	snapInc, err := idxInc.WarmSnapshotFor(ctx, tx2)
	if err != nil {
		_ = tx2.Close()
		t.Fatalf("incremental WarmSnapshotFor: %v", err)
	}

	// Build a fresh full-rebuild index on the exact same snapshot and compare every query.
	idxFull := leopard.NewIndex(s)
	snapFull, err := idxFull.WarmSnapshotFor(ctx, tx2)
	_ = tx2.Close()
	if err != nil {
		t.Fatalf("full WarmSnapshotFor: %v", err)
	}

	subjs := []tuple.SubjectRef{
		{Type: "user", ID: "alice"},
		{Type: "user", ID: "bob"},
		{Type: "group", ID: "g0", Relation: "member"},
		{Type: "group", ID: "g0", Relation: "members"},
	}
	targets := []leopard.UsersetKey{
		{Type: "group", ID: "g0", Rel: "member"},
		{Type: "group", ID: "g3", Rel: "member"},
		{Type: "group", ID: "g3", Rel: "members"},
	}
	for _, subj := range subjs {
		for _, tgt := range targets {
			gotI := snapInc.HasMembership(subj, tgt)
			gotF := snapFull.HasMembership(subj, tgt)
			if gotI != gotF {
				t.Fatalf("incremental vs full mismatch on (%s -> %+v): inc=%v full=%v", subj, tgt, gotI, gotF)
			}
		}
	}
}

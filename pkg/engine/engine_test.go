package engine_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/engine"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const testSchemaDSL = `
type user {}
type service_account {}

type group {
  relation member: user | user:* | group#member
  permission members = member
}

type folder {
  relation parent: folder
  relation editor: user | group#member
  relation viewer: user | group#member | user:*
  relation blocked: user | group#member

  permission view = (editor | viewer | parent->view) - blocked
}

type doc {
  relation parent: folder
  relation owner: user
  relation editor: user | group#member
  relation viewer: user | group#member | user:*
  relation blocked: user | group#member
  relation reviewer: user
  relation cleared: user | group#member

  permission edit = (owner | editor) - blocked
  permission view = (edit | viewer | parent->view) - blocked
  permission approve = reviewer & cleared - blocked
}
`

func mustParseTuple(t *testing.T, s string) tuple.Tuple {
	t.Helper()
	tup, err := tuple.Parse(s)
	if err != nil {
		t.Fatalf("parse tuple %q: %v", s, err)
	}
	return tup
}

func TestEngineCheckExpandExplainAndRestrictions(t *testing.T) {
	ctx := context.Background()
	s, err := schema.Parse(testSchemaDSL)
	if err != nil {
		t.Fatalf("schema.Parse: %v", err)
	}
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()

	_, err = st.WriteTuples(ctx, []tuple.Tuple{
		mustParseTuple(t, "group:eng#member@user:alice"),
		mustParseTuple(t, "group:all_eng#member@group:eng#member"),
		mustParseTuple(t, "folder:f1#viewer@group:all_eng#member"),
		mustParseTuple(t, "doc:d1#parent@folder:f1"),
		mustParseTuple(t, "doc:d1#reviewer@user:alice"),
		mustParseTuple(t, "doc:d1#cleared@group:all_eng#member"),
		// Stored tuple disallowed by schema (service_account is NOT permitted on doc#viewer)
		mustParseTuple(t, "doc:d1#viewer@service_account:bot1"),
		// Blocked user bob even though doc:d2 has user:* wildcard
		mustParseTuple(t, "doc:d2#viewer@user:*"),
		mustParseTuple(t, "doc:d2#blocked@user:bob"),
	}, nil)
	if err != nil {
		t.Fatalf("WriteTuples: %v", err)
	}

	eng := engine.New(s, st, engine.Config{})

	// Alice views doc:d1 via folder:f1 -> group:all_eng -> group:eng -> alice
	res, err := eng.Check(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d1"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
	})
	if err != nil || !res.Allowed {
		t.Fatalf("alice view doc:d1 = (%+v, %v), want allowed", res, err)
	}

	// Alice approves doc:d1 (reviewer & cleared - blocked)
	res, err = eng.Check(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d1"},
		Relation: "approve",
		Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
	})
	if err != nil || !res.Allowed {
		t.Fatalf("alice approve doc:d1 = (%+v, %v), want allowed", res, err)
	}

	// Active schema restriction: service_account:bot1 MUST be ignored on doc#viewer!
	res, err = eng.Check(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d1"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "service_account", ID: "bot1"},
	})
	if err != nil || res.Allowed {
		t.Fatalf("disallowed subject service_account:bot1 = (%+v, %v), want denied", res, err)
	}

	// Wildcard grants charlie on doc:d2, but bob is excluded by - blocked!
	resCharlie, err := eng.Check(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d2"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "user", ID: "charlie"},
	})
	if err != nil || !resCharlie.Allowed {
		t.Fatalf("charlie wildcard view doc:d2 = (%+v, %v), want allowed", resCharlie, err)
	}
	resBob, err := eng.Check(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d2"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "user", ID: "bob"},
	})
	if err != nil || resBob.Allowed {
		t.Fatalf("blocked bob view doc:d2 = (%+v, %v), want denied", resBob, err)
	}

	// Explain builds non-nil trace tree agreeing with Check
	exp, err := eng.Explain(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d1"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
	})
	if err != nil || !exp.Allowed || exp.Trace == nil {
		t.Fatalf("Explain failed: %+v, err=%v", exp, err)
	}

	// Expand returns bounded tree
	expanded, err := eng.Expand(ctx, engine.ExpandRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d1"},
		Relation: "view",
	})
	if err != nil || expanded.Tree == nil {
		t.Fatalf("Expand failed: %+v, err=%v", expanded, err)
	}
}

func TestTarjanCycleDepthCacheSoundness(t *testing.T) {
	// Classic cycle-taint cache poisoning trap:
	// folder:f1 -> parent folder:f2 -> parent folder:f1 (cycle!)
	// AND folder:f1 ALSO has parent folder:f3 where alice IS a viewer!
	// If we start at folder:f2 (with cache ON):
	//   f2 -> f1 -> f2 (cycle returns false) and f1 -> f3 (returns true!) => f2 is true.
	// Now consider when f3 is NOT a parent of f1, instead f2 -> f1 -> f2 AND f2 -> f3 (alice viewer):
	//   Starting at f2: if we evaluate f2 -> f1 -> f2(cycle hit -> false), a naive cache stores f1=false!
	//   Wait: f1 CAN reach f3 via f1 -> f2 -> f3! So if a later query asks Check(f1, view, alice),
	//   a poisoned cache returns false even though f1 -> f2 -> f3 -> alice IS ALLOWED!
	ctx := context.Background()
	s, err := schema.Parse(`
type user {}
type folder {
  relation parent: folder
  relation viewer: user
  permission view = viewer | parent->view
}
`)
	if err != nil {
		t.Fatalf("schema.Parse: %v", err)
	}
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()
	_, _ = st.WriteTuples(ctx, []tuple.Tuple{
		mustParseTuple(t, "folder:f2#parent@folder:f1"),
		mustParseTuple(t, "folder:f1#parent@folder:f2"),
		mustParseTuple(t, "folder:f2#parent@folder:f3"),
		mustParseTuple(t, "folder:f3#viewer@user:alice"),
	}, nil)

	eng := engine.New(s, st, engine.Config{CacheCapacity: 1024})

	// Step 1: Query f2 first (traverses f2 -> f1 -> f2 cycle before discovering f2 -> f3 -> alice).
	r2, err := eng.Check(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "folder", ID: "f2"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
	})
	if err != nil || !r2.Allowed {
		t.Fatalf("Check(f2) = (%+v, %v), want allowed", r2, err)
	}

	// Step 2: Query f1 (MUST be true via f1 -> f2 -> f3 -> alice, NOT poisoned false from Step 1!).
	r1, err := eng.Check(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "folder", ID: "f1"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
	})
	if err != nil || !r1.Allowed {
		t.Fatalf("CACHE POISONING: Check(f1) = (%+v, %v), want allowed via f1->f2->f3", r1, err)
	}
}

func TestFailClosedMaxDepthInsideExclusion(t *testing.T) {
	// Security invariant: if RHS of (a - b) exceeds MaxDepth, Check MUST return ErrMaxDepthExceeded
	// rather than treating b as false and silently allowing a blocked user!
	ctx := context.Background()
	s, err := schema.Parse(`
type user {}
type folder {
  relation parent: folder
  relation blocked_direct: user
  permission blocked = blocked_direct | parent->blocked
}
type doc {
  relation viewer: user
  relation block_src: folder
  permission view = viewer - block_src->blocked
}
`)
	if err != nil {
		t.Fatalf("schema.Parse: %v", err)
	}
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()

	var writes []tuple.Tuple
	writes = append(writes,
		mustParseTuple(t, "doc:d1#viewer@user:alice"),
		mustParseTuple(t, "doc:d1#block_src@folder:f0"),
	)
	for i := 0; i < 8; i++ {
		writes = append(writes, mustParseTuple(t, fmt.Sprintf("folder:f%d#parent@folder:f%d", i, i+1)))
	}
	writes = append(writes, mustParseTuple(t, "folder:f8#blocked_direct@user:alice"))
	_, _ = st.WriteTuples(ctx, writes, nil)

	eng := engine.New(s, st, engine.Config{MaxDepth: 5})
	res, err := eng.Check(ctx, engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d1"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
	})
	if !errors.Is(err, engine.ErrMaxDepthExceeded) || res.Allowed {
		t.Fatalf("exclusion RHS depth overflow MUST fail closed: got allowed=%v err=%v", res.Allowed, err)
	}
}

func TestEngineDifferentialFuzz5000Graphs(t *testing.T) {
	// 5,000 randomized graphs (cycles, exclusions, intersections, multi-parent arrows, wildcards, nested groups)
	// proving Engine(Leopard=ON, Cache=ON) == Engine(Leopard=OFF, Cache=OFF) on every check.
	ctx := context.Background()
	s, err := schema.Parse(testSchemaDSL)
	if err != nil {
		t.Fatalf("schema.Parse: %v", err)
	}
	rng := rand.New(rand.NewPCG(20261223, 85))
	users := []string{"u0", "u1", "u2"}
	groups := []string{"g0", "g1", "g2", "g3"}
	folders := []string{"f0", "f1", "f2"}
	docs := []string{"d0", "d1"}

	for gIdx := 0; gIdx < 5000; gIdx++ {
		st := store.NewMemStore()
		var writes []tuple.Tuple
		// Random nested groups (may contain cycles & wildcards)
		for i := 0; i < 6; i++ {
			g := groups[rng.IntN(len(groups))]
			switch rng.IntN(3) {
			case 0:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "group", ID: g},
					Relation: "member",
					Subject:  tuple.SubjectRef{Type: "user", ID: users[rng.IntN(len(users))]},
				})
			case 1:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "group", ID: g},
					Relation: "member",
					Subject:  tuple.SubjectRef{Type: "group", ID: groups[rng.IntN(len(groups))], Relation: "member"},
				})
			case 2:
				if rng.IntN(5) == 0 {
					writes = append(writes, tuple.Tuple{
						Object:   tuple.ObjectRef{Type: "group", ID: g},
						Relation: "member",
						Subject:  tuple.SubjectRef{Type: "user", ID: "*"},
					})
				}
			}
		}
		// Random folders (may contain parent cycles, multi-parent, blocked)
		for i := 0; i < 5; i++ {
			f := folders[rng.IntN(len(folders))]
			switch rng.IntN(4) {
			case 0:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "folder", ID: f},
					Relation: "parent",
					Subject:  tuple.SubjectRef{Type: "folder", ID: folders[rng.IntN(len(folders))]},
				})
			case 1:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "folder", ID: f},
					Relation: "viewer",
					Subject:  tuple.SubjectRef{Type: "group", ID: groups[rng.IntN(len(groups))], Relation: "member"},
				})
			case 2:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "folder", ID: f},
					Relation: "blocked",
					Subject:  tuple.SubjectRef{Type: "group", ID: groups[rng.IntN(len(groups))], Relation: "member"},
				})
			case 3:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "folder", ID: f},
					Relation: "editor",
					Subject:  tuple.SubjectRef{Type: "user", ID: users[rng.IntN(len(users))]},
				})
			}
		}
		// Random docs
		for i := 0; i < 5; i++ {
			d := docs[rng.IntN(len(docs))]
			switch rng.IntN(5) {
			case 0:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "doc", ID: d},
					Relation: "parent",
					Subject:  tuple.SubjectRef{Type: "folder", ID: folders[rng.IntN(len(folders))]},
				})
			case 1:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "doc", ID: d},
					Relation: "viewer",
					Subject:  tuple.SubjectRef{Type: "group", ID: groups[rng.IntN(len(groups))], Relation: "member"},
				})
			case 2:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "doc", ID: d},
					Relation: "blocked",
					Subject:  tuple.SubjectRef{Type: "user", ID: users[rng.IntN(len(users))]},
				})
			case 3:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "doc", ID: d},
					Relation: "reviewer",
					Subject:  tuple.SubjectRef{Type: "user", ID: users[rng.IntN(len(users))]},
				})
			case 4:
				writes = append(writes, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "doc", ID: d},
					Relation: "cleared",
					Subject:  tuple.SubjectRef{Type: "group", ID: groups[rng.IntN(len(groups))], Relation: "member"},
				})
			}
		}
		_, _ = st.WriteTuples(ctx, writes, nil)

		fast := engine.New(s, st, engine.Config{CacheCapacity: 256, DisableLeopard: false})
		oracle := engine.New(s, st, engine.Config{CacheCapacity: 0, DisableLeopard: true})

		for _, perm := range []string{"view", "edit", "approve"} {
			req := engine.CheckRequest{
				Object:   tuple.ObjectRef{Type: "doc", ID: docs[rng.IntN(len(docs))]},
				Relation: perm,
				Subject:  tuple.SubjectRef{Type: "user", ID: users[rng.IntN(len(users))]},
			}
			gotOracle, errOracle := oracle.Check(ctx, req)
			if errors.Is(errOracle, engine.ErrMaxDepthExceeded) {
				continue
			}
			gotFast, errFast := fast.Check(ctx, req)
			if errOracle != nil || errFast != nil || gotOracle.Allowed != gotFast.Allowed {
				t.Fatalf("graph %d req %+v mismatch: oracle=(%v,%v) fast=(%v,%v)", gIdx, req, gotOracle.Allowed, errOracle, gotFast.Allowed, errFast)
			}
		}
		_ = st.Close()
	}
}

func TestEngineConcurrentSingleflightRace(t *testing.T) {
	ctx := context.Background()
	s, _ := schema.Parse(testSchemaDSL)
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()
	_, _ = st.WriteTuples(ctx, []tuple.Tuple{
		mustParseTuple(t, "group:eng#member@user:alice"),
		mustParseTuple(t, "doc:hot#viewer@group:eng#member"),
	}, nil)

	eng := engine.New(s, st, engine.Config{CacheCapacity: 512})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				res, err := eng.Check(ctx, engine.CheckRequest{
					Object:   tuple.ObjectRef{Type: "doc", ID: "hot"},
					Relation: "view",
					Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
				})
				if err != nil || !res.Allowed {
					t.Errorf("goroutine %d iter %d unexpected: %+v, %v", id, j, res, err)
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestLeopardUsersetSubjectExclusionRegressionAndFuzz(t *testing.T) {
	// Regression test for userset-subject permission-union closure under exclusion:
	// group#member -> group#members -> team#lead -> team#all inside doc#banned.
	ctx := context.Background()
	s, err := schema.Parse(`
type user {}
type group {
  relation member: user | group#member
  permission members = member
}
type team {
  relation lead: user | group#members
  permission all = lead
}
type doc {
  relation viewer: group#member
  relation banned: team#all
  permission view = viewer - banned
}
`)
	if err != nil {
		t.Fatalf("schema.Parse: %v", err)
	}
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()
	_, _ = st.WriteTuples(ctx, []tuple.Tuple{
		mustParseTuple(t, "doc:d#viewer@group:eng#member"),
		mustParseTuple(t, "doc:d#banned@team:t#all"),
		mustParseTuple(t, "team:t#lead@group:eng#members"),
	}, nil)

	req := engine.CheckRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "group", ID: "eng", Relation: "member"},
	}
	engLeo := engine.New(s, st, engine.Config{})
	engPlain := engine.New(s, st, engine.Config{DisableLeopard: true, DisableCache: true})

	rLeo, err := engLeo.Check(ctx, req)
	if err != nil {
		t.Fatalf("leopard Check: %v", err)
	}
	rPlain, err := engPlain.Check(ctx, req)
	if err != nil {
		t.Fatalf("plain Check: %v", err)
	}
	if rLeo.Allowed || rPlain.Allowed {
		t.Fatalf("userset subject MUST be denied by banned team: leopard=%v plain=%v", rLeo.Allowed, rPlain.Allowed)
	}

	// Randomized differential fuzz specifically over userset subjects (group:g#member, group:g#members, team:t#lead).
	rng := rand.New(rand.NewPCG(9911, 2233))
	groups := []string{"g0", "g1", "g2"}
	teams := []string{"t0", "t1"}
	for trial := 0; trial < 200; trial++ {
		ms := store.NewMemStore()
		var w []tuple.Tuple
		for i := 0; i < 6; i++ {
			switch rng.IntN(4) {
			case 0:
				w = append(w, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "group", ID: groups[rng.IntN(len(groups))]},
					Relation: "member",
					Subject:  tuple.SubjectRef{Type: "group", ID: groups[rng.IntN(len(groups))], Relation: "member"},
				})
			case 1:
				w = append(w, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "team", ID: teams[rng.IntN(len(teams))]},
					Relation: "lead",
					Subject:  tuple.SubjectRef{Type: "group", ID: groups[rng.IntN(len(groups))], Relation: "members"},
				})
			case 2:
				w = append(w, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "doc", ID: "d0"},
					Relation: "viewer",
					Subject:  tuple.SubjectRef{Type: "group", ID: groups[rng.IntN(len(groups))], Relation: "member"},
				})
			case 3:
				w = append(w, tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "doc", ID: "d0"},
					Relation: "banned",
					Subject:  tuple.SubjectRef{Type: "team", ID: teams[rng.IntN(len(teams))], Relation: "all"},
				})
			}
		}
		_, _ = ms.WriteTuples(ctx, w, nil)
		fast := engine.New(s, ms, engine.Config{})
		oracle := engine.New(s, ms, engine.Config{DisableLeopard: true, DisableCache: true})
		for _, g := range groups {
			for _, rel := range []string{"member", "members"} {
				q := engine.CheckRequest{
					Object:   tuple.ObjectRef{Type: "doc", ID: "d0"},
					Relation: "view",
					Subject:  tuple.SubjectRef{Type: "group", ID: g, Relation: rel},
				}
				rf, ef := fast.Check(ctx, q)
				ro, eo := oracle.Check(ctx, q)
				if ef != nil || eo != nil || rf.Allowed != ro.Allowed {
					t.Fatalf("trial %d userset %s mismatch: fast=(%v,%v) oracle=(%v,%v)", trial, q.Subject, rf.Allowed, ef, ro.Allowed, eo)
				}
			}
		}
		_ = ms.Close()
	}
}

func TestSingleflightMinRevisionZookieAndExpandSubjectBound(t *testing.T) {
	ctx := context.Background()
	s, _ := schema.Parse(testSchemaDSL)
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()

	// DisableCache with MinRevision > store rev MUST return ErrStaleRevision (never stale rev 0).
	engNoCache := engine.New(s, st, engine.Config{DisableCache: true})
	_, err := engNoCache.Check(ctx, engine.CheckRequest{
		Object:      tuple.ObjectRef{Type: "doc", ID: "d1"},
		Relation:    "view",
		Subject:     tuple.SubjectRef{Type: "user", ID: "alice"},
		MinRevision: 1,
	})
	if !errors.Is(err, engine.ErrStaleRevision) {
		t.Fatalf("expected ErrStaleRevision on DisableCache with MinRevision=1 at rev 0, got %v", err)
	}

	// Expand MUST bound leaf subjects against MaxExpandNodes and mark Truncated=true.
	var many []tuple.Tuple
	for i := 0; i < 60; i++ {
		many = append(many, tuple.Tuple{
			Object:   tuple.ObjectRef{Type: "doc", ID: "crowded"},
			Relation: "viewer",
			Subject:  tuple.SubjectRef{Type: "user", ID: fmt.Sprintf("u%d", i)},
		})
	}
	_, _ = st.WriteTuples(ctx, many, nil)

	engBounded := engine.New(s, st, engine.Config{MaxExpandNodes: 10})
	exp, err := engBounded.Expand(ctx, engine.ExpandRequest{
		Object:   tuple.ObjectRef{Type: "doc", ID: "crowded"},
		Relation: "viewer",
	})
	if err != nil {
		t.Fatalf("Expand failed: %v", err)
	}
	if !exp.Truncated {
		t.Fatal("expected Expand Truncated=true when leaf subjects exceed MaxExpandNodes")
	}
	if len(exp.Tree.Subjects) > 10 {
		t.Fatalf("Expand returned %d subjects, expected <= 10", len(exp.Tree.Subjects))
	}
}

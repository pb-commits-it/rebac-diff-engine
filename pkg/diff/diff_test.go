package diff_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/diff"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/engine"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

func TestCDCLSatSolverOracleAndBudget(t *testing.T) {
	// 1. Pigeonhole PHP(4, 3): 4 pigeons into 3 holes is UNSAT.
	// Variable p(i,j) = i*3 + j + 1 for i in 0..3, j in 0..2 (12 vars).
	s := diff.NewSATSolver(12)
	pVar := func(i, j int) int { return diff.PosLit(i*3 + j + 1) }
	// Each pigeon in at least one hole
	for i := 0; i < 4; i++ {
		s.AddClause(pVar(i, 0), pVar(i, 1), pVar(i, 2))
	}
	// No two pigeons in same hole
	for j := 0; j < 3; j++ {
		for i1 := 0; i1 < 4; i1++ {
			for i2 := i1 + 1; i2 < 4; i2++ {
				s.AddClause(diff.NegLit(pVar(i1, j)), diff.NegLit(pVar(i2, j)))
			}
		}
	}
	res := s.Solve(diff.SATBudget{MaxConflicts: 10000})
	if res.Status != diff.StatusUNSAT {
		t.Fatalf("PHP(4,3) status = %v, want UNSAT", res.Status)
	}

	// 2. Random 3-SAT differential oracle against brute force on n=8 vars across 100 instances.
	rng := rand.New(rand.NewPCG(1337, 2026))
	for inst := 0; inst < 100; inst++ {
		const nVars = 8
		nClauses := 25 + rng.IntN(25)
		clauses := make([][3]int, nClauses)
		solver := diff.NewSATSolver(nVars)
		for c := 0; c < nClauses; c++ {
			for k := 0; k < 3; k++ {
				v := 1 + rng.IntN(nVars)
				lit := diff.PosLit(v)
				if rng.IntN(2) == 1 {
					lit = diff.NegLit(lit)
				}
				clauses[c][k] = lit
			}
			solver.AddClause(clauses[c][0], clauses[c][1], clauses[c][2])
		}
		got := solver.Solve(diff.SATBudget{MaxConflicts: 50000})

		// Brute-force truth table oracle
		bruteSAT := false
		for mask := 0; mask < (1 << nVars); mask++ {
			allOK := true
			for _, cl := range clauses {
				satCl := false
				for _, lit := range cl {
					v := (lit >> 1) - 1
					val := ((mask >> v) & 1) == 1
					if (lit & 1) == 1 {
						val = !val
					}
					if val {
						satCl = true
						break
					}
				}
				if !satCl {
					allOK = false
					break
				}
			}
			if allOK {
				bruteSAT = true
				break
			}
		}

		if bruteSAT && got.Status != diff.StatusSAT {
			t.Fatalf("inst %d: brute=SAT got=%v", inst, got.Status)
		}
		if !bruteSAT && got.Status != diff.StatusUNSAT {
			t.Fatalf("inst %d: brute=UNSAT got=%v", inst, got.Status)
		}
		if got.Status == diff.StatusSAT {
			// Verify returned model satisfies every clause
			for ci, cl := range clauses {
				satCl := false
				for _, lit := range cl {
					val := got.Model[lit>>1]
					if (lit & 1) == 1 {
						val = !val
					}
					if val {
						satCl = true
						break
					}
				}
				if !satCl {
					t.Fatalf("inst %d: SAT model violated clause %d", inst, ci)
				}
			}
		}
	}

	// 3. Budget exhaustion returns StatusUnknown (fail-closed, never UNSAT).
	hard := diff.NewSATSolver(20)
	// PHP(5, 4) with MaxConflicts=1 must exhaust conflict budget.
	p5 := func(i, j int) int { return diff.PosLit(i*4 + j + 1) }
	for i := 0; i < 5; i++ {
		hard.AddClause(p5(i, 0), p5(i, 1), p5(i, 2), p5(i, 3))
	}
	for j := 0; j < 4; j++ {
		for i1 := 0; i1 < 5; i1++ {
			for i2 := i1 + 1; i2 < 5; i2++ {
				hard.AddClause(diff.NegLit(p5(i1, j)), diff.NegLit(p5(i2, j)))
			}
		}
	}
	unk := hard.Solve(diff.SATBudget{MaxConflicts: 1})
	if unk.Status != diff.StatusUnknown {
		t.Fatalf("expected StatusUnknown on MaxConflicts=1, got %v", unk.Status)
	}

	// 4. Incremental AddClause after Solve() when first two literals are already level-0 false.
	inc := diff.NewSATSolver(3)
	a, b, c := diff.PosLit(1), diff.PosLit(2), diff.PosLit(3)
	inc.AddClause(diff.NegLit(a))
	inc.AddClause(diff.NegLit(b))
	if r1 := inc.Solve(diff.SATBudget{MaxConflicts: 1000}); r1.Status != diff.StatusSAT {
		t.Fatalf("incremental step 1 expected SAT, got %v", r1.Status)
	}
	inc.AddClause(a, b, c)
	inc.AddClause(diff.NegLit(c))
	if r2 := inc.Solve(diff.SATBudget{MaxConflicts: 1000}); r2.Status != diff.StatusUNSAT {
		t.Fatalf("incremental AddClause after Solve MUST return UNSAT, got %v (model=%v)", r2.Status, r2.Model)
	}
}

func TestAllEightSecurityTrophies(t *testing.T) {
	ctx := context.Background()

	// Trophy 01: Dropped "- blocked" exclusion (Widening)
	t.Run("01_dropped_exclusion_blocked_user", func(t *testing.T) {
		oldS, _ := schema.Parse(`
type user {}
type doc {
  relation viewer: user
  relation blocked: user
  permission view = viewer - blocked
}`)
		newS, _ := schema.Parse(`
type user {}
type doc {
  relation viewer: user
  relation blocked: user
  permission view = viewer
}`)
		rep, err := diff.CompareSchemas(ctx, oldS, newS, diff.Options{})
		if err != nil {
			t.Fatalf("CompareSchemas: %v", err)
		}
		if !rep.HasWidening() {
			t.Fatalf("expected privilege widening, got %+v", rep)
		}
		findPermVerdict(t, rep, "doc", "view", diff.VerdictWidened)
	})

	// Trophy 02: Wildcard user:* leak on parent folder silently widens doc#view
	t.Run("02_wildcard_public_leak", func(t *testing.T) {
		oldS, _ := schema.Parse(`
type user {}
type folder {
  relation viewer: user
  permission view = viewer
}
type doc {
  relation parent: folder
  relation viewer: user
  permission view = viewer | parent->view
}`)
		newS, _ := schema.Parse(`
type user {}
type folder {
  relation viewer: user | user:*
  permission view = viewer
}
type doc {
  relation parent: folder
  relation viewer: user
  permission view = viewer | parent->view
}`)
		rep, err := diff.CompareSchemas(ctx, oldS, newS, diff.Options{})
		if err != nil {
			t.Fatalf("CompareSchemas: %v", err)
		}
		d := findPermVerdict(t, rep, "doc", "view", diff.VerdictWidened)
		if d.WideningWitness == nil || len(d.WideningWitness.Tuples) == 0 {
			t.Fatalf("expected non-empty verified widening witness on doc#view")
		}
	})

	// Trophy 03: Multi-parent arrow distribution bug:
	// parent->(viewer & editor) vs (parent->viewer) & (parent->editor)
	t.Run("03_multi_parent_arrow_distribution", func(t *testing.T) {
		oldS, _ := schema.Parse(`
type user {}
type folder {
  relation viewer: user
  relation editor: user
  permission both = viewer & editor
}
type doc {
  relation parent: folder
  permission edit = parent->both
}`)
		newS, _ := schema.Parse(`
type user {}
type folder {
  relation viewer: user
  relation editor: user
  permission both = viewer & editor
}
type doc {
  relation parent: folder
  permission edit = parent->viewer & parent->editor
}`)
		rep, err := diff.CompareSchemas(ctx, oldS, newS, diff.Options{})
		if err != nil {
			t.Fatalf("CompareSchemas: %v", err)
		}
		d := findPermVerdict(t, rep, "doc", "edit", diff.VerdictWidened)
		if d.WideningWitness == nil || len(d.WideningWitness.Tuples) < 4 {
			t.Fatalf("expected multi-parent witness (>= 4 tuples), got %+v", d.WideningWitness)
		}
	})

	// Trophy 04: Transitive 2-hop helper widening (org->guest added to folder#view widens doc#download)
	t.Run("04_transitive_helper_widening", func(t *testing.T) {
		oldS, _ := schema.Parse(`
type user {}
type org {
  relation member: user
  relation guest: user
}
type folder {
  relation org: org
  relation viewer: user
  permission view = viewer | org->member
}
type doc {
  relation parent: folder
  permission download = parent->view
}`)
		newS, _ := schema.Parse(`
type user {}
type org {
  relation member: user
  relation guest: user
}
type folder {
  relation org: org
  relation viewer: user
  permission view = viewer | org->member | org->guest
}
type doc {
  relation parent: folder
  permission download = parent->view
}`)
		rep, err := diff.CompareSchemas(ctx, oldS, newS, diff.Options{})
		if err != nil {
			t.Fatalf("CompareSchemas: %v", err)
		}
		findPermVerdict(t, rep, "doc", "download", diff.VerdictWidened)
	})

	// Trophy 05: Intersection-to-union dual-control break
	t.Run("05_intersection_to_union_approval", func(t *testing.T) {
		oldS, _ := schema.Parse(`
type user {}
type doc {
  relation reviewer: user
  relation security_cleared: user
  permission approve = reviewer & security_cleared
}`)
		newS, _ := schema.Parse(`
type user {}
type doc {
  relation reviewer: user
  relation security_cleared: user
  permission approve = reviewer | security_cleared
}`)
		rep, err := diff.CompareSchemas(ctx, oldS, newS, diff.Options{})
		if err != nil {
			t.Fatalf("CompareSchemas: %v", err)
		}
		findPermVerdict(t, rep, "doc", "approve", diff.VerdictWidened)
	})

	// Trophy 06: Contextually shadowed exclusion: editor | (editor - blocked)
	t.Run("06_shadowed_exclusion_union", func(t *testing.T) {
		s, err := schema.Parse(`
type user {}
type doc {
  relation editor: user
  relation blocked: user
  permission view = editor | (editor - blocked)
}`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		sh, err := diff.AuditShadowing(ctx, s, diff.Options{})
		if err != nil {
			t.Fatalf("AuditShadowing: %v", err)
		}
		hasUnionShadow := false
		hasExclShadow := false
		for _, f := range sh.Findings {
			if f.Kind == diff.ShadowUnionBranch {
				hasUnionShadow = true
			}
			if f.Kind == diff.ShadowContextualExclusion {
				hasExclShadow = true
			}
		}
		if !hasUnionShadow || !hasExclShadow {
			t.Fatalf("expected both ShadowUnionBranch and ShadowContextualExclusion, got %+v", sh.Findings)
		}
	})

	// Trophy 07: Disjoint subject types dead exclusion
	t.Run("07_disjoint_type_dead_exclusion", func(t *testing.T) {
		s, err := schema.Parse(`
type user {}
type service_account {}
type doc {
  relation service_reader: service_account
  relation human_blocked: user
  permission view = service_reader - human_blocked
}`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		sh, err := diff.AuditShadowing(ctx, s, diff.Options{})
		if err != nil {
			t.Fatalf("AuditShadowing: %v", err)
		}
		found := false
		for _, f := range sh.Findings {
			if f.Kind == diff.ShadowDeadExclusion {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected ShadowDeadExclusion, got %+v", sh.Findings)
		}
	})

	// Trophy 08: Narrowing regression (removing org->admin from folder#edit)
	t.Run("08_narrowing_regression_org_admin", func(t *testing.T) {
		oldS, _ := schema.Parse(`
type user {}
type org {
  relation admin: user
}
type folder {
  relation org: org
  relation owner: user
  permission edit = owner | org->admin
}`)
		newS, _ := schema.Parse(`
type user {}
type org {
  relation admin: user
}
type folder {
  relation org: org
  relation owner: user
  permission edit = owner
}`)
		rep, err := diff.CompareSchemas(ctx, oldS, newS, diff.Options{})
		if err != nil {
			t.Fatalf("CompareSchemas: %v", err)
		}
		if rep.HasWidening() {
			t.Fatalf("expected narrowing only, got widening")
		}
		findPermVerdict(t, rep, "folder", "edit", diff.VerdictNarrowed)
	})
}

func TestShadowingUniversalSubjectTypeNoFalsePositive(t *testing.T) {
	ctx := context.Background()
	// Union of two disjoint subject types (human | bot) MUST NOT be flagged as shadowed!
	s, err := schema.Parse(`
type user {}
type bot {}
type doc {
  relation human: user
  relation automated: bot
  permission access = human | automated
}`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	sh, err := diff.AuditShadowing(ctx, s, diff.Options{})
	if err != nil {
		t.Fatalf("AuditShadowing: %v", err)
	}
	if len(sh.Findings) != 0 {
		t.Fatalf("false positive shadowing on multi-type union: %+v", sh.Findings)
	}
}

func TestExactVsBoundedEquivalenceAndSelfTypeAndAddedRemoved(t *testing.T) {
	ctx := context.Background()
	// Equivalent boolean refactor (a & (b | c)) == (a & b) | (a & c) -> ExactEquivalent
	oldS, _ := schema.Parse(`
type user {}
type doc {
  relation a: user
  relation b: user
  relation c: user
  permission p = a & (b | c)
  permission legacy = a
}`)
	newS, _ := schema.Parse(`
type user {}
type doc {
  relation a: user
  relation b: user
  relation c: user
  permission p = (a & b) | (a & c)
  permission brand_new = b
}`)
	rep, err := diff.CompareSchemas(ctx, oldS, newS, diff.Options{})
	if err != nil {
		t.Fatalf("CompareSchemas: %v", err)
	}
	pDiff := findPermVerdict(t, rep, "doc", "p", diff.VerdictEquivalent)
	if !pDiff.ExactProof {
		t.Fatalf("expected ExactProof=true for recursion-free equivalence, got %+v", pDiff)
	}
	findPermVerdict(t, rep, "doc", "brand_new", diff.VerdictAdded)
	findPermVerdict(t, rep, "doc", "legacy", diff.VerdictRemoved)

	// Self-type S_u == T (user#manager@user) widening detected cleanly
	uOld, _ := schema.Parse(`
type user {
  relation manager: user
  permission inspect = manager
}`)
	uNew, _ := schema.Parse(`
type user {
  relation manager: user
  relation peer: user
  permission inspect = manager | peer
}`)
	uRep, err := diff.CompareSchemas(ctx, uOld, uNew, diff.Options{})
	if err != nil {
		t.Fatalf("self-type CompareSchemas: %v", err)
	}
	findPermVerdict(t, uRep, "user", "inspect", diff.VerdictWidened)
}

func TestSoundnessOracleFailClosed(t *testing.T) {
	ctx := context.Background()
	s, _ := schema.Parse(`
type user {}
type doc {
  relation viewer: user
  permission view = viewer
}`)
	// Force a bogus witness where old and new are IDENTICAL -> soundness gate MUST return ErrSoundnessViolation!
	err := diff.VerifyWitnessSoundness(ctx, s, s, diff.Witness{
		Object:   tuple.ObjectRef{Type: "doc", ID: "d0"},
		Relation: "view",
		Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
		Tuples:   []tuple.Tuple{{Object: tuple.ObjectRef{Type: "doc", ID: "d0"}, Relation: "viewer", Subject: tuple.SubjectRef{Type: "user", ID: "alice"}}},
	}, true)
	if !errors.Is(err, diff.ErrSoundnessViolation) {
		t.Fatalf("expected ErrSoundnessViolation, got %v", err)
	}
}

func TestRandom500SchemaPairDifferentialFuzz(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(20261223, 500))
	atoms := []string{"a", "b", "c", "parent->v", "parent->e"}

	genExpr := func(depth int) string {
		var build func(d int) string
		build = func(d int) string {
			if d == 0 || rng.IntN(3) == 0 {
				return atoms[rng.IntN(len(atoms))]
			}
			op := []string{"|", "&", "-"}[rng.IntN(3)]
			return fmt.Sprintf("(%s %s %s)", build(d-1), op, build(d-1))
		}
		return build(depth)
	}

	wrap := func(expr string) (*schema.Schema, error) {
		src := fmt.Sprintf(`
type user {}
type folder {
  relation v: user
  relation e: user
}
type doc {
  relation parent: folder
  relation a: user
  relation b: user
  relation c: user
  permission p = %s
}`, expr)
		return schema.Parse(src)
	}

	for i := 0; i < 500; i++ {
		s1, err := wrap(genExpr(2))
		if err != nil {
			t.Fatalf("gen s1 %d: %v", i, err)
		}
		s2, err := wrap(genExpr(2))
		if err != nil {
			t.Fatalf("gen s2 %d: %v", i, err)
		}
		rep, err := diff.CompareSchemas(ctx, s1, s2, diff.Options{})
		if err != nil {
			t.Fatalf("pair %d CompareSchemas error (possible soundness failure!): %v", i, err)
		}
		d := rep.Find("doc", "p")
		if d == nil {
			t.Fatalf("pair %d missing doc#p diff", i)
		}
		if d.Verdict == diff.VerdictEquivalent {
			// Probe 16 random concrete multi-parent graphs to assert 0 concrete disagreements!
			for g := 0; g < 16; g++ {
				st := store.NewMemStore()
				var tups []tuple.Tuple
				docObj := tuple.ObjectRef{Type: "doc", ID: "d0"}
				alice := tuple.SubjectRef{Type: "user", ID: "alice"}
				for _, r := range []string{"a", "b", "c"} {
					if rng.IntN(2) == 1 {
						tups = append(tups, tuple.Tuple{Object: docObj, Relation: r, Subject: alice})
					}
				}
				for fIdx := 0; fIdx < 2; fIdx++ {
					fObj := tuple.ObjectRef{Type: "folder", ID: fmt.Sprintf("f%d", fIdx)}
					if rng.IntN(2) == 1 {
						tups = append(tups, tuple.Tuple{Object: docObj, Relation: "parent", Subject: tuple.SubjectRef{Type: "folder", ID: fObj.ID}})
					}
					for _, fr := range []string{"v", "e"} {
						if rng.IntN(2) == 1 {
							tups = append(tups, tuple.Tuple{Object: fObj, Relation: fr, Subject: alice})
						}
					}
				}
				_, _ = st.WriteTuples(ctx, tups, nil)
				e1 := engine.New(s1, st, engine.Config{DisableCache: true, DisableLeopard: true})
				e2 := engine.New(s2, st, engine.Config{DisableCache: true, DisableLeopard: true})
				r1, _ := e1.Check(ctx, engine.CheckRequest{Object: docObj, Relation: "p", Subject: alice})
				r2, _ := e2.Check(ctx, engine.CheckRequest{Object: docObj, Relation: "p", Subject: alice})
				_ = st.Close()
				if r1.Allowed != r2.Allowed {
					t.Fatalf("UNSOUND EQUIVALENCE on pair %d: s1=%s s2=%s graph=%v r1=%v r2=%v",
						i, s1.Type("doc").Permission("p").Expr, s2.Type("doc").Permission("p").Expr, tups, r1.Allowed, r2.Allowed)
				}
			}
		}
	}
}

func TestLiveStoreCorpusDiff(t *testing.T) {
	ctx := context.Background()
	oldS, _ := schema.Parse(`
type user {}
type doc {
  relation viewer: user
  relation blocked: user
  permission view = viewer - blocked
  permission unchanged = viewer
}`)
	newS, _ := schema.Parse(`
type user {}
type doc {
  relation viewer: user
  relation blocked: user
  permission view = viewer
  permission unchanged = viewer
}`)
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()
	_, _ = st.WriteTuples(ctx, []tuple.Tuple{
		{Object: tuple.ObjectRef{Type: "doc", ID: "1"}, Relation: "viewer", Subject: tuple.SubjectRef{Type: "user", ID: "alice"}},
		{Object: tuple.ObjectRef{Type: "doc", ID: "1"}, Relation: "blocked", Subject: tuple.SubjectRef{Type: "user", ID: "alice"}},
		{Object: tuple.ObjectRef{Type: "doc", ID: "2"}, Relation: "viewer", Subject: tuple.SubjectRef{Type: "user", ID: "bob"}},
	}, nil)

	impact, err := diff.AnalyzeStoreImpact(ctx, oldS, newS, st, diff.CorpusOptions{MaxChecks: 1000})
	if err != nil {
		t.Fatalf("AnalyzeStoreImpact: %v", err)
	}
	if len(impact.Gained) != 1 || impact.Gained[0].Subject != "user:alice" || impact.Gained[0].Object != "doc:1" {
		t.Fatalf("expected 1 gained impact on doc:1 for alice, got %+v", impact.Gained)
	}
	if len(impact.Lost) != 0 {
		t.Fatalf("expected 0 lost impacts, got %+v", impact.Lost)
	}
	if impact.SkippedEquivalentPerms < 1 {
		t.Fatalf("expected unchanged permission to be skipped via Tier-1 equivalence")
	}

	// Wildcard-only subject gain is detected by live-store corpus diff via synthesized probe subject.
	wOld, _ := schema.Parse(`
type user {}
type doc {
  relation viewer: user
  permission view = viewer
}`)
	wNew, _ := schema.Parse(`
type user {}
type doc {
  relation viewer: user | user:*
  permission view = viewer
}`)
	wStore := store.NewMemStore()
	defer func() { _ = wStore.Close() }()
	_, _ = wStore.WriteTuples(ctx, []tuple.Tuple{
		{Object: tuple.ObjectRef{Type: "doc", ID: "pub"}, Relation: "viewer", Subject: tuple.SubjectRef{Type: "user", ID: "*"}},
	}, nil)
	wImpact, err := diff.AnalyzeStoreImpact(ctx, wOld, wNew, wStore, diff.CorpusOptions{MaxChecks: 100})
	if err != nil {
		t.Fatalf("wildcard AnalyzeStoreImpact: %v", err)
	}
	if len(wImpact.Gained) != 1 || wImpact.Gained[0].Object != "doc:pub" {
		t.Fatalf("expected 1 wildcard gained impact on doc:pub, got %+v", wImpact.Gained)
	}
}

func findPermVerdict(t *testing.T, rep *diff.DiffReport, typeName, permName string, want diff.Verdict) *diff.PermissionDiff {
	t.Helper()
	d := rep.Find(typeName, permName)
	if d == nil {
		t.Fatalf("missing diff entry for %s#%s", typeName, permName)
	}
	if d.Verdict != want {
		t.Fatalf("%s#%s verdict = %s, want %s (details: %+v)", typeName, permName, d.Verdict, want, d)
	}
	return d
}

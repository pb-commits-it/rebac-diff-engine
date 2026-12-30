package diff

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const (
	// DefaultDepth is the default Kleene unrolling depth for cyclic permission SCCs.
	DefaultDepth = 4
	// MaxSymbolicDepth caps symbolic Kleene unrolling depth to prevent unbounded CNF blowup.
	MaxSymbolicDepth = 64
	// DefaultInstancesPerType is the default symbolic instance count K per object type.
	DefaultInstancesPerType = 2
	// MaxInstancesPerType caps symbolic instances per type to keep relational models tractable.
	MaxInstancesPerType = 8
	// DefaultMaxConflicts is the default SAT conflict budget per query.
	DefaultMaxConflicts = 200000
	// DefaultTimeout is the default wall-clock budget for a full schema diff or shadow audit.
	DefaultTimeout = 15 * time.Second
)

var (
	// ErrSoundnessViolation indicates a SAT counterexample disagreed with concrete Engine.Check (exit 3).
	ErrSoundnessViolation = errors.New("symbolic soundness violation: concrete engine disagreed with SAT witness")
	// ErrSolverBudgetExceeded indicates the SAT solver returned StatusUnknown before completing (fail-closed).
	ErrSolverBudgetExceeded = errors.New("symbolic solver budget exceeded (fail-closed)")
)

// Options configures symbolic diffing and policy-shadowing bounds.
type Options struct {
	Depth            int
	InstancesPerType int
	MaxConflicts     int
	Timeout          time.Duration
	IncludeRelations bool
}

func normalizeOptions(o Options) Options {
	if o.Depth <= 0 {
		o.Depth = DefaultDepth
	} else if o.Depth > MaxSymbolicDepth {
		o.Depth = MaxSymbolicDepth
	}
	if o.InstancesPerType <= 0 {
		o.InstancesPerType = DefaultInstancesPerType
	} else if o.InstancesPerType > MaxInstancesPerType {
		o.InstancesPerType = MaxInstancesPerType
	}
	if o.MaxConflicts <= 0 {
		o.MaxConflicts = DefaultMaxConflicts
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	return o
}

// Verdict summarizes the symbolic comparison outcome for a single Type#Permission.
type Verdict string

const (
	VerdictEquivalent Verdict = "EQUIVALENT"
	VerdictWidened    Verdict = "WIDENED"
	VerdictNarrowed   Verdict = "NARROWED"
	VerdictBoth       Verdict = "WIDENED_AND_NARROWED"
	VerdictAdded      Verdict = "ADDED"
	VerdictRemoved    Verdict = "REMOVED"
)

// Witness is a concrete, Engine.Check()-verified counterexample tuple graph.
type Witness struct {
	Object     tuple.ObjectRef  `json:"object"`
	Relation   string           `json:"relation"`
	Subject    tuple.SubjectRef `json:"subject"`
	Tuples     []tuple.Tuple    `json:"tuples"`
	OldAllowed bool             `json:"old_allowed"`
	NewAllowed bool             `json:"new_allowed"`
}

// PermissionDiff reports the diff result for one (Type, Permission) across two schemas.
type PermissionDiff struct {
	Type             string      `json:"type"`
	Permission       string      `json:"permission"`
	Verdict          Verdict     `json:"verdict"`
	ExactProof       bool        `json:"exact_proof"`
	DepthBound       int         `json:"depth_bound"`
	InstancesPerType int         `json:"instances_per_type"`
	Span             schema.Span `json:"span,omitempty"`
	WideningWitness  *Witness    `json:"widening_witness,omitempty"`
	NarrowingWitness *Witness    `json:"narrowing_witness,omitempty"`
}

// DiffReport aggregates symbolic diff verdicts across every permission in two schemas.
type DiffReport struct {
	Permissions []PermissionDiff `json:"permissions"`
	DurationMS  float64          `json:"duration_ms"`
}

// HasWidening reports whether any permission experienced privilege widening (or both).
func (r *DiffReport) HasWidening() bool {
	for _, p := range r.Permissions {
		if p.Verdict == VerdictWidened || p.Verdict == VerdictBoth {
			return true
		}
	}
	return false
}

// HasNarrowing reports whether any permission experienced privilege narrowing (or both).
func (r *DiffReport) HasNarrowing() bool {
	for _, p := range r.Permissions {
		if p.Verdict == VerdictNarrowed || p.Verdict == VerdictBoth {
			return true
		}
	}
	return false
}

// HasAnyChange reports whether any permission widened, narrowed, was added, or was removed.
func (r *DiffReport) HasAnyChange() bool {
	for _, p := range r.Permissions {
		if p.Verdict != VerdictEquivalent {
			return true
		}
	}
	return false
}

// Find returns the PermissionDiff for (typeName, permName), or nil if absent.
func (r *DiffReport) Find(typeName, permName string) *PermissionDiff {
	for i := range r.Permissions {
		if r.Permissions[i].Type == typeName && r.Permissions[i].Permission == permName {
			return &r.Permissions[i]
		}
	}
	return nil
}

// CompareSchemas proves equivalence or synthesizes minimal, concrete-oracle-verified
// widening and narrowing counterexamples for every permission across oldS and newS.
func CompareSchemas(ctx context.Context, oldS, newS *schema.Schema, opts Options) (*DiffReport, error) {
	start := time.Now()
	opts = normalizeOptions(opts)
	deadline := start.Add(opts.Timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	subjectTypes := collectAllTypes(oldS, newS)
	targets := collectTargetPermissions(oldS, newS, opts.IncludeRelations)

	report := &DiffReport{
		Permissions: make([]PermissionDiff, 0, len(targets)),
	}

	for _, tgt := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		oldExists := hasMember(oldS, tgt.Type, tgt.Name)
		newExists := hasMember(newS, tgt.Type, tgt.Name)
		sp := memberSpan(newS, tgt.Type, tgt.Name)
		if !newExists {
			sp = memberSpan(oldS, tgt.Type, tgt.Name)
		}

		if !oldExists && newExists {
			report.Permissions = append(report.Permissions, PermissionDiff{
				Type:             tgt.Type,
				Permission:       tgt.Name,
				Verdict:          VerdictAdded,
				ExactProof:       true,
				DepthBound:       opts.Depth,
				InstancesPerType: opts.InstancesPerType,
				Span:             sp,
			})
			continue
		}
		if oldExists && !newExists {
			report.Permissions = append(report.Permissions, PermissionDiff{
				Type:             tgt.Type,
				Permission:       tgt.Name,
				Verdict:          VerdictRemoved,
				ExactProof:       true,
				DepthBound:       opts.Depth,
				InstancesPerType: opts.InstancesPerType,
				Span:             sp,
			})
			continue
		}

		// Compute effective K (auto-bump to >= 3 if >= 3 arrow/userset terms appear under & or -).
		coneOld := analyzeCone(oldS, tgt)
		coneNew := analyzeCone(newS, tgt)
		effK := opts.InstancesPerType
		maxArrowUserset := max(coneOld.maxArrowUsersetUnderAndOrExcl, coneNew.maxArrowUsersetUnderAndOrExcl)
		if maxArrowUserset >= 3 && effK < maxArrowUserset {
			effK = min(maxArrowUserset, 4)
		}
		exactProof := !coneOld.hasCycle && !coneNew.hasCycle &&
			coneOld.totalArrowUsersetTerms <= effK && coneNew.totalArrowUsersetTerms <= effK

		var wideningW *Witness
		var narrowingW *Witness

		for _, subjType := range subjectTypes {
			// Test standard query subject (outside rootObj) plus self-object case when subjType == tgt.Type.
			selfModes := []bool{false}
			if subjType == tgt.Type {
				selfModes = append(selfModes, true)
			}
			for _, selfObj := range selfModes {
				if wideningW != nil && narrowingW != nil {
					break
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if time.Now().After(deadline) {
					return nil, fmt.Errorf("%w: encoding deadline exceeded on %s#%s", ErrSolverBudgetExceeded, tgt.Type, tgt.Name)
				}
				enc, encErr := buildDualEncoder(ctx, deadline, oldS, newS, tgt.Type, subjType, selfObj, effK, opts.Depth)
				if encErr != nil {
					return nil, encErr
				}
				oldLit := enc.oldLits[enc.rootObj][tgt]
				newLit := enc.newLits[enc.rootObj][tgt]
				budget := SATBudget{MaxConflicts: opts.MaxConflicts, Deadline: deadline}

				if wideningW == nil {
					res := enc.solver.Solve(budget, newLit, NegLit(oldLit))
					switch res.Status {
					case StatusUnknown:
						return nil, fmt.Errorf("%w: widening query on %s#%s (%s)", ErrSolverBudgetExceeded, tgt.Type, tgt.Name, subjType)
					case StatusSAT:
						w, err := extractAndVerifyWitness(ctx, oldS, newS, enc, tgt.Name, res.Model, true, opts.Depth)
						if err != nil {
							return nil, err
						}
						wideningW = w
					}
				}

				if narrowingW == nil {
					res := enc.solver.Solve(budget, oldLit, NegLit(newLit))
					switch res.Status {
					case StatusUnknown:
						return nil, fmt.Errorf("%w: narrowing query on %s#%s (%s)", ErrSolverBudgetExceeded, tgt.Type, tgt.Name, subjType)
					case StatusSAT:
						w, err := extractAndVerifyWitness(ctx, oldS, newS, enc, tgt.Name, res.Model, false, opts.Depth)
						if err != nil {
							return nil, err
						}
						narrowingW = w
					}
				}
			}
		}

		verdict := VerdictEquivalent
		switch {
		case wideningW != nil && narrowingW != nil:
			verdict = VerdictBoth
		case wideningW != nil:
			verdict = VerdictWidened
		case narrowingW != nil:
			verdict = VerdictNarrowed
		}

		report.Permissions = append(report.Permissions, PermissionDiff{
			Type:             tgt.Type,
			Permission:       tgt.Name,
			Verdict:          verdict,
			ExactProof:       exactProof,
			DepthBound:       opts.Depth,
			InstancesPerType: effK,
			Span:             sp,
			WideningWitness:  wideningW,
			NarrowingWitness: narrowingW,
		})
	}

	report.DurationMS = float64(time.Since(start).Microseconds()) / 1000.0
	return report, nil
}

type symbolicEncoder struct {
	solver     *SATSolver
	rootObj    tuple.ObjectRef
	querySubj  tuple.SubjectRef
	objsByType map[string][]tuple.ObjectRef
	tupleVar   map[tuple.Tuple]int
	varTuples  []tuple.Tuple // indexed by SAT var id (1-based; slot 0 unused)
	oldLits    map[tuple.ObjectRef]map[schema.NodeRef]int
	newLits    map[tuple.ObjectRef]map[schema.NodeRef]int
	numSCCs    int
}

func newSymbolicEncoder(schemas []*schema.Schema, rootType, subjType string, selfObj bool, k int) *symbolicEncoder {
	enc := &symbolicEncoder{
		solver:     NewSATSolver(0),
		objsByType: make(map[string][]tuple.ObjectRef),
		tupleVar:   make(map[tuple.Tuple]int),
		varTuples:  []tuple.Tuple{{}},
		oldLits:    make(map[tuple.ObjectRef]map[schema.NodeRef]int),
		newLits:    make(map[tuple.ObjectRef]map[schema.NodeRef]int),
	}

	allTypes := collectAllTypes(schemas...)
	for _, tName := range allTypes {
		objs := make([]tuple.ObjectRef, 0, k+1)
		for i := 0; i < k; i++ {
			objs = append(objs, tuple.ObjectRef{
				Type: tName,
				ID:   fmt.Sprintf("%s_%d", tName, i),
			})
		}
		enc.objsByType[tName] = objs
	}

	enc.querySubj = tuple.SubjectRef{Type: subjType, ID: "alice"}
	queryAsObj := tuple.ObjectRef{Type: subjType, ID: "alice"}
	enc.objsByType[subjType] = append(enc.objsByType[subjType], queryAsObj)

	if selfObj && rootType == subjType {
		enc.rootObj = queryAsObj
	} else {
		enc.rootObj = enc.objsByType[rootType][0]
	}

	return enc
}

func (e *symbolicEncoder) litForTuple(t tuple.Tuple) int {
	if lit, ok := e.tupleVar[t]; ok {
		return lit
	}
	lit := e.solver.NewVar()
	v := litVar(lit)
	for len(e.varTuples) <= v {
		e.varTuples = append(e.varTuples, tuple.Tuple{})
	}
	e.varTuples[v] = t
	e.tupleVar[t] = lit
	return lit
}

func buildDualEncoder(ctx context.Context, deadline time.Time, oldS, newS *schema.Schema, rootType, subjType string, selfObj bool, k, depth int) (*symbolicEncoder, error) {
	enc := newSymbolicEncoder([]*schema.Schema{oldS, newS}, rootType, subjType, selfObj, k)
	var err error
	enc.oldLits, err = enc.encodeSchema(ctx, deadline, oldS, k, depth)
	if err != nil {
		return nil, err
	}
	enc.newLits, err = enc.encodeSchema(ctx, deadline, newS, k, depth)
	if err != nil {
		return nil, err
	}
	return enc, nil
}

func buildSingleEncoder(ctx context.Context, deadline time.Time, s *schema.Schema, rootType, subjType string, selfObj bool, k, depth int) (*symbolicEncoder, error) {
	enc := newSymbolicEncoder([]*schema.Schema{s}, rootType, subjType, selfObj, k)
	var err error
	enc.oldLits, err = enc.encodeSchema(ctx, deadline, s, k, depth)
	if err != nil {
		return nil, err
	}
	return enc, nil
}

// encodeSchema encodes schema S SCC-by-SCC in reverse topological order (dependencies first).
// Acyclic singleton SCCs evaluate in 1 exact step; cyclic SCCs (guaranteed monotone positive
// by schema stratification) unroll max(depth, k*|comp|) Kleene least-fixed-point iterations
// (capped at MaxSymbolicDepth) so fixpoints converge inside the K-instance universe.
func (e *symbolicEncoder) encodeSchema(ctx context.Context, deadline time.Time, s *schema.Schema, k, depth int) (map[tuple.ObjectRef]map[schema.NodeRef]int, error) {
	sccs, cyclicMap := computeSchemaSCCs(s)
	if len(sccs) > e.numSCCs {
		e.numSCCs = len(sccs)
	}

	finalLits := make(map[tuple.ObjectRef]map[schema.NodeRef]int)
	for _, objs := range e.objsByType {
		for _, o := range objs {
			finalLits[o] = make(map[schema.NodeRef]int)
		}
	}

	for _, comp := range sccs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: symbolic encoding exceeded deadline", ErrSolverBudgetExceeded)
		}
		inComp := make(map[schema.NodeRef]bool, len(comp))
		isCyclic := len(comp) > 1
		for _, n := range comp {
			inComp[n] = true
			if cyclicMap[n] {
				isCyclic = true
			}
		}

		steps := 1
		if isCyclic {
			steps = max(depth, k*len(comp))
			if steps > MaxSymbolicDepth {
				steps = MaxSymbolicDepth
			}
		}

		prev := make(map[tuple.ObjectRef]map[schema.NodeRef]int)
		for _, n := range comp {
			for _, obj := range e.objsByType[n.Type] {
				if prev[obj] == nil {
					prev[obj] = make(map[schema.NodeRef]int)
				}
				prev[obj][n] = LitFalse
			}
		}

		readLit := func(obj tuple.ObjectRef, nr schema.NodeRef) int {
			if inComp[nr] {
				if m := prev[obj]; m != nil {
					return m[nr]
				}
				return LitFalse
			}
			if m := finalLits[obj]; m != nil {
				return m[nr]
			}
			return LitFalse
		}

		for iter := 0; iter < steps; iter++ {
			if !deadline.IsZero() && time.Now().After(deadline) {
				return nil, fmt.Errorf("%w: symbolic encoding exceeded deadline", ErrSolverBudgetExceeded)
			}
			curr := make(map[tuple.ObjectRef]map[schema.NodeRef]int)
			for _, n := range comp {
				td := s.Type(n.Type)
				if td == nil {
					continue
				}
				for _, obj := range e.objsByType[n.Type] {
					if curr[obj] == nil {
						curr[obj] = make(map[schema.NodeRef]int)
					}
					if relDef := td.Relation(n.Name); relDef != nil {
						curr[obj][n] = e.encodeRelation(s, obj, relDef, readLit)
					} else if permDef := td.Permission(n.Name); permDef != nil {
						curr[obj][n] = e.encodeExpr(s, obj, permDef.Expr, readLit)
					} else {
						curr[obj][n] = LitFalse
					}
				}
			}
			prev = curr
		}

		for _, n := range comp {
			for _, obj := range e.objsByType[n.Type] {
				finalLits[obj][n] = prev[obj][n]
			}
		}
	}

	return finalLits, nil
}

func (e *symbolicEncoder) encodeRelation(
	s *schema.Schema,
	obj tuple.ObjectRef,
	relDef *schema.RelationDef,
	readLit func(tuple.ObjectRef, schema.NodeRef) int,
) int {
	var disjuncts []int

	// 1. Direct match on querySubj (if permitted by schema relation).
	if relDef.AllowsSubject(e.querySubj) {
		disjuncts = append(disjuncts, e.litForTuple(tuple.Tuple{
			Object:   obj,
			Relation: relDef.Name,
			Subject:  e.querySubj,
		}))
	}

	// 2. Typed public wildcard match (if permitted by schema relation).
	if !e.querySubj.IsWildcard() && !e.querySubj.IsUserset() && relDef.AllowsWildcardType(e.querySubj.Type) {
		disjuncts = append(disjuncts, e.litForTuple(tuple.Tuple{
			Object:   obj,
			Relation: relDef.Name,
			Subject:  tuple.SubjectRef{Type: e.querySubj.Type, ID: "*"},
		}))
	}

	// 3. Userset references targetObj#targetRel permitted by schema relation.
	for _, st := range relDef.SubjectTypes {
		if st.Relation == "" {
			continue
		}
		targetTD := s.Type(st.Type)
		if targetTD == nil || !targetTD.HasMember(st.Relation) {
			continue
		}
		targetNode := schema.NodeRef{Type: st.Type, Name: st.Relation}
		for _, targetObj := range e.objsByType[st.Type] {
			edgeLit := e.litForTuple(tuple.Tuple{
				Object:   obj,
				Relation: relDef.Name,
				Subject:  tuple.SubjectRef{Type: targetObj.Type, ID: targetObj.ID, Relation: st.Relation},
			})
			memberLit := readLit(targetObj, targetNode)
			disjuncts = append(disjuncts, e.solver.And(edgeLit, memberLit))
		}
	}

	return e.solver.Or(disjuncts...)
}

func (e *symbolicEncoder) encodeExpr(
	s *schema.Schema,
	obj tuple.ObjectRef,
	expr *schema.RewriteExpr,
	readLit func(tuple.ObjectRef, schema.NodeRef) int,
) int {
	if expr == nil {
		return LitFalse
	}
	switch expr.Kind {
	case schema.RewriteDirect:
		return readLit(obj, schema.NodeRef{Type: obj.Type, Name: expr.Relation})
	case schema.RewriteUnion:
		l := e.encodeExpr(s, obj, expr.Left, readLit)
		r := e.encodeExpr(s, obj, expr.Right, readLit)
		return e.solver.Or(l, r)
	case schema.RewriteIntersection:
		l := e.encodeExpr(s, obj, expr.Left, readLit)
		r := e.encodeExpr(s, obj, expr.Right, readLit)
		return e.solver.And(l, r)
	case schema.RewriteExclusion:
		l := e.encodeExpr(s, obj, expr.Left, readLit)
		r := e.encodeExpr(s, obj, expr.Right, readLit)
		return e.solver.And(l, NegLit(r))
	case schema.RewriteArrow:
		td := s.Type(obj.Type)
		if td == nil {
			return LitFalse
		}
		tsRel := td.Relation(expr.Tupleset)
		if tsRel == nil {
			return LitFalse
		}
		var disjuncts []int
		for _, st := range tsRel.SubjectTypes {
			if st.Wildcard || st.Relation != "" {
				continue
			}
			targetTD := s.Type(st.Type)
			if targetTD == nil || !targetTD.HasMember(expr.Computed) {
				continue
			}
			targetNode := schema.NodeRef{Type: st.Type, Name: expr.Computed}
			for _, targetObj := range e.objsByType[st.Type] {
				edgeLit := e.litForTuple(tuple.Tuple{
					Object:   obj,
					Relation: expr.Tupleset,
					Subject:  tuple.SubjectRef{Type: targetObj.Type, ID: targetObj.ID},
				})
				targetLit := readLit(targetObj, targetNode)
				disjuncts = append(disjuncts, e.solver.And(edgeLit, targetLit))
			}
		}
		return e.solver.Or(disjuncts...)
	default:
		return LitFalse
	}
}

func collectAllTypes(schemas ...*schema.Schema) []string {
	set := make(map[string]struct{})
	for _, s := range schemas {
		if s == nil {
			continue
		}
		for _, td := range s.Types {
			set[td.Name] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func collectTargetPermissions(oldS, newS *schema.Schema, includeRelations bool) []schema.NodeRef {
	set := make(map[schema.NodeRef]struct{})
	addFrom := func(s *schema.Schema) {
		if s == nil {
			return
		}
		for _, td := range s.Types {
			for _, p := range td.Permissions {
				set[schema.NodeRef{Type: td.Name, Name: p.Name}] = struct{}{}
			}
			if includeRelations {
				for _, r := range td.Relations {
					set[schema.NodeRef{Type: td.Name, Name: r.Name}] = struct{}{}
				}
			}
		}
	}
	addFrom(oldS)
	addFrom(newS)

	out := make([]schema.NodeRef, 0, len(set))
	for nr := range set {
		out = append(out, nr)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func hasMember(s *schema.Schema, typeName, name string) bool {
	if s == nil {
		return false
	}
	td := s.Type(typeName)
	return td != nil && td.HasMember(name)
}

func memberSpan(s *schema.Schema, typeName, name string) schema.Span {
	if s == nil {
		return schema.Span{}
	}
	td := s.Type(typeName)
	if td == nil {
		return schema.Span{}
	}
	if p := td.Permission(name); p != nil {
		return p.Span
	}
	if r := td.Relation(name); r != nil {
		return r.Span
	}
	return td.Span
}

// computeSchemaSCCs builds the deterministic dependency graph of schema s and returns
// Tarjan SCCs in reverse topological order (dependencies first, dependents last).
func computeSchemaSCCs(s *schema.Schema) ([][]schema.NodeRef, map[schema.NodeRef]bool) {
	var nodes []schema.NodeRef
	edges := make(map[schema.NodeRef][]schema.NodeRef)

	for _, td := range s.Types {
		for _, r := range td.Relations {
			u := schema.NodeRef{Type: td.Name, Name: r.Name}
			nodes = append(nodes, u)
			for _, st := range r.SubjectTypes {
				if st.Relation != "" {
					edges[u] = append(edges[u], schema.NodeRef{Type: st.Type, Name: st.Relation})
				}
			}
		}
		for _, p := range td.Permissions {
			u := schema.NodeRef{Type: td.Name, Name: p.Name}
			nodes = append(nodes, u)
			collectExprDeps(s, td, p.Expr, u, edges)
		}
	}

	index := 0
	indices := make(map[schema.NodeRef]int, len(nodes))
	lowlink := make(map[schema.NodeRef]int, len(nodes))
	onStack := make(map[schema.NodeRef]bool, len(nodes))
	var stack []schema.NodeRef
	var sccs [][]schema.NodeRef

	var dfs func(v schema.NodeRef)
	dfs = func(v schema.NodeRef) {
		index++
		indices[v] = index
		lowlink[v] = index
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range edges[v] {
			if indices[w] == 0 {
				dfs(w)
				if lowlink[w] < lowlink[v] {
					lowlink[v] = lowlink[w]
				}
			} else if onStack[w] {
				if indices[w] < lowlink[v] {
					lowlink[v] = indices[w]
				}
			}
		}
		if lowlink[v] == indices[v] {
			var comp []schema.NodeRef
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			sccs = append(sccs, comp)
		}
	}
	for _, n := range nodes {
		if indices[n] == 0 {
			dfs(n)
		}
	}
	return sccs, s.CyclicNodes()
}

func collectExprDeps(s *schema.Schema, td *schema.TypeDef, e *schema.RewriteExpr, from schema.NodeRef, edges map[schema.NodeRef][]schema.NodeRef) {
	if e == nil {
		return
	}
	switch e.Kind {
	case schema.RewriteDirect:
		edges[from] = append(edges[from], schema.NodeRef{Type: td.Name, Name: e.Relation})
	case schema.RewriteUnion, schema.RewriteIntersection, schema.RewriteExclusion:
		collectExprDeps(s, td, e.Left, from, edges)
		collectExprDeps(s, td, e.Right, from, edges)
	case schema.RewriteArrow:
		tsRel := td.Relation(e.Tupleset)
		if tsRel == nil {
			return
		}
		edges[from] = append(edges[from], schema.NodeRef{Type: td.Name, Name: tsRel.Name})
		for _, st := range tsRel.SubjectTypes {
			if st.Wildcard || st.Relation != "" {
				continue
			}
			if targetTD := s.Type(st.Type); targetTD != nil && targetTD.HasMember(e.Computed) {
				edges[from] = append(edges[from], schema.NodeRef{Type: st.Type, Name: e.Computed})
			}
		}
	}
}

type coneStats struct {
	hasCycle                      bool
	totalArrowUsersetTerms        int
	maxArrowUsersetUnderAndOrExcl int
}

func analyzeCone(s *schema.Schema, root schema.NodeRef) coneStats {
	var stats coneStats
	if s == nil {
		return stats
	}
	cyclic := s.CyclicNodes()
	visited := make(map[schema.NodeRef]bool)

	var walkExpr func(td *schema.TypeDef, e *schema.RewriteExpr, underNonMonotone bool) int
	var walkNode func(nr schema.NodeRef)

	walkExpr = func(td *schema.TypeDef, e *schema.RewriteExpr, underNonMonotone bool) int {
		if e == nil {
			return 0
		}
		switch e.Kind {
		case schema.RewriteDirect:
			walkNode(schema.NodeRef{Type: td.Name, Name: e.Relation})
			return 0
		case schema.RewriteUnion:
			return walkExpr(td, e.Left, underNonMonotone) + walkExpr(td, e.Right, underNonMonotone)
		case schema.RewriteIntersection, schema.RewriteExclusion:
			c := walkExpr(td, e.Left, true) + walkExpr(td, e.Right, true)
			if c > stats.maxArrowUsersetUnderAndOrExcl {
				stats.maxArrowUsersetUnderAndOrExcl = c
			}
			return c
		case schema.RewriteArrow:
			stats.totalArrowUsersetTerms++
			if tsRel := td.Relation(e.Tupleset); tsRel != nil {
				for _, st := range tsRel.SubjectTypes {
					if !st.Wildcard && st.Relation == "" {
						if targetTD := s.Type(st.Type); targetTD != nil && targetTD.HasMember(e.Computed) {
							walkNode(schema.NodeRef{Type: st.Type, Name: e.Computed})
						}
					}
				}
			}
			if underNonMonotone && stats.maxArrowUsersetUnderAndOrExcl < 1 {
				stats.maxArrowUsersetUnderAndOrExcl = 1
			}
			return 1
		default:
			return 0
		}
	}

	walkNode = func(nr schema.NodeRef) {
		if visited[nr] {
			return
		}
		visited[nr] = true
		if cyclic[nr] {
			stats.hasCycle = true
		}
		td := s.Type(nr.Type)
		if td == nil {
			return
		}
		if r := td.Relation(nr.Name); r != nil {
			for _, st := range r.SubjectTypes {
				if st.Relation != "" {
					stats.totalArrowUsersetTerms++
					walkNode(schema.NodeRef{Type: st.Type, Name: st.Relation})
				}
			}
		}
		if p := td.Permission(nr.Name); p != nil {
			walkExpr(td, p.Expr, false)
		}
	}

	walkNode(root)
	return stats
}

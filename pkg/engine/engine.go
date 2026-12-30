// Package engine implements the Zanzibar Check, Expand, and Explain evaluator
// with bounded-depth caching, Tarjan cycle-depth soundness, Leopard Roaring
// Bitmap acceleration, and snapshot-consistent Zookie reads.
package engine

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/leopard"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const (
	// DefaultMaxDepth is the default bounded recursion depth for Check/Expand/Explain.
	DefaultMaxDepth = 25
	// DefaultMaxExpandNodes bounds the number of AST nodes returned by Expand.
	DefaultMaxExpandNodes = 10000
	// DefaultCacheCapacity is the default number of memoized Check entries.
	DefaultCacheCapacity = 65536
	// DefaultCacheShards is the default shard count for the bounded LRU cache.
	DefaultCacheShards = 32
)

var (
	// ErrMaxDepthExceeded indicates traversal exceeded MaxDepth (fail-closed).
	ErrMaxDepthExceeded = errors.New("authorization graph exceeded maximum recursion depth")
	// ErrStaleRevision indicates the store has not yet reached the caller's MinRevision Zookie.
	ErrStaleRevision = errors.New("store revision is behind requested minimum Zookie revision")
	// ErrUnknownTypeOrRelation indicates Check/Expand targeted a type or member absent from schema.
	ErrUnknownTypeOrRelation = errors.New("unknown object type or relation/permission in schema")
)

// Config tunes Engine bounds, caching, and Leopard indexing.
type Config struct {
	MaxDepth       int
	MaxExpandNodes int
	CacheCapacity  int // 0 disables cache only when DisableCache is true; negative disables cache.
	DisableCache   bool
	CacheShards    int
	DisableLeopard bool
}

// CheckRequest specifies a Zanzibar Check or Explain query.
type CheckRequest struct {
	Object      tuple.ObjectRef  `json:"object"`
	Relation    string           `json:"relation"`
	Subject     tuple.SubjectRef `json:"subject"`
	MinRevision store.Revision   `json:"min_revision,omitempty"`
}

// CheckResponse carries the authorization verdict and pinned snapshot revision.
type CheckResponse struct {
	Allowed  bool           `json:"allowed"`
	Revision store.Revision `json:"revision"`
	Source   string         `json:"source"` // "cache", "leopard", "graph"
}

// TraceNode records a structured proof step returned by Explain.
type TraceNode struct {
	Kind     string       `json:"kind"`
	Object   string       `json:"object"`
	Relation string       `json:"relation"`
	Subject  string       `json:"subject"`
	Allowed  bool         `json:"allowed"`
	Detail   string       `json:"detail,omitempty"`
	Children []*TraceNode `json:"children,omitempty"`
}

// ExplainResponse carries both the authorization verdict and its derivation tree.
type ExplainResponse struct {
	Allowed  bool           `json:"allowed"`
	Revision store.Revision `json:"revision"`
	Trace    *TraceNode     `json:"trace"`
}

// ExpandRequest specifies a Zanzibar Expand userset-tree query.
type ExpandRequest struct {
	Object      tuple.ObjectRef `json:"object"`
	Relation    string          `json:"relation"`
	MinRevision store.Revision  `json:"min_revision,omitempty"`
}

// ExpandNode represents one node in the expanded Zanzibar userset tree.
type ExpandNode struct {
	Kind     string        `json:"kind"` // "leaf", "union", "intersection", "exclusion", "arrow", "cycle", "truncated"
	Object   string        `json:"object"`
	Relation string        `json:"relation"`
	Subjects []string      `json:"subjects,omitempty"`
	Children []*ExpandNode `json:"children,omitempty"`
}

// ExpandResponse carries the expanded userset tree and truncation indicator.
type ExpandResponse struct {
	Revision  store.Revision `json:"revision"`
	Tree      *ExpandNode    `json:"tree"`
	Truncated bool           `json:"truncated"`
}

// Engine evaluates Check, Explain, and Expand queries against a validated Schema and Store.
type Engine struct {
	schema         *schema.Schema
	store          store.Store
	leopard        *leopard.Index
	cache          *shardedCache
	sf             singleflightGroup
	maxDepth       int
	maxExpandNodes int
}

// New constructs an Engine for schema s and tuple store st.
func New(s *schema.Schema, st store.Store, cfg Config) *Engine {
	maxDepth := cfg.MaxDepth
	if maxDepth <= 0 {
		maxDepth = DefaultMaxDepth
	}
	maxExpand := cfg.MaxExpandNodes
	if maxExpand <= 0 {
		maxExpand = DefaultMaxExpandNodes
	}
	var cache *shardedCache
	if !cfg.DisableCache && cfg.CacheCapacity >= 0 {
		capVal := cfg.CacheCapacity
		if capVal == 0 {
			capVal = DefaultCacheCapacity
		}
		shards := cfg.CacheShards
		if shards <= 0 {
			shards = DefaultCacheShards
		}
		cache = newShardedCache(capVal, shards)
	}
	var leo *leopard.Index
	if !cfg.DisableLeopard {
		leo = leopard.NewIndex(s)
	}
	return &Engine{
		schema:         s,
		store:          st,
		leopard:        leo,
		cache:          cache,
		maxDepth:       maxDepth,
		maxExpandNodes: maxExpand,
	}
}

// WarmLeopard eagerly builds or advances the Leopard Roaring Bitmap snapshot to the store's latest revision.
func (e *Engine) WarmLeopard(ctx context.Context) (*leopard.Snapshot, error) {
	if e.leopard == nil {
		return nil, nil
	}
	tx, err := e.store.BeginRead(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Close() }()
	return e.leopard.WarmSnapshotFor(ctx, tx)
}

// Check evaluates whether req.Subject has req.Relation on req.Object at a consistent snapshot >= MinRevision.
func (e *Engine) Check(ctx context.Context, req CheckRequest) (CheckResponse, error) {
	if err := e.validateCheckReq(req); err != nil {
		return CheckResponse{}, err
	}

	// Without cache, skip singleflight coalescing so concurrent callers with distinct
	// Zookie MinRevisions or contexts never share an unversioned key.
	if e.cache == nil {
		return e.evalCheckDirect(ctx, req)
	}

	// Fast cache path: observe LatestRevision without opening a ReadTx if already cached at that exact rev.
	observedRev, err := e.store.LatestRevision(ctx)
	if err != nil {
		return CheckResponse{}, err
	}
	if observedRev < req.MinRevision {
		return CheckResponse{}, fmt.Errorf("%w: store=%d < min=%d", ErrStaleRevision, observedRev, req.MinRevision)
	}
	key := makeCheckKey(observedRev, req.Object, req.Relation, req.Subject)
	if allowed, ok := e.cache.get(key); ok {
		return CheckResponse{Allowed: allowed, Revision: observedRev, Source: "cache"}, nil
	}

	// Top-level-only singleflight keyed by exact observedRev (>= req.MinRevision).
	// Leader runs detached from caller cancellation so one cancelled caller does not fail followers.
	resp, err := e.sf.Do(ctx, key, func() (CheckResponse, error) {
		leaderCtx := context.WithoutCancel(ctx)
		if dl, hasDL := ctx.Deadline(); hasDL {
			var cancel context.CancelFunc
			leaderCtx, cancel = context.WithDeadline(leaderCtx, dl)
			defer cancel()
		}
		return e.evalCheckDirect(leaderCtx, CheckRequest{
			Object:      req.Object,
			Relation:    req.Relation,
			Subject:     req.Subject,
			MinRevision: observedRev,
		})
	})
	if err != nil {
		return CheckResponse{}, err
	}
	// Defensive Zookie guarantee: never return a snapshot behind req.MinRevision.
	if resp.Revision < req.MinRevision {
		return e.evalCheckDirect(ctx, req)
	}
	return resp, nil
}

func (e *Engine) evalCheckDirect(ctx context.Context, req CheckRequest) (CheckResponse, error) {
	tx, err := e.store.BeginRead(ctx)
	if err != nil {
		return CheckResponse{}, err
	}
	defer func() { _ = tx.Close() }()

	rev := tx.Revision()
	if rev < req.MinRevision {
		return CheckResponse{}, fmt.Errorf("%w: store=%d < min=%d", ErrStaleRevision, rev, req.MinRevision)
	}

	if e.cache != nil {
		key := makeCheckKey(rev, req.Object, req.Relation, req.Subject)
		if allowed, ok := e.cache.get(key); ok {
			return CheckResponse{Allowed: allowed, Revision: rev, Source: "cache"}, nil
		}
	}

	var snap *leopard.Snapshot
	if e.leopard != nil {
		snap, err = e.leopard.SnapshotFor(ctx, tx)
		if err != nil {
			return CheckResponse{}, err
		}
	}

	ec := &evalCtx{
		tx:         tx,
		rev:        rev,
		snap:       snap,
		inProgress: make(map[nodeVisitKey]int, 16),
		objMemo:    make(map[tuple.ObjectRef][]tuple.Tuple, 8),
	}

	allowed, _, _, evalErr := e.evalNode(ctx, ec, req.Object, req.Relation, req.Subject, 0)
	if evalErr != nil {
		return CheckResponse{}, evalErr
	}
	src := "graph"
	if ec.usedLeopard {
		src = "leopard"
	}
	return CheckResponse{Allowed: allowed, Revision: rev, Source: src}, nil
}

// Explain evaluates req without using cached shortcuts and returns the complete proof tree.
func (e *Engine) Explain(ctx context.Context, req CheckRequest) (ExplainResponse, error) {
	if err := e.validateCheckReq(req); err != nil {
		return ExplainResponse{}, err
	}
	tx, err := e.store.BeginRead(ctx)
	if err != nil {
		return ExplainResponse{}, err
	}
	defer func() { _ = tx.Close() }()

	rev := tx.Revision()
	if rev < req.MinRevision {
		return ExplainResponse{}, fmt.Errorf("%w: store=%d < min=%d", ErrStaleRevision, rev, req.MinRevision)
	}

	var snap *leopard.Snapshot
	if e.leopard != nil {
		snap, err = e.leopard.SnapshotFor(ctx, tx)
		if err != nil {
			return ExplainResponse{}, err
		}
	}

	ec := &evalCtx{
		tx:         tx,
		rev:        rev,
		snap:       snap,
		explain:    true,
		inProgress: make(map[nodeVisitKey]int, 16),
		objMemo:    make(map[tuple.ObjectRef][]tuple.Tuple, 8),
	}

	allowed, _, trace, evalErr := e.evalNode(ctx, ec, req.Object, req.Relation, req.Subject, 0)
	if evalErr != nil {
		return ExplainResponse{}, evalErr
	}
	return ExplainResponse{Allowed: allowed, Revision: rev, Trace: trace}, nil
}

func (e *Engine) validateCheckReq(req CheckRequest) error {
	if err := req.Object.Validate(); err != nil {
		return err
	}
	if err := tuple.ValidateIdent("relation", req.Relation); err != nil {
		return err
	}
	if err := req.Subject.Validate(); err != nil {
		return err
	}
	td := e.schema.Type(req.Object.Type)
	if td == nil || !td.HasMember(req.Relation) {
		return fmt.Errorf("%w: %s#%s", ErrUnknownTypeOrRelation, req.Object.Type, req.Relation)
	}
	return nil
}

type nodeVisitKey struct {
	objType string
	objID   string
	rel     string
}

type evalCtx struct {
	tx          store.ReadTx
	rev         store.Revision
	snap        *leopard.Snapshot
	explain     bool
	usedLeopard bool
	inProgress  map[nodeVisitKey]int
	objMemo     map[tuple.ObjectRef][]tuple.Tuple
}

func (ec *evalCtx) readObjectTuples(ctx context.Context, obj tuple.ObjectRef) ([]tuple.Tuple, error) {
	if cached, ok := ec.objMemo[obj]; ok {
		return cached, nil
	}
	tuples, err := ec.tx.ReadObjectTuples(ctx, obj)
	if err != nil {
		return nil, err
	}
	ec.objMemo[obj] = tuples
	return tuples, nil
}

// evalNode evaluates (obj, rel, subj) at recursion depth myDepth using Tarjan minCycleDepth
// to guarantee global cache soundness across arbitrary cycles and exclusions.
func (e *Engine) evalNode(
	ctx context.Context,
	ec *evalCtx,
	obj tuple.ObjectRef,
	rel string,
	subj tuple.SubjectRef,
	myDepth int,
) (bool, int, *TraceNode, error) {
	if err := ctx.Err(); err != nil {
		return false, math.MaxInt, nil, err
	}
	if myDepth > e.maxDepth {
		return false, math.MaxInt, nil, fmt.Errorf("%w: depth %d > %d at %s#%s", ErrMaxDepthExceeded, myDepth, e.maxDepth, obj, rel)
	}

	// Reflexive userset match: checking if subj (group:eng#member) has group:eng#member.
	if subj.IsUserset() && subj.Type == obj.Type && subj.ID == obj.ID && subj.Relation == rel {
		var tr *TraceNode
		if ec.explain {
			tr = &TraceNode{Kind: "reflexive_userset", Object: obj.String(), Relation: rel, Subject: subj.String(), Allowed: true}
		}
		return true, math.MaxInt, tr, nil
	}

	// O(1) Leopard shortcut whenever target node is Leopard-eligible (whole transitive cone is direct + union).
	if ec.snap != nil && e.schema.IsLeopardEligible(obj.Type, rel) {
		ec.usedLeopard = true
		allowed := ec.snap.HasMembership(subj, leopard.UsersetKey{Type: obj.Type, ID: obj.ID, Rel: rel})
		var tr *TraceNode
		if ec.explain {
			tr = &TraceNode{
				Kind:     "leopard_bitmap",
				Object:   obj.String(),
				Relation: rel,
				Subject:  subj.String(),
				Allowed:  allowed,
				Detail:   "roaring bitmap transitive closure",
			}
		}
		return allowed, math.MaxInt, tr, nil
	}

	// Active recursion cycle check: returns ancestor stack depth for Tarjan closure tracking.
	vk := nodeVisitKey{objType: obj.Type, objID: obj.ID, rel: rel}
	if ancDepth, active := ec.inProgress[vk]; active {
		var tr *TraceNode
		if ec.explain {
			tr = &TraceNode{Kind: "cycle", Object: obj.String(), Relation: rel, Subject: subj.String(), Allowed: false}
		}
		return false, ancDepth, tr, nil
	}

	// Global sharded LRU cache lookup (disabled during Explain so full trace is constructed).
	ck := makeCheckKey(ec.rev, obj, rel, subj)
	if !ec.explain && e.cache != nil {
		if allowed, ok := e.cache.get(ck); ok {
			return allowed, math.MaxInt, nil, nil
		}
	}

	td := e.schema.Type(obj.Type)
	if td == nil {
		return false, math.MaxInt, nil, nil
	}

	ec.inProgress[vk] = myDepth
	defer delete(ec.inProgress, vk)

	var allowed bool
	var minCycle int
	var trace *TraceNode
	var err error

	if perm := td.Permission(rel); perm != nil {
		allowed, minCycle, trace, err = e.evalExpr(ctx, ec, obj, perm.Expr, subj, myDepth)
		if ec.explain {
			trace = &TraceNode{
				Kind:     "permission",
				Object:   obj.String(),
				Relation: rel,
				Subject:  subj.String(),
				Allowed:  allowed,
				Children: nonNilTraces(trace),
			}
		}
	} else if relDef := td.Relation(rel); relDef != nil {
		allowed, minCycle, trace, err = e.evalDirectRelation(ctx, ec, obj, relDef, subj, myDepth)
	} else {
		return false, math.MaxInt, nil, nil
	}

	if err != nil {
		return false, math.MaxInt, nil, err
	}

	// Tarjan cache soundness invariant:
	// Result depends on no active ancestor strictly above myDepth iff minCycle >= myDepth.
	if minCycle >= myDepth {
		if !ec.explain && e.cache != nil {
			e.cache.put(ck, allowed)
		}
		return allowed, math.MaxInt, trace, nil
	}
	return allowed, minCycle, trace, nil
}

func (e *Engine) evalDirectRelation(
	ctx context.Context,
	ec *evalCtx,
	obj tuple.ObjectRef,
	relDef *schema.RelationDef,
	subj tuple.SubjectRef,
	myDepth int,
) (bool, int, *TraceNode, error) {
	tuples, err := ec.readObjectTuples(ctx, obj)
	if err != nil {
		return false, math.MaxInt, nil, err
	}

	var usersets []tuple.SubjectRef
	for _, t := range tuples {
		if t.Relation != relDef.Name {
			continue
		}
		// Active schema subject-type restriction enforcement.
		if !relDef.AllowsSubject(t.Subject) {
			continue
		}
		if t.Subject == subj {
			var tr *TraceNode
			if ec.explain {
				tr = &TraceNode{Kind: "direct_tuple", Object: obj.String(), Relation: relDef.Name, Subject: subj.String(), Allowed: true, Detail: t.String()}
			}
			return true, math.MaxInt, tr, nil
		}
		if !subj.IsWildcard() && !subj.IsUserset() && t.Subject.IsWildcard() && t.Subject.Type == subj.Type && relDef.AllowsWildcardType(subj.Type) {
			var tr *TraceNode
			if ec.explain {
				tr = &TraceNode{Kind: "wildcard_tuple", Object: obj.String(), Relation: relDef.Name, Subject: subj.String(), Allowed: true, Detail: t.String()}
			}
			return true, math.MaxInt, tr, nil
		}
		if t.Subject.IsUserset() {
			usersets = append(usersets, t.Subject)
		}
	}

	// Evaluate attached userset tuples: O(1) Leopard bitmap for eligible targets, recursive eval otherwise.
	minCycle := math.MaxInt
	var firstErr error
	var taintedTrue bool
	taintedTrueMin := math.MaxInt
	var childTraces []*TraceNode

	for _, us := range usersets {
		if ec.snap != nil && e.schema.IsLeopardEligible(us.Type, us.Relation) {
			ec.usedLeopard = true
			hit := ec.snap.HasMembership(subj, leopard.UsersetKey{Type: us.Type, ID: us.ID, Rel: us.Relation})
			if ec.explain {
				childTraces = append(childTraces, &TraceNode{
					Kind:     "leopard_userset",
					Object:   us.Object().String(),
					Relation: us.Relation,
					Subject:  subj.String(),
					Allowed:  hit,
				})
			}
			if hit {
				var tr *TraceNode
				if ec.explain {
					tr = &TraceNode{Kind: "relation", Object: obj.String(), Relation: relDef.Name, Subject: subj.String(), Allowed: true, Children: childTraces}
				}
				return true, math.MaxInt, tr, nil
			}
			continue
		}

		ok, mc, ctr, rErr := e.evalNode(ctx, ec, us.Object(), us.Relation, subj, myDepth+1)
		if ec.explain && ctr != nil {
			childTraces = append(childTraces, ctr)
		}
		if rErr != nil {
			if firstErr == nil {
				firstErr = rErr
			}
			continue
		}
		if ok {
			if mc == math.MaxInt {
				var tr *TraceNode
				if ec.explain {
					tr = &TraceNode{Kind: "relation", Object: obj.String(), Relation: relDef.Name, Subject: subj.String(), Allowed: true, Children: childTraces}
				}
				return true, math.MaxInt, tr, nil
			}
			taintedTrue = true
			if mc < taintedTrueMin {
				taintedTrueMin = mc
			}
		} else if mc < minCycle {
			minCycle = mc
		}
	}

	if taintedTrue {
		var tr *TraceNode
		if ec.explain {
			tr = &TraceNode{Kind: "relation", Object: obj.String(), Relation: relDef.Name, Subject: subj.String(), Allowed: true, Children: childTraces}
		}
		return true, taintedTrueMin, tr, nil
	}
	if firstErr != nil {
		return false, math.MaxInt, nil, firstErr
	}
	var tr *TraceNode
	if ec.explain {
		tr = &TraceNode{Kind: "relation", Object: obj.String(), Relation: relDef.Name, Subject: subj.String(), Allowed: false, Children: childTraces}
	}
	return false, minCycle, tr, nil
}

func (e *Engine) evalExpr(
	ctx context.Context,
	ec *evalCtx,
	obj tuple.ObjectRef,
	expr *schema.RewriteExpr,
	subj tuple.SubjectRef,
	myDepth int,
) (bool, int, *TraceNode, error) {
	switch expr.Kind {
	case schema.RewriteDirect:
		return e.evalNode(ctx, ec, obj, expr.Relation, subj, myDepth+1)

	case schema.RewriteUnion:
		la, lm, lt, le := e.evalExpr(ctx, ec, obj, expr.Left, subj, myDepth)
		if le == nil && la && lm == math.MaxInt {
			return true, math.MaxInt, wrapTrace(ec.explain, "union", obj, expr.String(), subj, true, lt), nil
		}
		ra, rm, rt, re := e.evalExpr(ctx, ec, obj, expr.Right, subj, myDepth)
		if re == nil && ra && rm == math.MaxInt {
			return true, math.MaxInt, wrapTrace(ec.explain, "union", obj, expr.String(), subj, true, lt, rt), nil
		}
		if le == nil && la {
			return true, lm, wrapTrace(ec.explain, "union", obj, expr.String(), subj, true, lt, rt), nil
		}
		if re == nil && ra {
			return true, rm, wrapTrace(ec.explain, "union", obj, expr.String(), subj, true, lt, rt), nil
		}
		if le != nil {
			return false, math.MaxInt, nil, le
		}
		if re != nil {
			return false, math.MaxInt, nil, re
		}
		return false, min(lm, rm), wrapTrace(ec.explain, "union", obj, expr.String(), subj, false, lt, rt), nil

	case schema.RewriteIntersection:
		la, lm, lt, le := e.evalExpr(ctx, ec, obj, expr.Left, subj, myDepth)
		if le != nil {
			return false, math.MaxInt, nil, le
		}
		if !la && lm == math.MaxInt {
			return false, math.MaxInt, wrapTrace(ec.explain, "intersection", obj, expr.String(), subj, false, lt), nil
		}
		ra, rm, rt, re := e.evalExpr(ctx, ec, obj, expr.Right, subj, myDepth)
		if re != nil {
			return false, math.MaxInt, nil, re
		}
		if !ra && rm == math.MaxInt {
			return false, math.MaxInt, wrapTrace(ec.explain, "intersection", obj, expr.String(), subj, false, lt, rt), nil
		}
		if la && ra {
			return true, min(lm, rm), wrapTrace(ec.explain, "intersection", obj, expr.String(), subj, true, lt, rt), nil
		}
		if !la && !ra {
			return false, min(lm, rm), wrapTrace(ec.explain, "intersection", obj, expr.String(), subj, false, lt, rt), nil
		}
		if !la {
			return false, lm, wrapTrace(ec.explain, "intersection", obj, expr.String(), subj, false, lt, rt), nil
		}
		return false, rm, wrapTrace(ec.explain, "intersection", obj, expr.String(), subj, false, lt, rt), nil

	case schema.RewriteExclusion:
		la, lm, lt, le := e.evalExpr(ctx, ec, obj, expr.Left, subj, myDepth)
		if le != nil {
			return false, math.MaxInt, nil, le
		}
		if !la {
			return false, lm, wrapTrace(ec.explain, "exclusion", obj, expr.String(), subj, false, lt), nil
		}
		// RHS evaluated strictly fail-closed: ErrMaxDepthExceeded MUST propagate rather than allowing access.
		ra, rm, rt, re := e.evalExpr(ctx, ec, obj, expr.Right, subj, myDepth)
		if re != nil {
			return false, math.MaxInt, nil, re
		}
		if ra {
			return false, rm, wrapTrace(ec.explain, "exclusion", obj, expr.String(), subj, false, lt, rt), nil
		}
		return true, min(lm, rm), wrapTrace(ec.explain, "exclusion", obj, expr.String(), subj, true, lt, rt), nil

	case schema.RewriteArrow:
		td := e.schema.Type(obj.Type)
		if td == nil {
			return false, math.MaxInt, nil, nil
		}
		tsRel := td.Relation(expr.Tupleset)
		if tsRel == nil {
			return false, math.MaxInt, nil, nil
		}
		tuples, err := ec.readObjectTuples(ctx, obj)
		if err != nil {
			return false, math.MaxInt, nil, err
		}

		minCycle := math.MaxInt
		var firstErr error
		var taintedTrue bool
		taintedTrueMin := math.MaxInt
		var childTraces []*TraceNode

		for _, t := range tuples {
			if t.Relation != expr.Tupleset {
				continue
			}
			if !tsRel.AllowsSubject(t.Subject) || t.Subject.IsWildcard() || t.Subject.IsUserset() {
				continue
			}
			targetTD := e.schema.Type(t.Subject.Type)
			if targetTD == nil || !targetTD.HasMember(expr.Computed) {
				continue
			}
			ok, mc, ctr, rErr := e.evalNode(ctx, ec, t.Subject.Object(), expr.Computed, subj, myDepth+1)
			if ec.explain && ctr != nil {
				childTraces = append(childTraces, ctr)
			}
			if rErr != nil {
				if firstErr == nil {
					firstErr = rErr
				}
				continue
			}
			if ok {
				if mc == math.MaxInt {
					return true, math.MaxInt, wrapTrace(ec.explain, "arrow", obj, expr.String(), subj, true, childTraces...), nil
				}
				taintedTrue = true
				if mc < taintedTrueMin {
					taintedTrueMin = mc
				}
			} else if mc < minCycle {
				minCycle = mc
			}
		}

		if taintedTrue {
			return true, taintedTrueMin, wrapTrace(ec.explain, "arrow", obj, expr.String(), subj, true, childTraces...), nil
		}
		if firstErr != nil {
			return false, math.MaxInt, nil, firstErr
		}
		return false, minCycle, wrapTrace(ec.explain, "arrow", obj, expr.String(), subj, false, childTraces...), nil

	default:
		return false, math.MaxInt, nil, fmt.Errorf("unsupported rewrite kind %q", expr.Kind)
	}
}

func wrapTrace(enabled bool, kind string, obj tuple.ObjectRef, rel string, subj tuple.SubjectRef, allowed bool, children ...*TraceNode) *TraceNode {
	if !enabled {
		return nil
	}
	return &TraceNode{
		Kind:     kind,
		Object:   obj.String(),
		Relation: rel,
		Subject:  subj.String(),
		Allowed:  allowed,
		Children: nonNilTraces(children...),
	}
}

func nonNilTraces(in ...*TraceNode) []*TraceNode {
	var out []*TraceNode
	for _, n := range in {
		if n != nil {
			out = append(out, n)
		}
	}
	return out
}

// Expand materializes the bounded Zanzibar Userset Tree for (req.Object, req.Relation).
func (e *Engine) Expand(ctx context.Context, req ExpandRequest) (ExpandResponse, error) {
	if err := req.Object.Validate(); err != nil {
		return ExpandResponse{}, err
	}
	if err := tuple.ValidateIdent("relation", req.Relation); err != nil {
		return ExpandResponse{}, err
	}
	td := e.schema.Type(req.Object.Type)
	if td == nil || !td.HasMember(req.Relation) {
		return ExpandResponse{}, fmt.Errorf("%w: %s#%s", ErrUnknownTypeOrRelation, req.Object.Type, req.Relation)
	}

	tx, err := e.store.BeginRead(ctx)
	if err != nil {
		return ExpandResponse{}, err
	}
	defer func() { _ = tx.Close() }()

	rev := tx.Revision()
	if rev < req.MinRevision {
		return ExpandResponse{}, fmt.Errorf("%w: store=%d < min=%d", ErrStaleRevision, rev, req.MinRevision)
	}

	ec := &expandCtx{
		tx:         tx,
		maxNodes:   e.maxExpandNodes,
		inProgress: make(map[nodeVisitKey]bool),
	}
	tree, err := e.expandNode(ctx, ec, req.Object, req.Relation, 0)
	if err != nil {
		return ExpandResponse{}, err
	}
	return ExpandResponse{Revision: rev, Tree: tree, Truncated: ec.truncated}, nil
}

type expandCtx struct {
	tx         store.ReadTx
	nodes      int
	maxNodes   int
	truncated  bool
	inProgress map[nodeVisitKey]bool
}

func (ec *expandCtx) readRelationTuplesBounded(ctx context.Context, obj tuple.ObjectRef, rel string) ([]tuple.Tuple, error) {
	rem := ec.maxNodes - ec.nodes
	if rem <= 0 {
		ec.truncated = true
		return nil, nil
	}
	// Fetch at most rem+1 tuples scoped to (obj, rel) so huge objects stay strictly memory-bounded.
	tuples, err := ec.tx.ReadTuples(ctx, store.Filter{
		ObjectType: obj.Type,
		ObjectID:   obj.ID,
		Relation:   rel,
	}, rem+1, 0)
	if err != nil {
		return nil, err
	}
	if len(tuples) > rem {
		ec.truncated = true
		return tuples[:rem], nil
	}
	return tuples, nil
}

func (e *Engine) expandNode(ctx context.Context, ec *expandCtx, obj tuple.ObjectRef, rel string, depth int) (*ExpandNode, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if depth > e.maxDepth || ec.nodes >= ec.maxNodes {
		ec.truncated = true
		return &ExpandNode{Kind: "truncated", Object: obj.String(), Relation: rel}, nil
	}
	ec.nodes++

	vk := nodeVisitKey{objType: obj.Type, objID: obj.ID, rel: rel}
	if ec.inProgress[vk] {
		return &ExpandNode{Kind: "cycle", Object: obj.String(), Relation: rel}, nil
	}
	ec.inProgress[vk] = true
	defer delete(ec.inProgress, vk)

	td := e.schema.Type(obj.Type)
	if td == nil {
		return &ExpandNode{Kind: "leaf", Object: obj.String(), Relation: rel}, nil
	}
	if perm := td.Permission(rel); perm != nil {
		return e.expandExpr(ctx, ec, obj, perm.Expr, depth)
	}
	relDef := td.Relation(rel)
	if relDef == nil {
		return &ExpandNode{Kind: "leaf", Object: obj.String(), Relation: rel}, nil
	}

	tuples, err := ec.readRelationTuplesBounded(ctx, obj, rel)
	if err != nil {
		return nil, err
	}
	node := &ExpandNode{Kind: "leaf", Object: obj.String(), Relation: rel}
	for _, t := range tuples {
		if !relDef.AllowsSubject(t.Subject) {
			continue
		}
		if ec.nodes >= ec.maxNodes {
			ec.truncated = true
			break
		}
		if t.Subject.IsUserset() {
			child, err := e.expandNode(ctx, ec, t.Subject.Object(), t.Subject.Relation, depth+1)
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, child)
		} else {
			ec.nodes++
			node.Subjects = append(node.Subjects, t.Subject.String())
		}
	}
	return node, nil
}

func (e *Engine) expandExpr(ctx context.Context, ec *expandCtx, obj tuple.ObjectRef, expr *schema.RewriteExpr, depth int) (*ExpandNode, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ec.nodes >= ec.maxNodes {
		ec.truncated = true
		return &ExpandNode{Kind: "truncated", Object: obj.String(), Relation: expr.String()}, nil
	}

	switch expr.Kind {
	case schema.RewriteDirect:
		return e.expandNode(ctx, ec, obj, expr.Relation, depth+1)
	case schema.RewriteUnion, schema.RewriteIntersection, schema.RewriteExclusion:
		ec.nodes++
		left, err := e.expandExpr(ctx, ec, obj, expr.Left, depth)
		if err != nil {
			return nil, err
		}
		right, err := e.expandExpr(ctx, ec, obj, expr.Right, depth)
		if err != nil {
			return nil, err
		}
		return &ExpandNode{
			Kind:     string(expr.Kind),
			Object:   obj.String(),
			Relation: expr.String(),
			Children: []*ExpandNode{left, right},
		}, nil
	case schema.RewriteArrow:
		ec.nodes++
		td := e.schema.Type(obj.Type)
		tsRel := td.Relation(expr.Tupleset)
		tuples, err := ec.readRelationTuplesBounded(ctx, obj, expr.Tupleset)
		if err != nil {
			return nil, err
		}
		node := &ExpandNode{Kind: "arrow", Object: obj.String(), Relation: expr.String()}
		for _, t := range tuples {
			if !tsRel.AllowsSubject(t.Subject) || t.Subject.IsWildcard() || t.Subject.IsUserset() {
				continue
			}
			if ec.nodes >= ec.maxNodes {
				ec.truncated = true
				break
			}
			targetTD := e.schema.Type(t.Subject.Type)
			if targetTD == nil || !targetTD.HasMember(expr.Computed) {
				continue
			}
			child, err := e.expandNode(ctx, ec, t.Subject.Object(), expr.Computed, depth+1)
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, child)
		}
		return node, nil
	default:
		return nil, fmt.Errorf("unsupported rewrite kind %q", expr.Kind)
	}
}

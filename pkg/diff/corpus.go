package diff

import (
	"context"
	"sort"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/engine"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const (
	// DefaultCorpusMaxChecks caps Tier-2 live-store migration checks per run.
	DefaultCorpusMaxChecks = 10000
)

// CorpusOptions tunes Tier-2 live-store blast-radius evaluation.
type CorpusOptions struct {
	MaxChecks      int
	SymbolicOpt    Options
	SymbolicReport *DiffReport // Optional precomputed Tier-1 report to avoid recomputation.
}

// ImpactEntry records one concrete (object, permission, subject) whose verdict changed on the live store.
type ImpactEntry struct {
	Object     string `json:"object"`
	Permission string `json:"permission"`
	Subject    string `json:"subject"`
}

// CorpusImpactReport summarizes live-store privilege deltas for a schema migration.
type CorpusImpactReport struct {
	Revision               store.Revision `json:"revision"`
	ChecksRun              int            `json:"checks_run"`
	Truncated              bool           `json:"truncated"`
	SkippedEquivalentPerms int            `json:"skipped_equivalent_perms"`
	Gained                 []ImpactEntry  `json:"gained,omitempty"`
	Lost                   []ImpactEntry  `json:"lost,omitempty"`
}

// AnalyzeStoreImpact computes concrete blast-radius privilege deltas on a live tuple store:
// (1) skips permissions proven equivalent by Tier-1 symbolic diff,
// (2) pins a single ReadTx snapshot to discover deterministic candidate objects & subjects,
// (3) evaluates pairs up to MaxChecks using Engine.Check() under oldS and newS.
func AnalyzeStoreImpact(
	ctx context.Context,
	oldS, newS *schema.Schema,
	st store.Store,
	opts CorpusOptions,
) (*CorpusImpactReport, error) {
	maxChecks := opts.MaxChecks
	if maxChecks <= 0 {
		maxChecks = DefaultCorpusMaxChecks
	}

	symReport := opts.SymbolicReport
	if symReport == nil {
		var err error
		symReport, err = CompareSchemas(ctx, oldS, newS, opts.SymbolicOpt)
		if err != nil {
			return nil, err
		}
	}

	var changedPerms []PermissionDiff
	skipped := 0
	for _, p := range symReport.Permissions {
		// Only skip permissions proven EXACTLY equivalent; bounded-equivalent
		// permissions still benefit from concrete verification against live data.
		if p.Verdict == VerdictEquivalent && p.ExactProof {
			skipped++
			continue
		}
		if p.Verdict == VerdictAdded || p.Verdict == VerdictRemoved {
			continue
		}
		changedPerms = append(changedPerms, p)
	}

	tx, err := st.BeginRead(ctx)
	if err != nil {
		return nil, err
	}
	rev := tx.Revision()

	neededObjTypes := make(map[string]bool)
	for _, p := range changedPerms {
		neededObjTypes[p.Type] = true
	}

	objsByType := make(map[string]map[tuple.ObjectRef]struct{})
	subjectsSet := make(map[tuple.SubjectRef]struct{})

	err = tx.ReadAllTuples(ctx, func(t tuple.Tuple) error {
		if neededObjTypes[t.Object.Type] {
			m := objsByType[t.Object.Type]
			if m == nil {
				m = make(map[tuple.ObjectRef]struct{})
				objsByType[t.Object.Type] = m
			}
			m[t.Object] = struct{}{}
		}
		if t.Subject.IsWildcard() {
			// Synthesize a concrete probe subject so wildcard-only access deltas are tested.
			subjectsSet[tuple.SubjectRef{Type: t.Subject.Type, ID: "__wildcard_probe__"}] = struct{}{}
		} else if !t.Subject.IsUserset() {
			subjectsSet[t.Subject] = struct{}{}
		}
		return nil
	})
	_ = tx.Close()
	if err != nil {
		return nil, err
	}

	subjects := make([]tuple.SubjectRef, 0, len(subjectsSet))
	for s := range subjectsSet {
		subjects = append(subjects, s)
	}
	sort.Slice(subjects, func(i, j int) bool { return subjects[i].String() < subjects[j].String() })

	engOld := engine.New(oldS, st, engine.Config{CacheCapacity: 16384})
	engNew := engine.New(newS, st, engine.Config{CacheCapacity: 16384})

	out := &CorpusImpactReport{
		Revision:               rev,
		SkippedEquivalentPerms: skipped,
	}

	for _, p := range changedPerms {
		objMap := objsByType[p.Type]
		objs := make([]tuple.ObjectRef, 0, len(objMap))
		for o := range objMap {
			objs = append(objs, o)
		}
		sort.Slice(objs, func(i, j int) bool { return objs[i].String() < objs[j].String() })

		for _, o := range objs {
			for _, subj := range subjects {
				if out.ChecksRun >= maxChecks {
					out.Truncated = true
					return out, nil
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				out.ChecksRun++
				req := engine.CheckRequest{
					Object:      o,
					Relation:    p.Permission,
					Subject:     subj,
					MinRevision: rev,
				}
				rOld, err := engOld.Check(ctx, req)
				if err != nil {
					return nil, err
				}
				rNew, err := engNew.Check(ctx, req)
				if err != nil {
					return nil, err
				}
				if !rOld.Allowed && rNew.Allowed {
					out.Gained = append(out.Gained, ImpactEntry{
						Object:     o.String(),
						Permission: p.Permission,
						Subject:    subj.String(),
					})
				} else if rOld.Allowed && !rNew.Allowed {
					out.Lost = append(out.Lost, ImpactEntry{
						Object:     o.String(),
						Permission: p.Permission,
						Subject:    subj.String(),
					})
				}
			}
		}
	}

	return out, nil
}

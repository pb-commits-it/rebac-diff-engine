package diff

import (
	"context"
	"fmt"
	"sort"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/engine"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

// VerifyWitnessSoundness executes the independent concrete Engine.Check() against
// both oldS and newS on witness w. If expectWidening is true, asserts old=false and new=true;
// otherwise asserts old=true and new=false. Any disagreement returns ErrSoundnessViolation.
func VerifyWitnessSoundness(ctx context.Context, oldS, newS *schema.Schema, w Witness, expectWidening bool) error {
	return verifyWitnessWithDepth(ctx, oldS, newS, w, expectWidening, engine.DefaultMaxDepth)
}

func verifyWitnessWithDepth(ctx context.Context, oldS, newS *schema.Schema, w Witness, expectWidening bool, maxDepth int) error {
	oldAllowed, newAllowed, err := evalConcretePair(ctx, oldS, newS, w.Object, w.Relation, w.Subject, w.Tuples, maxDepth)
	if err != nil {
		return fmt.Errorf("%w: concrete evaluation error: %w", ErrSoundnessViolation, err)
	}
	if expectWidening {
		if oldAllowed || !newAllowed {
			return fmt.Errorf("%w: expected widening (old=false, new=true) on %s#%s for %s, got (old=%v, new=%v)",
				ErrSoundnessViolation, w.Object, w.Relation, w.Subject, oldAllowed, newAllowed)
		}
		return nil
	}
	if !oldAllowed || newAllowed {
		return fmt.Errorf("%w: expected narrowing (old=true, new=false) on %s#%s for %s, got (old=%v, new=%v)",
			ErrSoundnessViolation, w.Object, w.Relation, w.Subject, oldAllowed, newAllowed)
	}
	return nil
}

func evalConcretePair(
	ctx context.Context,
	oldS, newS *schema.Schema,
	obj tuple.ObjectRef,
	rel string,
	subj tuple.SubjectRef,
	tuples []tuple.Tuple,
	maxDepth int,
) (oldAllowed bool, newAllowed bool, err error) {
	st := store.NewMemStore()
	defer func() { _ = st.Close() }()
	if len(tuples) > 0 {
		if _, wErr := st.WriteTuples(ctx, tuples, nil); wErr != nil {
			return false, false, wErr
		}
	}
	cfg := engine.Config{
		MaxDepth:       maxDepth,
		DisableCache:   true,
		DisableLeopard: true,
	}
	engOld := engine.New(oldS, st, cfg)
	engNew := engine.New(newS, st, cfg)
	req := engine.CheckRequest{Object: obj, Relation: rel, Subject: subj}
	rOld, err := engOld.Check(ctx, req)
	if err != nil {
		return false, false, err
	}
	rNew, err := engNew.Check(ctx, req)
	if err != nil {
		return false, false, err
	}
	return rOld.Allowed, rNew.Allowed, nil
}

// extractAndVerifyWitness materializes the raw SAT model into concrete tuples,
// verifies the raw unminimized witness against Engine.Check() before reduction,
// and then greedily reduces to a 1-minimal human-readable counterexample.
func extractAndVerifyWitness(
	ctx context.Context,
	oldS, newS *schema.Schema,
	enc *symbolicEncoder,
	permName string,
	model []bool,
	expectWidening bool,
	depth int,
) (*Witness, error) {
	var raw []tuple.Tuple
	for v := 1; v < len(enc.varTuples) && v < len(model); v++ {
		if model[v] && enc.varTuples[v].Relation != "" {
			raw = append(raw, enc.varTuples[v])
		}
	}
	sort.Slice(raw, func(i, j int) bool { return tuple.Compare(raw[i], raw[j]) < 0 })

	checkDepth := max(engine.DefaultMaxDepth, depth*max(enc.numSCCs, 1)+8)
	rawWitness := Witness{
		Object:     enc.rootObj,
		Relation:   permName,
		Subject:    enc.querySubj,
		Tuples:     raw,
		OldAllowed: !expectWidening,
		NewAllowed: expectWidening,
	}

	// Mandatory raw-first concrete soundness gate prior to minimization.
	if err := verifyWitnessWithDepth(ctx, oldS, newS, rawWitness, expectWidening, checkDepth); err != nil {
		return nil, err
	}

	// Greedy 1-minimal reduction preserving exact concrete divergence.
	minimal := make([]tuple.Tuple, len(raw))
	copy(minimal, raw)
	for i := len(minimal) - 1; i >= 0; i-- {
		cand := make([]tuple.Tuple, 0, len(minimal)-1)
		cand = append(cand, minimal[:i]...)
		cand = append(cand, minimal[i+1:]...)
		oldA, newA, err := evalConcretePair(ctx, oldS, newS, enc.rootObj, permName, enc.querySubj, cand, checkDepth)
		if err != nil {
			continue
		}
		if expectWidening && !oldA && newA {
			minimal = cand
		} else if !expectWidening && oldA && !newA {
			minimal = cand
		}
	}

	return &Witness{
		Object:     enc.rootObj,
		Relation:   permName,
		Subject:    enc.querySubj,
		Tuples:     minimal,
		OldAllowed: !expectWidening,
		NewAllowed: expectWidening,
	}, nil
}

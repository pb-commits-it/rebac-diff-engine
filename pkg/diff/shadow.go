package diff

import (
	"context"
	"fmt"
	"time"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

// ShadowKind classifies static policy-shadowing and dead-rule findings.
type ShadowKind string

const (
	ShadowDeadArrow           ShadowKind = "DEAD_ARROW"
	ShadowUnreachablePerm     ShadowKind = "UNREACHABLE_PERMISSION"
	ShadowUnionBranch         ShadowKind = "SHADOWED_UNION_BRANCH"
	ShadowDeadExclusion       ShadowKind = "DEAD_EXCLUSION"
	ShadowContextualExclusion ShadowKind = "SHADOWED_EXCLUSION"
	ShadowTotalAnnihilation   ShadowKind = "TOTAL_EXCLUSION_ANNIHILATION"
	ShadowEmptyIntersection   ShadowKind = "EMPTY_INTERSECTION"
	ShadowRedundantIntersect  ShadowKind = "REDUNDANT_INTERSECTION"
)

// ShadowFinding describes one policy-shadowing or dead-rewrite defect.
type ShadowFinding struct {
	Kind       ShadowKind  `json:"kind"`
	Type       string      `json:"type"`
	Permission string      `json:"permission"`
	Expression string      `json:"expression"`
	Message    string      `json:"message"`
	ExactProof bool        `json:"exact_proof"`
	Span       schema.Span `json:"span,omitempty"`
}

// ShadowReport holds all shadowing diagnostics discovered in a single schema.
type ShadowReport struct {
	Findings   []ShadowFinding `json:"findings"`
	DurationMS float64         `json:"duration_ms"`
}

// AuditShadowing verifies a single schema for dead arrows, unreachable permissions,
// shadowed union branches, locally dead & contextually shadowed exclusions, and
// empty or redundant intersections across every candidate subject type.
func AuditShadowing(ctx context.Context, s *schema.Schema, opts Options) (*ShadowReport, error) {
	start := time.Now()
	opts = normalizeOptions(opts)
	deadline := start.Add(opts.Timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	report := &ShadowReport{}

	// 1. Dead arrows from static schema analysis.
	for _, da := range s.DeadArrows() {
		report.Findings = append(report.Findings, ShadowFinding{
			Kind:       ShadowDeadArrow,
			Type:       da.Type,
			Permission: da.Permission,
			Expression: da.Tupleset + "->" + da.Computed,
			Message:    fmt.Sprintf("arrow %s->%s targets zero types defining %q", da.Tupleset, da.Computed, da.Computed),
			ExactProof: true,
			Span:       da.Span,
		})
	}

	subjectTypes := collectAllTypes(s)

	for _, td := range s.Types {
		for _, perm := range td.Permissions {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			nr := schema.NodeRef{Type: td.Name, Name: perm.Name}
			cone := analyzeCone(s, nr)
			effK := opts.InstancesPerType
			if cone.maxArrowUsersetUnderAndOrExcl >= 3 && effK < cone.maxArrowUsersetUnderAndOrExcl {
				effK = min(cone.maxArrowUsersetUnderAndOrExcl, 4)
			}
			exact := !cone.hasCycle && cone.totalArrowUsersetTerms <= effK

			// Build one encoder per (subjectType, selfObj) for this permission.
			var encs []*symbolicEncoder
			for _, st := range subjectTypes {
				selfModes := []bool{false}
				if st == td.Name {
					selfModes = append(selfModes, true)
				}
				for _, selfObj := range selfModes {
					enc, encErr := buildSingleEncoder(ctx, deadline, s, td.Name, st, selfObj, effK, opts.Depth)
					if encErr != nil {
						return nil, encErr
					}
					encs = append(encs, enc)
				}
			}

			budget := SATBudget{MaxConflicts: opts.MaxConflicts, Deadline: deadline}

			// Helper: returns true iff formula(enc) is UNSAT across every subject type.
			allUNSAT := func(evalPair func(enc *symbolicEncoder) []int) (bool, error) {
				for _, enc := range encs {
					assumes := evalPair(enc)
					res := enc.solver.Solve(budget, assumes...)
					switch res.Status {
					case StatusUnknown:
						return false, fmt.Errorf("%w: shadow audit on %s#%s", ErrSolverBudgetExceeded, td.Name, perm.Name)
					case StatusSAT:
						return false, nil
					}
				}
				return true, nil
			}

			// 2. Unreachable permission: UNSAT(Eval(T#P)) for all subject types.
			unreach, err := allUNSAT(func(enc *symbolicEncoder) []int {
				return []int{enc.oldLits[enc.rootObj][nr]}
			})
			if err != nil {
				return nil, err
			}
			if unreach {
				report.Findings = append(report.Findings, ShadowFinding{
					Kind:       ShadowUnreachablePerm,
					Type:       td.Name,
					Permission: perm.Name,
					Expression: perm.Expr.String(),
					Message:    fmt.Sprintf("permission %s#%s is unsatisfiable for every subject type", td.Name, perm.Name),
					ExactProof: exact,
					Span:       perm.Span,
				})
				continue
			}

			// 3. Walk every sub-expression inside perm.Expr for local and contextual shadowing.
			if err := auditSubExpr(s, td, perm, perm.Expr, allUNSAT, exact, report); err != nil {
				return nil, err
			}
		}
	}

	report.DurationMS = float64(time.Since(start).Microseconds()) / 1000.0
	return report, nil
}

func auditSubExpr(
	s *schema.Schema,
	td *schema.TypeDef,
	perm *schema.PermissionDef,
	e *schema.RewriteExpr,
	allUNSAT func(func(*symbolicEncoder) []int) (bool, error),
	exact bool,
	report *ShadowReport,
) error {
	if e == nil {
		return nil
	}

	encodeSub := func(enc *symbolicEncoder, sub *schema.RewriteExpr) int {
		return enc.encodeExpr(s, enc.rootObj, sub, func(obj tuple.ObjectRef, ref schema.NodeRef) int {
			if m := enc.oldLits[obj]; m != nil {
				return m[ref]
			}
			return LitFalse
		})
	}

	switch e.Kind {
	case schema.RewriteUnion:
		// Check whether right branch is subsumed by left: UNSAT(right && !left) across all S_u.
		rightSubsumed, err := allUNSAT(func(enc *symbolicEncoder) []int {
			l := encodeSub(enc, e.Left)
			r := encodeSub(enc, e.Right)
			return []int{r, NegLit(l)}
		})
		if err != nil {
			return err
		}
		if rightSubsumed {
			report.Findings = append(report.Findings, ShadowFinding{
				Kind:       ShadowUnionBranch,
				Type:       td.Name,
				Permission: perm.Name,
				Expression: e.String(),
				Message:    fmt.Sprintf("right union branch %q is completely shadowed by %q", e.Right.String(), e.Left.String()),
				ExactProof: exact,
				Span:       e.Span,
			})
		} else {
			// Check whether left branch is subsumed by right: UNSAT(left && !right).
			leftSubsumed, err := allUNSAT(func(enc *symbolicEncoder) []int {
				l := encodeSub(enc, e.Left)
				r := encodeSub(enc, e.Right)
				return []int{l, NegLit(r)}
			})
			if err != nil {
				return err
			}
			if leftSubsumed {
				report.Findings = append(report.Findings, ShadowFinding{
					Kind:       ShadowUnionBranch,
					Type:       td.Name,
					Permission: perm.Name,
					Expression: e.String(),
					Message:    fmt.Sprintf("left union branch %q is completely shadowed by %q", e.Left.String(), e.Right.String()),
					ExactProof: exact,
					Span:       e.Span,
				})
			}
		}

	case schema.RewriteExclusion:
		// Local dead exclusion: UNSAT(left && right) across all S_u.
		deadLocal, err := allUNSAT(func(enc *symbolicEncoder) []int {
			l := encodeSub(enc, e.Left)
			r := encodeSub(enc, e.Right)
			return []int{l, r}
		})
		if err != nil {
			return err
		}
		if deadLocal {
			report.Findings = append(report.Findings, ShadowFinding{
				Kind:       ShadowDeadExclusion,
				Type:       td.Name,
				Permission: perm.Name,
				Expression: e.String(),
				Message:    fmt.Sprintf("exclusion %q never intersects %q for any subject type (dead exclusion)", e.Right.String(), e.Left.String()),
				ExactProof: exact,
				Span:       e.Span,
			})
		} else {
			// Total annihilation: UNSAT(left && !right) across all S_u.
			annihilated, err := allUNSAT(func(enc *symbolicEncoder) []int {
				l := encodeSub(enc, e.Left)
				r := encodeSub(enc, e.Right)
				return []int{l, NegLit(r)}
			})
			if err != nil {
				return err
			}
			if annihilated {
				report.Findings = append(report.Findings, ShadowFinding{
					Kind:       ShadowTotalAnnihilation,
					Type:       td.Name,
					Permission: perm.Name,
					Expression: e.String(),
					Message:    fmt.Sprintf("exclusion %q annihilates %q completely (always false)", e.Right.String(), e.Left.String()),
					ExactProof: exact,
					Span:       e.Span,
				})
			} else {
				// Contextual exclusion shadowing:
				// Replace this exclusion node e=(a - b) with a inside perm.Expr;
				// if Eval(perm[e := a]) && !Eval(perm) is UNSAT across all subject types,
				// the exclusion has zero net effect on the enclosing permission.
				relaxed := replaceSubExpr(perm.Expr, e, e.Left)
				ctxShadowed, err := allUNSAT(func(enc *symbolicEncoder) []int {
					origLit := enc.oldLits[enc.rootObj][schema.NodeRef{Type: td.Name, Name: perm.Name}]
					relaxLit := encodeSub(enc, relaxed)
					return []int{relaxLit, NegLit(origLit)}
				})
				if err != nil {
					return err
				}
				if ctxShadowed {
					report.Findings = append(report.Findings, ShadowFinding{
						Kind:       ShadowContextualExclusion,
						Type:       td.Name,
						Permission: perm.Name,
						Expression: e.String(),
						Message:    fmt.Sprintf("exclusion %q is contextually shadowed by enclosing permission %s#%s (zero net effect)", e.String(), td.Name, perm.Name),
						ExactProof: exact,
						Span:       e.Span,
					})
				}
			}
		}

	case schema.RewriteIntersection:
		// Empty intersection: UNSAT(left && right) across all S_u.
		empty, err := allUNSAT(func(enc *symbolicEncoder) []int {
			l := encodeSub(enc, e.Left)
			r := encodeSub(enc, e.Right)
			return []int{l, r}
		})
		if err != nil {
			return err
		}
		if empty {
			report.Findings = append(report.Findings, ShadowFinding{
				Kind:       ShadowEmptyIntersection,
				Type:       td.Name,
				Permission: perm.Name,
				Expression: e.String(),
				Message:    fmt.Sprintf("intersection %q & %q is unsatisfiable for every subject type", e.Left.String(), e.Right.String()),
				ExactProof: exact,
				Span:       e.Span,
			})
		} else {
			// Redundant right term: UNSAT(left && !right).
			redR, err := allUNSAT(func(enc *symbolicEncoder) []int {
				l := encodeSub(enc, e.Left)
				r := encodeSub(enc, e.Right)
				return []int{l, NegLit(r)}
			})
			if err != nil {
				return err
			}
			if redR {
				report.Findings = append(report.Findings, ShadowFinding{
					Kind:       ShadowRedundantIntersect,
					Type:       td.Name,
					Permission: perm.Name,
					Expression: e.String(),
					Message:    fmt.Sprintf("right intersection term %q is already implied by %q", e.Right.String(), e.Left.String()),
					ExactProof: exact,
					Span:       e.Span,
				})
			} else {
				redL, err := allUNSAT(func(enc *symbolicEncoder) []int {
					l := encodeSub(enc, e.Left)
					r := encodeSub(enc, e.Right)
					return []int{r, NegLit(l)}
				})
				if err != nil {
					return err
				}
				if redL {
					report.Findings = append(report.Findings, ShadowFinding{
						Kind:       ShadowRedundantIntersect,
						Type:       td.Name,
						Permission: perm.Name,
						Expression: e.String(),
						Message:    fmt.Sprintf("left intersection term %q is already implied by %q", e.Left.String(), e.Right.String()),
						ExactProof: exact,
						Span:       e.Span,
					})
				}
			}
		}
	}

	if err := auditSubExpr(s, td, perm, e.Left, allUNSAT, exact, report); err != nil {
		return err
	}
	return auditSubExpr(s, td, perm, e.Right, allUNSAT, exact, report)
}

func replaceSubExpr(root, target, replacement *schema.RewriteExpr) *schema.RewriteExpr {
	if root == nil {
		return nil
	}
	if root == target {
		return replacement.Clone()
	}
	cp := *root
	cp.Left = replaceSubExpr(root.Left, target, replacement)
	cp.Right = replaceSubExpr(root.Right, target, replacement)
	return &cp
}

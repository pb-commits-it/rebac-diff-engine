package schema

import (
	"fmt"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

type depEdge struct {
	to  NodeRef
	neg bool
}

// Validate checks every type, relation, permission, tupleset constraint,
// cross-type stratification invariant, and computes Leopard eligibility and dead arrows.
func (s *Schema) Validate() error {
	if s == nil {
		return fmt.Errorf("%w: nil schema", ErrSyntax)
	}
	if len(s.Types) > MaxTypes {
		return fmt.Errorf("%w: %d types exceeds limit %d", ErrSyntax, len(s.Types), MaxTypes)
	}

	s.typeByName = make(map[string]*TypeDef, len(s.Types))
	for _, td := range s.Types {
		if err := tuple.ValidateIdent("type name", td.Name); err != nil {
			return fmt.Errorf("%w: %w", ErrSyntax, err)
		}
		if _, exists := s.typeByName[td.Name]; exists {
			return fmt.Errorf("%w: type %q", ErrDuplicateName, td.Name)
		}
		s.typeByName[td.Name] = td

		td.relByName = make(map[string]*RelationDef, len(td.Relations))
		td.permByName = make(map[string]*PermissionDef, len(td.Permissions))
		for _, r := range td.Relations {
			if err := tuple.ValidateIdent("relation name", r.Name); err != nil {
				return fmt.Errorf("%w: %w", ErrSyntax, err)
			}
			if _, exists := td.relByName[r.Name]; exists {
				return fmt.Errorf("%w: relation %s#%s", ErrDuplicateName, td.Name, r.Name)
			}
			if len(r.SubjectTypes) == 0 {
				return fmt.Errorf("%w: relation %s#%s must declare at least one subject type", ErrSyntax, td.Name, r.Name)
			}
			td.relByName[r.Name] = r
		}
		for _, p := range td.Permissions {
			if err := tuple.ValidateIdent("permission name", p.Name); err != nil {
				return fmt.Errorf("%w: %w", ErrSyntax, err)
			}
			if _, exists := td.relByName[p.Name]; exists {
				return fmt.Errorf("%w: permission %s#%s collides with relation", ErrDuplicateName, td.Name, p.Name)
			}
			if _, exists := td.permByName[p.Name]; exists {
				return fmt.Errorf("%w: permission %s#%s", ErrDuplicateName, td.Name, p.Name)
			}
			if p.Expr == nil {
				return fmt.Errorf("%w: permission %s#%s has nil expression", ErrSyntax, td.Name, p.Name)
			}
			td.permByName[p.Name] = p
		}
	}

	// Validate all subject type references on relations.
	for _, td := range s.Types {
		for _, r := range td.Relations {
			seen := make(map[string]bool, len(r.SubjectTypes))
			for _, st := range r.SubjectTypes {
				targetType := s.typeByName[st.Type]
				if targetType == nil {
					return fmt.Errorf("%w: relation %s#%s references unknown type %q", ErrUnknownReference, td.Name, r.Name, st.Type)
				}
				if st.Wildcard && st.Relation != "" {
					return fmt.Errorf("%w: relation %s#%s wildcard %s cannot also specify relation", ErrSyntax, td.Name, r.Name, st.String())
				}
				if st.Relation != "" && !targetType.HasMember(st.Relation) {
					return fmt.Errorf("%w: relation %s#%s references unknown userset %s#%s", ErrUnknownReference, td.Name, r.Name, st.Type, st.Relation)
				}
				key := st.String()
				if seen[key] {
					return fmt.Errorf("%w: duplicate subject type %q on %s#%s", ErrDuplicateName, key, td.Name, r.Name)
				}
				seen[key] = true
			}
		}
	}

	// Validate all permission expressions, build full cross-type dependency graph,
	// detect dead arrows, and record local monotonicity.
	var nodes []NodeRef
	edges := make(map[NodeRef][]depEdge)
	locallyMonotone := make(map[NodeRef]bool)
	s.deadArrows = nil

	for _, td := range s.Types {
		for _, r := range td.Relations {
			u := NodeRef{Type: td.Name, Name: r.Name}
			nodes = append(nodes, u)
			locallyMonotone[u] = true
			for _, st := range r.SubjectTypes {
				if st.Relation != "" {
					edges[u] = append(edges[u], depEdge{
						to:  NodeRef{Type: st.Type, Name: st.Relation},
						neg: false,
					})
				}
			}
		}
		for _, p := range td.Permissions {
			u := NodeRef{Type: td.Name, Name: p.Name}
			nodes = append(nodes, u)
			mono := true
			nodeCount := 0
			if err := s.validateExpr(td, p, p.Expr, 1, &nodeCount, false, &edges, &mono); err != nil {
				return err
			}
			locallyMonotone[u] = mono
		}
	}

	// Tarjan SCC on full cross-type dependency graph (deterministic order over nodes).
	sccs := tarjanSCC(nodes, edges)
	sccOf := make(map[NodeRef]int, len(nodes))
	for id, comp := range sccs {
		for _, n := range comp {
			sccOf[n] = id
		}
	}

	s.cyclicNodes = make(map[NodeRef]bool)
	for id, comp := range sccs {
		if len(comp) > 1 {
			for _, n := range comp {
				s.cyclicNodes[n] = true
			}
		}
		for _, u := range comp {
			for _, e := range edges[u] {
				if e.to == u {
					s.cyclicNodes[u] = true
				}
				if sccOf[e.to] == id && e.neg {
					return fmt.Errorf("%w: %s depends negatively on %s inside cycle", ErrNegativeCycle, u.String(), e.to.String())
				}
			}
		}
	}

	// Compute topological strata: Tarjan returns SCCs in reverse topological order
	// (dependencies first, dependents last), so a single pass computes exact strata.
	sccStratum := make([]int, len(sccs))
	maxStratum := 0
	for id, comp := range sccs {
		st := 0
		for _, u := range comp {
			for _, e := range edges[u] {
				depSCC := sccOf[e.to]
				if depSCC == id {
					continue
				}
				cand := sccStratum[depSCC]
				if e.neg {
					cand++
				}
				if cand > st {
					st = cand
				}
			}
		}
		sccStratum[id] = st
		if st > maxStratum {
			maxStratum = st
		}
	}
	s.strata = make(map[NodeRef]int, len(nodes))
	s.maxStratum = maxStratum
	for id, comp := range sccs {
		for _, u := range comp {
			s.strata[u] = sccStratum[id]
		}
	}

	// Compute exact Leopard eligibility (Zanzibar §3.2.3):
	// A node is Leopard-eligible iff (1) its entire transitive dependency cone is
	// locallyMonotone (only direct relations + unions; zero &, -, ->) AND
	// (2) it belongs to a userset-referenced group subgraph (referenced as T#r in
	// at least one RelationDef, its transitive dependencies, or monotone union
	// permissions over such userset relations). Leaf document/folder relations stay
	// in durable storage rather than bloating the in-memory group index.
	sccMono := make([]bool, len(sccs))
	for id, comp := range sccs {
		ok := true
		for _, u := range comp {
			if !locallyMonotone[u] {
				ok = false
				break
			}
			for _, e := range edges[u] {
				depSCC := sccOf[e.to]
				if depSCC != id && !sccMono[depSCC] {
					ok = false
					break
				}
			}
			if !ok {
				break
			}
		}
		sccMono[id] = ok
	}

	usersetNode := make(map[NodeRef]bool)
	var queue []NodeRef
	markUserset := func(n NodeRef) {
		if !usersetNode[n] {
			usersetNode[n] = true
			queue = append(queue, n)
		}
	}
	for _, td := range s.Types {
		for _, r := range td.Relations {
			for _, st := range r.SubjectTypes {
				if st.Relation != "" {
					markUserset(NodeRef{Type: st.Type, Name: st.Relation})
				}
			}
		}
	}
	// Propagate downward to all dependencies of userset targets.
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range edges[cur] {
			markUserset(e.to)
		}
	}
	// Include intra-type monotone permissions defined purely over userset-group nodes
	// (e.g., group { relation member: ...; permission members = member }).
	for _, td := range s.Types {
		for _, p := range td.Permissions {
			nr := NodeRef{Type: td.Name, Name: p.Name}
			if !sccMono[sccOf[nr]] {
				continue
			}
			if len(edges[nr]) > 0 {
				allGroup := true
				for _, e := range edges[nr] {
					if !usersetNode[e.to] {
						allGroup = false
						break
					}
				}
				if allGroup {
					usersetNode[nr] = true
				}
			}
		}
	}

	s.leopardEligible = make(map[NodeRef]bool, len(usersetNode))
	for id, comp := range sccs {
		if !sccMono[id] {
			continue
		}
		for _, u := range comp {
			if usersetNode[u] {
				s.leopardEligible[u] = true
			}
		}
	}

	return nil
}

func (s *Schema) validateExpr(
	td *TypeDef,
	perm *PermissionDef,
	e *RewriteExpr,
	depth int,
	nodeCount *int,
	inNeg bool,
	edges *map[NodeRef][]depEdge,
	mono *bool,
) error {
	if e == nil {
		return fmt.Errorf("%w: nil expression in %s#%s", ErrSyntax, td.Name, perm.Name)
	}
	*nodeCount++
	if *nodeCount > MaxASTNodes {
		return fmt.Errorf("%w: %s#%s exceeded maximum AST node count %d", ErrMaxASTDepth, td.Name, perm.Name, MaxASTNodes)
	}
	if depth > MaxASTDepth {
		return fmt.Errorf("%w: %s#%s exceeded depth %d", ErrMaxASTDepth, td.Name, perm.Name, MaxASTDepth)
	}
	from := NodeRef{Type: td.Name, Name: perm.Name}

	switch e.Kind {
	case RewriteDirect:
		if !td.HasMember(e.Relation) {
			return fmt.Errorf("%w: %s#%s references unknown member %q", ErrUnknownReference, td.Name, perm.Name, e.Relation)
		}
		(*edges)[from] = append((*edges)[from], depEdge{
			to:  NodeRef{Type: td.Name, Name: e.Relation},
			neg: inNeg,
		})
		return nil

	case RewriteUnion:
		// Left-associative chains of the same operator share logical nesting depth;
		// distinct nested operators or parenthesized subtrees increase depth.
		lDepth := depth + 1
		if e.Left != nil && e.Left.Kind == RewriteUnion {
			lDepth = depth
		}
		if err := s.validateExpr(td, perm, e.Left, lDepth, nodeCount, inNeg, edges, mono); err != nil {
			return err
		}
		return s.validateExpr(td, perm, e.Right, depth+1, nodeCount, inNeg, edges, mono)

	case RewriteIntersection:
		*mono = false
		lDepth := depth + 1
		if e.Left != nil && e.Left.Kind == RewriteIntersection {
			lDepth = depth
		}
		if err := s.validateExpr(td, perm, e.Left, lDepth, nodeCount, inNeg, edges, mono); err != nil {
			return err
		}
		return s.validateExpr(td, perm, e.Right, depth+1, nodeCount, inNeg, edges, mono)

	case RewriteExclusion:
		*mono = false
		lDepth := depth + 1
		if e.Left != nil && e.Left.Kind == RewriteExclusion {
			lDepth = depth
		}
		if err := s.validateExpr(td, perm, e.Left, lDepth, nodeCount, inNeg, edges, mono); err != nil {
			return err
		}
		// Entire RHS of exclusion is negatively dependent (never flips back on nested exclusion).
		return s.validateExpr(td, perm, e.Right, depth+1, nodeCount, true, edges, mono)

	case RewriteArrow:
		*mono = false
		tsRel := td.Relation(e.Tupleset)
		if tsRel == nil {
			return fmt.Errorf("%w: %s#%s tupleset %q must be a direct relation on %s", ErrInvalidTupleset, td.Name, perm.Name, e.Tupleset, td.Name)
		}
		if err := tuple.ValidateIdent("computed relation", e.Computed); err != nil {
			return fmt.Errorf("%w: %w", ErrSyntax, err)
		}
		(*edges)[from] = append((*edges)[from], depEdge{
			to:  NodeRef{Type: td.Name, Name: tsRel.Name},
			neg: inNeg,
		})
		resolvedTargets := 0
		for _, st := range tsRel.SubjectTypes {
			if st.Wildcard {
				return fmt.Errorf("%w: %s#%s tupleset %q permits wildcard %s", ErrInvalidTupleset, td.Name, perm.Name, tsRel.Name, st.String())
			}
			if st.Relation != "" {
				return fmt.Errorf("%w: %s#%s tupleset %q permits userset %s", ErrInvalidTupleset, td.Name, perm.Name, tsRel.Name, st.String())
			}
			targetTD := s.typeByName[st.Type]
			if targetTD != nil && targetTD.HasMember(e.Computed) {
				resolvedTargets++
				(*edges)[from] = append((*edges)[from], depEdge{
					to:  NodeRef{Type: targetTD.Name, Name: e.Computed},
					neg: inNeg,
				})
			}
		}
		if resolvedTargets == 0 {
			s.deadArrows = append(s.deadArrows, DeadArrowWarning{
				Type:       td.Name,
				Permission: perm.Name,
				Tupleset:   e.Tupleset,
				Computed:   e.Computed,
				Span:       e.Span,
			})
		}
		return nil

	default:
		return fmt.Errorf("%w: unknown rewrite kind %q in %s#%s", ErrSyntax, e.Kind, td.Name, perm.Name)
	}
}

func tarjanSCC(nodes []NodeRef, edges map[NodeRef][]depEdge) [][]NodeRef {
	index := 0
	indices := make(map[NodeRef]int, len(nodes))
	lowlink := make(map[NodeRef]int, len(nodes))
	onStack := make(map[NodeRef]bool, len(nodes))
	var stack []NodeRef
	var sccs [][]NodeRef

	var strongConnect func(v NodeRef)
	strongConnect = func(v NodeRef) {
		index++
		indices[v] = index
		lowlink[v] = index
		stack = append(stack, v)
		onStack[v] = true

		for _, e := range edges[v] {
			w := e.to
			if indices[w] == 0 {
				strongConnect(w)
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
			var comp []NodeRef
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
			strongConnect(n)
		}
	}
	return sccs
}

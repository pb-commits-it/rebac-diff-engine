// Package diff implements pure-Go CDCL SAT solving, stratified symbolic
// Zanzibar schema-change diffing, policy-shadowing verification, and live-store
// migration impact analysis.
package diff

import (
	"time"
)

// SATStatus is the outcome of a bounded CDCL SAT solve.
type SATStatus int

const (
	// StatusSAT indicates a satisfying assignment was found.
	StatusSAT SATStatus = iota
	// StatusUNSAT indicates no satisfying assignment exists.
	StatusUNSAT
	// StatusUnknown indicates conflict or wall-clock budget was exceeded (fail-closed).
	StatusUnknown
)

func (s SATStatus) String() string {
	switch s {
	case StatusSAT:
		return "SAT"
	case StatusUNSAT:
		return "UNSAT"
	case StatusUnknown:
		return "UNKNOWN"
	default:
		return "INVALID"
	}
}

// Constant sentinel literals: LitFalse ^ 1 == LitTrue.
const (
	LitFalse = 0
	LitTrue  = 1
)

// PosLit converts a 1-indexed variable id into its positive literal encoding.
func PosLit(v int) int { return v << 1 }

// NegLit returns the logical negation of literal l.
func NegLit(l int) int { return l ^ 1 }

func litVar(l int) int { return l >> 1 }

// SATBudget bounds solver effort so pathological formulas fail closed cleanly.
type SATBudget struct {
	MaxConflicts int
	Deadline     time.Time
}

// SATResult returns the solver verdict and 1-indexed variable model on StatusSAT.
type SATResult struct {
	Status    SATStatus
	Model     []bool // indexed by variable id (1..numVars)
	Conflicts int
}

const (
	valUndef int8 = 0
	valTrue  int8 = 1
	valFalse int8 = -1
)

type satClause struct {
	lits    []int
	learned bool
}

// SATSolver is a deterministic pure-Go CDCL SAT solver supporting 2-watched
// literals, 1-UIP clause learning, VSIDS activity, Luby restarts, and incremental
// assumption queries.
type SATSolver struct {
	numVars int
	unsat   bool

	clauses []satClause
	watches [][]int // watches[lit] = list of clause indices watching lit

	assigns  []int8 // indexed by var 1..numVars
	level    []int  // decision level where var was assigned
	reason   []int  // clause index implying var, or -1 for decision/assumption
	polarity []bool // phase saving

	trail    []int // assigned literals in chronological order
	trailLim []int // trail index start for each decision level (1-indexed)
	qhead    int   // next trail index to propagate

	activity []float64
	varInc   float64
	seen     []bool
}

// NewSATSolver creates a CDCL solver pre-sized for initialVars 1-indexed variables.
func NewSATSolver(initialVars int) *SATSolver {
	s := &SATSolver{
		varInc: 1.0,
	}
	s.ensureVars(initialVars)
	return s
}

func (s *SATSolver) ensureVars(n int) {
	if n <= s.numVars {
		return
	}
	for s.numVars < n {
		s.numVars++
		for len(s.assigns) <= s.numVars {
			s.assigns = append(s.assigns, valUndef)
			s.level = append(s.level, 0)
			s.reason = append(s.reason, -1)
			s.polarity = append(s.polarity, false)
			s.activity = append(s.activity, 0)
			s.seen = append(s.seen, false)
		}
		for len(s.watches) <= 2*s.numVars+1 {
			s.watches = append(s.watches, nil)
		}
	}
}

// NewVar allocates and returns the positive literal for a fresh SAT variable.
func (s *SATSolver) NewVar() int {
	s.ensureVars(s.numVars + 1)
	return PosLit(s.numVars)
}

func (s *SATSolver) litVal(lit int) int8 {
	if lit == LitTrue {
		return valTrue
	}
	if lit == LitFalse {
		return valFalse
	}
	v := litVar(lit)
	if v > s.numVars {
		return valUndef
	}
	a := s.assigns[v]
	if a == valUndef {
		return valUndef
	}
	if (lit & 1) == 1 {
		return -a
	}
	return a
}

func (s *SATSolver) decisionLevel() int { return len(s.trailLim) }

func (s *SATSolver) newDecisionLevel() {
	s.trailLim = append(s.trailLim, len(s.trail))
}

func (s *SATSolver) enqueue(lit, reasonClause int) bool {
	v := s.litVal(lit)
	if v == valTrue {
		return true
	}
	if v == valFalse {
		return false
	}
	vr := litVar(lit)
	if (lit & 1) == 0 {
		s.assigns[vr] = valTrue
		s.polarity[vr] = true
	} else {
		s.assigns[vr] = valFalse
		s.polarity[vr] = false
	}
	s.level[vr] = s.decisionLevel()
	s.reason[vr] = reasonClause
	s.trail = append(s.trail, lit)
	return true
}

func (s *SATSolver) cancelUntil(targetLevel int) {
	if s.decisionLevel() <= targetLevel {
		return
	}
	cut := s.trailLim[targetLevel]
	for i := len(s.trail) - 1; i >= cut; i-- {
		lit := s.trail[i]
		vr := litVar(lit)
		s.assigns[vr] = valUndef
		s.reason[vr] = -1
		s.level[vr] = 0
	}
	s.trail = s.trail[:cut]
	s.trailLim = s.trailLim[:targetLevel]
	if s.qhead > cut {
		s.qhead = cut
	}
}

// AddClause adds a permanent clause to the CNF formula.
// Safe for incremental calls after Solve(): simplifies against level-0 assignments
// so watched literals are guaranteed non-false at decision level 0.
func (s *SATSolver) AddClause(lits ...int) {
	if s.unsat {
		return
	}
	s.cancelUntil(0)

	cleaned := make([]int, 0, len(lits))
	for _, l := range lits {
		if l == LitTrue {
			return // tautology
		}
		if l == LitFalse {
			continue
		}
		s.ensureVars(litVar(l))
		if v := s.litVal(l); v == valTrue {
			return // already satisfied at level 0
		} else if v == valFalse {
			continue // falsified at level 0; drop so watches never bind to level-0 false literals
		}
		dup := false
		for _, ex := range cleaned {
			if ex == l {
				dup = true
				break
			}
			if ex == NegLit(l) {
				return // tautology (l || !l)
			}
		}
		if !dup {
			cleaned = append(cleaned, l)
		}
	}

	if len(cleaned) == 0 {
		s.unsat = true
		return
	}
	if len(cleaned) == 1 {
		if !s.enqueue(cleaned[0], -1) {
			s.unsat = true
		}
		return
	}

	cid := len(s.clauses)
	s.clauses = append(s.clauses, satClause{lits: cleaned, learned: false})
	s.watches[NegLit(cleaned[0])] = append(s.watches[NegLit(cleaned[0])], cid)
	s.watches[NegLit(cleaned[1])] = append(s.watches[NegLit(cleaned[1])], cid)
}

// Tseitin gate helpers with constant folding.

// And encodes a conjunction of literals and returns its output literal.
func (s *SATSolver) And(lits ...int) int {
	filtered := make([]int, 0, len(lits))
	for _, l := range lits {
		if l == LitFalse {
			return LitFalse
		}
		if l == LitTrue {
			continue
		}
		dup := false
		for _, ex := range filtered {
			if ex == l {
				dup = true
				break
			}
			if ex == NegLit(l) {
				return LitFalse
			}
		}
		if !dup {
			filtered = append(filtered, l)
		}
	}
	if len(filtered) == 0 {
		return LitTrue
	}
	if len(filtered) == 1 {
		return filtered[0]
	}
	out := s.NewVar()
	// out => l_i  <=>  (!out || l_i)
	// (& l_i) => out <=> (out || !l_1 || ... || !l_k)
	big := make([]int, 0, len(filtered)+1)
	big = append(big, out)
	for _, l := range filtered {
		s.AddClause(NegLit(out), l)
		big = append(big, NegLit(l))
	}
	s.AddClause(big...)
	return out
}

// Or encodes a disjunction of literals and returns its output literal.
func (s *SATSolver) Or(lits ...int) int {
	filtered := make([]int, 0, len(lits))
	for _, l := range lits {
		if l == LitTrue {
			return LitTrue
		}
		if l == LitFalse {
			continue
		}
		dup := false
		for _, ex := range filtered {
			if ex == l {
				dup = true
				break
			}
			if ex == NegLit(l) {
				return LitTrue
			}
		}
		if !dup {
			filtered = append(filtered, l)
		}
	}
	if len(filtered) == 0 {
		return LitFalse
	}
	if len(filtered) == 1 {
		return filtered[0]
	}
	out := s.NewVar()
	// l_i => out <=> (out || !l_i)
	// out => (| l_i) <=> (!out || l_1 || ... || l_k)
	big := make([]int, 0, len(filtered)+1)
	big = append(big, NegLit(out))
	for _, l := range filtered {
		s.AddClause(out, NegLit(l))
		big = append(big, l)
	}
	s.AddClause(big...)
	return out
}

func (s *SATSolver) propagate() int {
	for s.qhead < len(s.trail) {
		p := s.trail[s.qhead]
		s.qhead++

		ws := s.watches[p]
		writeIdx := 0
		confl := -1
		for i := 0; i < len(ws); i++ {
			cid := ws[i]
			cl := &s.clauses[cid]
			falseLit := NegLit(p)
			if cl.lits[0] == falseLit {
				cl.lits[0], cl.lits[1] = cl.lits[1], cl.lits[0]
			}
			first := cl.lits[0]
			if s.litVal(first) == valTrue {
				ws[writeIdx] = cid
				writeIdx++
				continue
			}

			// Search for a replacement non-false watch literal.
			foundReplacement := false
			for k := 2; k < len(cl.lits); k++ {
				if s.litVal(cl.lits[k]) != valFalse {
					cl.lits[1], cl.lits[k] = cl.lits[k], cl.lits[1]
					s.watches[NegLit(cl.lits[1])] = append(s.watches[NegLit(cl.lits[1])], cid)
					foundReplacement = true
					break
				}
			}
			if foundReplacement {
				continue
			}

			// Keep watching p.
			ws[writeIdx] = cid
			writeIdx++

			if s.litVal(first) == valFalse {
				confl = cid
				// Copy remaining watches untouched.
				for j := i + 1; j < len(ws); j++ {
					ws[writeIdx] = ws[j]
					writeIdx++
				}
				break
			}
			s.enqueue(first, cid)
		}
		s.watches[p] = ws[:writeIdx]
		if confl >= 0 {
			s.qhead = len(s.trail)
			return confl
		}
	}
	return -1
}

func (s *SATSolver) bumpActivity(v int) {
	s.activity[v] += s.varInc
	if s.activity[v] > 1e100 {
		for i := 1; i <= s.numVars; i++ {
			s.activity[i] *= 1e-100
		}
		s.varInc *= 1e-100
	}
}

func (s *SATSolver) decayActivity() {
	s.varInc /= 0.95
}

func (s *SATSolver) analyze(conflCID int) ([]int, int) {
	learnt := []int{0} // slot 0 reserved for asserting 1-UIP literal
	pathC := 0
	p := -1
	idx := len(s.trail) - 1
	curLevel := s.decisionLevel()

	var touched []int
	markSeen := func(v int) {
		if !s.seen[v] {
			s.seen[v] = true
			touched = append(touched, v)
		}
	}

	cid := conflCID
	for {
		cl := s.clauses[cid]
		start := 0
		if p != -1 {
			start = 1
		}
		for i := start; i < len(cl.lits); i++ {
			q := cl.lits[i]
			v := litVar(q)
			if !s.seen[v] && s.level[v] > 0 {
				markSeen(v)
				s.bumpActivity(v)
				if s.level[v] >= curLevel {
					pathC++
				} else {
					learnt = append(learnt, q)
				}
			}
		}

		// Walk back on trail to find next seen literal at current decision level.
		for !s.seen[litVar(s.trail[idx])] {
			idx--
		}
		p = s.trail[idx]
		idx--
		s.seen[litVar(p)] = false
		pathC--
		if pathC <= 0 {
			break
		}
		cid = s.reason[litVar(p)]
	}
	learnt[0] = NegLit(p)

	for _, v := range touched {
		s.seen[v] = false
	}

	if len(learnt) == 1 {
		return learnt, 0
	}

	// Find second-highest decision level to watch at slot 1 and backjump to.
	maxIdx := 1
	maxLvl := s.level[litVar(learnt[1])]
	for i := 2; i < len(learnt); i++ {
		lvl := s.level[litVar(learnt[i])]
		if lvl > maxLvl {
			maxLvl = lvl
			maxIdx = i
		}
	}
	learnt[1], learnt[maxIdx] = learnt[maxIdx], learnt[1]
	return learnt, maxLvl
}

func (s *SATSolver) pickBranchVar() int {
	bestVar := 0
	bestAct := -1.0
	for v := 1; v <= s.numVars; v++ {
		if s.assigns[v] == valUndef {
			if bestVar == 0 || s.activity[v] > bestAct {
				bestVar = v
				bestAct = s.activity[v]
			}
		}
	}
	return bestVar
}

func luby(i int) int {
	size, seq := 1, 0
	for size < i+1 {
		seq++
		size = 2*size + 1
	}
	for size-1 != i {
		size = (size - 1) >> 1
		seq--
		i %= size
	}
	return 1 << seq
}

// Solve solves the current CNF under optional unit assumptions, bounded by budget.
func (s *SATSolver) Solve(budget SATBudget, assumptions ...int) SATResult {
	if s.unsat {
		return SATResult{Status: StatusUNSAT}
	}
	s.cancelUntil(0)

	cleanAssume := make([]int, 0, len(assumptions))
	for _, a := range assumptions {
		if a == LitFalse {
			return SATResult{Status: StatusUNSAT}
		}
		if a == LitTrue {
			continue
		}
		s.ensureVars(litVar(a))
		cleanAssume = append(cleanAssume, a)
	}

	if confl := s.propagate(); confl >= 0 {
		s.unsat = true
		return SATResult{Status: StatusUNSAT}
	}

	maxConflicts := budget.MaxConflicts
	if maxConflicts <= 0 {
		maxConflicts = 200000
	}
	hasDeadline := !budget.Deadline.IsZero()

	totalConflicts := 0
	restartCount := 0
	restartLimit := luby(0) * 100
	conflictsSinceRestart := 0
	assumeDepth := 0

	for {
		confl := s.propagate()
		if confl >= 0 {
			totalConflicts++
			conflictsSinceRestart++
			if totalConflicts > maxConflicts || (hasDeadline && totalConflicts&63 == 0 && time.Now().After(budget.Deadline)) {
				s.cancelUntil(0)
				return SATResult{Status: StatusUnknown, Conflicts: totalConflicts}
			}
			if s.decisionLevel() == 0 {
				s.unsat = true
				return SATResult{Status: StatusUNSAT, Conflicts: totalConflicts}
			}
			if s.decisionLevel() <= assumeDepth {
				// Conflict derived purely from assumptions + level-0 unit facts => UNSAT under assumptions.
				s.cancelUntil(0)
				return SATResult{Status: StatusUNSAT, Conflicts: totalConflicts}
			}

			learnt, btLevel := s.analyze(confl)
			s.cancelUntil(btLevel)
			if btLevel < assumeDepth {
				assumeDepth = btLevel
			}
			if len(learnt) == 1 {
				if !s.enqueue(learnt[0], -1) {
					s.unsat = true
					return SATResult{Status: StatusUNSAT, Conflicts: totalConflicts}
				}
			} else {
				cid := len(s.clauses)
				s.clauses = append(s.clauses, satClause{lits: learnt, learned: true})
				s.watches[NegLit(learnt[0])] = append(s.watches[NegLit(learnt[0])], cid)
				s.watches[NegLit(learnt[1])] = append(s.watches[NegLit(learnt[1])], cid)
				s.enqueue(learnt[0], cid)
			}
			s.decayActivity()
			continue
		}

		// Luby restart when conflict quota reached.
		if conflictsSinceRestart >= restartLimit {
			s.cancelUntil(0)
			assumeDepth = 0
			restartCount++
			restartLimit = luby(restartCount) * 100
			conflictsSinceRestart = 0
			continue
		}

		// Enforce all assumptions before heuristic branching.
		assumedOne := false
		for _, a := range cleanAssume {
			v := s.litVal(a)
			if v == valFalse {
				s.cancelUntil(0)
				return SATResult{Status: StatusUNSAT, Conflicts: totalConflicts}
			}
			if v == valUndef {
				s.newDecisionLevel()
				s.enqueue(a, -1)
				assumeDepth = s.decisionLevel()
				assumedOne = true
				break
			}
		}
		if assumedOne {
			continue
		}

		nextVar := s.pickBranchVar()
		if nextVar == 0 {
			model := make([]bool, s.numVars+1)
			for v := 1; v <= s.numVars; v++ {
				model[v] = s.assigns[v] == valTrue
			}
			s.cancelUntil(0)
			return SATResult{Status: StatusSAT, Model: model, Conflicts: totalConflicts}
		}

		s.newDecisionLevel()
		lit := NegLit(PosLit(nextVar))
		if s.polarity[nextVar] {
			lit = PosLit(nextVar)
		}
		s.enqueue(lit, -1)
	}
}

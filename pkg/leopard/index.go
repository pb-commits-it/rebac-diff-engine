package leopard

import (
	"context"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const snapshotRingSize = 16

// UsersetKey uniquely identifies a concrete object#relation userset node.
type UsersetKey struct {
	Type string
	ID   string
	Rel  string
}

type leafKey struct {
	Type string
	ID   string // concrete id or "*" for typed wildcard
}

// Snapshot is an immutable, lock-free RCU Leopard index pinned to a single Revision.
// Readers consult Snapshot without holding any locks.
type Snapshot struct {
	rev       store.Revision
	usersetID map[UsersetKey]uint32
	g2g       []*Bitmap           // indexed by dense usersetID; reflexive transitive ancestors
	m2g       map[leafKey]*Bitmap // concrete or typed-wildcard subject -> transitive ancestor usersets
	permUnion map[schema.NodeRef][]string
}

// Revision returns the exact store revision this snapshot represents.
func (s *Snapshot) Revision() store.Revision {
	if s == nil {
		return 0
	}
	return s.rev
}

// UsersetCount returns the number of indexed userset nodes in this snapshot.
func (s *Snapshot) UsersetCount() int {
	if s == nil {
		return 0
	}
	return len(s.usersetID)
}

// MemberCount returns the number of indexed leaf subjects in this snapshot.
func (s *Snapshot) MemberCount() int {
	if s == nil {
		return 0
	}
	return len(s.m2g)
}

// SubjectBitmaps returns the primary (and optional typed-wildcard) ancestor Roaring Bitmaps
// for subject subj. Zero allocations.
func (s *Snapshot) SubjectBitmaps(subj tuple.SubjectRef) (primary *Bitmap, wildcard *Bitmap) {
	if s == nil {
		return nil, nil
	}
	if subj.IsUserset() {
		id, ok := s.usersetID[UsersetKey{Type: subj.Type, ID: subj.ID, Rel: subj.Relation}]
		if !ok {
			return nil, nil
		}
		return s.g2g[id], nil
	}
	if subj.IsWildcard() {
		return s.m2g[leafKey{Type: subj.Type, ID: "*"}], nil
	}
	return s.m2g[leafKey{Type: subj.Type, ID: subj.ID}], s.m2g[leafKey{Type: subj.Type, ID: "*"}]
}

// HasMembership reports in O(1) whether subj belongs transitively to target
// userset (including reflexive userset queries, same-object union-permission
// closures for userset subjects, and typed wildcards).
func (s *Snapshot) HasMembership(subj tuple.SubjectRef, target UsersetKey) bool {
	if s == nil {
		return false
	}
	if subj.IsUserset() {
		// Expand subj.Relation upward through schema-implied monotone union permissions
		// on the same object (e.g., group:eng#member -> group:eng#members).
		rels := s.sameObjectPermClosure(subj.Type, subj.Relation)
		if subj.Type == target.Type && subj.ID == target.ID {
			for _, r := range rels {
				if r == target.Rel {
					return true
				}
			}
		}
		targetID, ok := s.usersetID[target]
		if !ok {
			return false
		}
		for _, r := range rels {
			if id, exists := s.usersetID[UsersetKey{Type: subj.Type, ID: subj.ID, Rel: r}]; exists {
				if s.g2g[id].Contains(targetID) {
					return true
				}
			}
		}
		return false
	}
	targetID, ok := s.usersetID[target]
	if !ok {
		return false
	}
	primary, wildcard := s.SubjectBitmaps(subj)
	if primary != nil && primary.Contains(targetID) {
		return true
	}
	if wildcard != nil && wildcard.Contains(targetID) {
		return true
	}
	return false
}

func (s *Snapshot) sameObjectPermClosure(typeName, startRel string) []string {
	out := []string{startRel}
	if len(s.permUnion) == 0 {
		return out
	}
	// Small slice membership check avoids heap map allocation on typical 1-3 element closures.
	for i := 0; i < len(out); i++ {
		cur := out[i]
		for _, parent := range s.permUnion[schema.NodeRef{Type: typeName, Name: cur}] {
			seen := false
			for _, ex := range out {
				if ex == parent {
					seen = true
					break
				}
			}
			if !seen {
				out = append(out, parent)
			}
		}
	}
	return out
}

type snapshotRing struct {
	snaps     []*Snapshot // ascending by rev, len <= snapshotRingSize
	latestRev store.Revision
	hasInit   bool
}

func (r *snapshotRing) find(rev store.Revision) (*Snapshot, bool) {
	if r == nil || !r.hasInit {
		return nil, false
	}
	for i := len(r.snaps) - 1; i >= 0; i-- {
		if r.snaps[i].rev == rev {
			return r.snaps[i], true
		}
	}
	return nil, false
}

// Index manages Leopard Roaring Bitmap transitive closure snapshots synchronized
// strictly with store Revisions via an immutable 16-revision RCU ring.
type Index struct {
	schema          *schema.Schema
	eligibleRels    []schema.NodeRef
	eligibleSet     map[schema.NodeRef]bool
	permUnion       map[schema.NodeRef][]string // (type, childMember) -> []eligibleParentPerms
	ring            atomic.Pointer[snapshotRing]
	mu              sync.Mutex
	initialized     bool
	latestRev       store.Revision
	directGroupEdge map[UsersetKey]map[UsersetKey]struct{} // child -> set of direct parent usersets
	directLeafEdge  map[leafKey]map[UsersetKey]struct{}    // leaf -> set of direct parent usersets
	activeTuples    map[tuple.Tuple]struct{}
}

// NewIndex creates a Leopard transitive group index compiled for schema s.
func NewIndex(s *schema.Schema) *Index {
	elig := s.LeopardEligible()
	var rels []schema.NodeRef
	permUnion := make(map[schema.NodeRef][]string)

	for _, td := range s.Types {
		for _, r := range td.Relations {
			nr := schema.NodeRef{Type: td.Name, Name: r.Name}
			if elig[nr] {
				rels = append(rels, nr)
			}
		}
		for _, p := range td.Permissions {
			nr := schema.NodeRef{Type: td.Name, Name: p.Name}
			if !elig[nr] {
				continue
			}
			// Collect every direct member referenced by this monotone union permission.
			refs := collectDirectRefs(p.Expr)
			for _, ref := range refs {
				child := schema.NodeRef{Type: td.Name, Name: ref}
				permUnion[child] = append(permUnion[child], p.Name)
			}
		}
	}
	sort.Slice(rels, func(i, j int) bool {
		if rels[i].Type != rels[j].Type {
			return rels[i].Type < rels[j].Type
		}
		return rels[i].Name < rels[j].Name
	})

	idx := &Index{
		schema:          s,
		eligibleRels:    rels,
		eligibleSet:     elig,
		permUnion:       permUnion,
		directGroupEdge: make(map[UsersetKey]map[UsersetKey]struct{}),
		directLeafEdge:  make(map[leafKey]map[UsersetKey]struct{}),
		activeTuples:    make(map[tuple.Tuple]struct{}),
	}
	idx.ring.Store(&snapshotRing{})
	return idx
}

func collectDirectRefs(e *schema.RewriteExpr) []string {
	if e == nil {
		return nil
	}
	switch e.Kind {
	case schema.RewriteDirect:
		return []string{e.Relation}
	case schema.RewriteUnion:
		out := collectDirectRefs(e.Left)
		out = append(out, collectDirectRefs(e.Right)...)
		return out
	default:
		return nil
	}
}

// SnapshotFor returns the immutable Leopard Snapshot pinned to tx.Revision().
// If another goroutine is currently updating the index, callers return (nil, nil)
// immediately without blocking so concurrent Check() calls fall back cleanly to
// exact graph evaluation instead of queuing behind a rebuild lock.
func (idx *Index) SnapshotFor(ctx context.Context, tx store.ReadTx) (*Snapshot, error) {
	return idx.snapshotFor(ctx, tx, false)
}

// WarmSnapshotFor synchronously builds or advances the Leopard Snapshot to tx.Revision().
func (idx *Index) WarmSnapshotFor(ctx context.Context, tx store.ReadTx) (*Snapshot, error) {
	return idx.snapshotFor(ctx, tx, true)
}

func (idx *Index) snapshotFor(ctx context.Context, tx store.ReadTx, waitForLock bool) (*Snapshot, error) {
	if idx == nil || len(idx.eligibleRels) == 0 {
		return nil, nil
	}
	targetRev := tx.Revision()

	// Lock-free RCU fast path.
	ring := idx.ring.Load()
	if snap, ok := ring.find(targetRev); ok {
		return snap, nil
	}
	if ring.hasInit && targetRev < ring.latestRev {
		// Historical pinned ReadTx predating ring window: caller falls back safely.
		return nil, nil
	}

	// Acquire writer lock; non-blocking TryLock prevents request-path queueing during concurrent builds.
	if waitForLock {
		idx.mu.Lock()
	} else if !idx.mu.TryLock() {
		return nil, nil
	}
	defer idx.mu.Unlock()

	ring = idx.ring.Load()
	if snap, ok := ring.find(targetRev); ok {
		return snap, nil
	}
	if idx.initialized && targetRev < idx.latestRev {
		return nil, nil
	}

	if !idx.initialized {
		if err := idx.fullLoadFromTxLocked(ctx, tx); err != nil {
			return nil, err
		}
		snap := idx.compileSnapshotLocked(targetRev)
		idx.publishSnapshotLocked(snap)
		idx.initialized = true
		idx.latestRev = targetRev
		return snap, nil
	}

	// Pull incremental changelog entries (idx.latestRev, targetRev].
	entries, err := tx.ReadChangelog(ctx, idx.latestRev, 0)
	if err != nil {
		return nil, err
	}

	needFullReload := false
	hasDelete := false
	var appliedWrites []tuple.Tuple

	for _, e := range entries {
		if e.Revision > targetRev {
			continue
		}
		if e.Op == store.ChangeOpReset {
			needFullReload = true
			break
		}
		if idx.applyTupleDeltaLocked(e.Op, e.Tuple) {
			switch e.Op {
			case store.ChangeOpDelete:
				hasDelete = true
			case store.ChangeOpWrite:
				appliedWrites = append(appliedWrites, e.Tuple)
			}
		}
	}

	if needFullReload {
		if err := idx.fullLoadFromTxLocked(ctx, tx); err != nil {
			return nil, err
		}
		snap := idx.compileSnapshotLocked(targetRev)
		idx.publishSnapshotLocked(snap)
		idx.latestRev = targetRev
		return snap, nil
	}

	if !hasDelete && len(appliedWrites) == 0 && len(ring.snaps) > 0 {
		// No Leopard-eligible edge changed: alias immutable bitmaps at the new revision (O(1)).
		prev := ring.snaps[len(ring.snaps)-1]
		alias := &Snapshot{
			rev:       targetRev,
			usersetID: prev.usersetID,
			g2g:       prev.g2g,
			m2g:       prev.m2g,
			permUnion: prev.permUnion,
		}
		idx.publishSnapshotLocked(alias)
		idx.latestRev = targetRev
		return alias, nil
	}

	// Pure-insert incremental copy-on-write update: avoids full graph BFS rebuild on writes.
	if !hasDelete && len(appliedWrites) > 0 && len(appliedWrites) <= 256 && len(ring.snaps) > 0 {
		if incSnap, ok := idx.applyIncrementalInsertsLocked(ring.snaps[len(ring.snaps)-1], targetRev, appliedWrites); ok {
			idx.publishSnapshotLocked(incSnap)
			idx.latestRev = targetRev
			return incSnap, nil
		}
	}

	// Deletes or large structural batches recompute exact closure from in-memory direct adjacency (zero SQL rescan).
	snap := idx.compileSnapshotLocked(targetRev)
	idx.publishSnapshotLocked(snap)
	idx.latestRev = targetRev
	return snap, nil
}

// applyIncrementalInsertsLocked produces a new immutable Snapshot via copy-on-write
// bitmap updates for pure-insert deltas when all referenced usersets already exist
// (or adds new usersets cleanly without recomputing unrelated bitmaps).
func (idx *Index) applyIncrementalInsertsLocked(prev *Snapshot, targetRev store.Revision, writes []tuple.Tuple) (*Snapshot, bool) {
	// Clone top-level index containers shallowly; individual Bitmaps are cloned only when mutated.
	idMap := make(map[UsersetKey]uint32, len(prev.usersetID)+len(writes)*2)
	for k, v := range prev.usersetID {
		idMap[k] = v
	}
	g2g := make([]*Bitmap, len(prev.g2g), len(prev.g2g)+len(writes)*2)
	copy(g2g, prev.g2g)
	g2gCloned := make(map[uint32]bool)

	m2g := make(map[leafKey]*Bitmap, len(prev.m2g)+len(writes))
	for k, v := range prev.m2g {
		m2g[k] = v
	}
	m2gCloned := make(map[leafKey]bool)

	ensureUserset := func(k UsersetKey) uint32 {
		if id, ok := idMap[k]; ok {
			return id
		}
		// Register k and all same-object monotone union permissions reachable from k.
		rels := prev.sameObjectPermClosure(k.Type, k.Rel)
		newIDs := make([]uint32, len(rels))
		for i, r := range rels {
			rk := UsersetKey{Type: k.Type, ID: k.ID, Rel: r}
			if id, exists := idMap[rk]; exists {
				newIDs[i] = id
			} else {
				id = uint32(len(g2g))
				idMap[rk] = id
				bm := NewBitmap()
				bm.Add(id)
				g2g = append(g2g, bm)
				g2gCloned[id] = true
				newIDs[i] = id
			}
		}
		// Wire same-object permUnion closure edges (child -> parentPerm ancestors).
		for i := len(rels) - 1; i >= 0; i-- {
			cid := newIDs[i]
			for _, pPerm := range idx.permUnion[schema.NodeRef{Type: k.Type, Name: rels[i]}] {
				if pid, ok := idMap[UsersetKey{Type: k.Type, ID: k.ID, Rel: pPerm}]; ok {
					if !g2gCloned[cid] {
						g2g[cid] = g2g[cid].Clone()
						g2gCloned[cid] = true
					}
					g2g[cid].Or(g2g[pid])
				}
			}
		}
		return idMap[k]
	}

	for _, t := range writes {
		parentKey := UsersetKey{Type: t.Object.Type, ID: t.Object.ID, Rel: t.Relation}
		parentID := ensureUserset(parentKey)
		parentAnc := g2g[parentID]

		if t.Subject.IsUserset() {
			childKey := UsersetKey{Type: t.Subject.Type, ID: t.Subject.ID, Rel: t.Subject.Relation}
			childID := ensureUserset(childKey)
			// Every userset x that can reach childID now also reaches parentAnc.
			for x := uint32(0); int(x) < len(g2g); x++ {
				if g2g[x].Contains(childID) {
					if !g2gCloned[x] {
						g2g[x] = g2g[x].Clone()
						g2gCloned[x] = true
					}
					g2g[x].Or(parentAnc)
				}
			}
			// Every leaf subject in childID now also reaches parentAnc.
			for lk, bm := range m2g {
				if bm.Contains(childID) {
					if !m2gCloned[lk] {
						bm = bm.Clone()
						m2g[lk] = bm
						m2gCloned[lk] = true
					}
					bm.Or(parentAnc)
				}
			}
		} else {
			lk := leafKey{Type: t.Subject.Type, ID: t.Subject.ID}
			bm := m2g[lk]
			if bm == nil {
				bm = parentAnc.Clone()
				m2g[lk] = bm
				m2gCloned[lk] = true
			} else {
				if !m2gCloned[lk] {
					bm = bm.Clone()
					m2g[lk] = bm
					m2gCloned[lk] = true
				}
				bm.Or(parentAnc)
			}
		}
	}

	for id := range g2gCloned {
		g2g[id].Optimize()
	}
	for lk := range m2gCloned {
		m2g[lk].Optimize()
	}

	return &Snapshot{
		rev:       targetRev,
		usersetID: idMap,
		g2g:       g2g,
		m2g:       m2g,
		permUnion: prev.permUnion,
	}, true
}

func (idx *Index) fullLoadFromTxLocked(ctx context.Context, tx store.ReadTx) error {
	idx.directGroupEdge = make(map[UsersetKey]map[UsersetKey]struct{})
	idx.directLeafEdge = make(map[leafKey]map[UsersetKey]struct{})
	idx.activeTuples = make(map[tuple.Tuple]struct{})

	// Query ONLY Leopard-eligible (type, relation) pairs, skipping unrelated object types.
	for _, nr := range idx.eligibleRels {
		tuples, err := tx.ReadTuples(ctx, store.Filter{
			ObjectType: nr.Type,
			Relation:   nr.Name,
		}, 0, 0)
		if err != nil {
			return err
		}
		for _, t := range tuples {
			idx.applyTupleDeltaLocked(store.ChangeOpWrite, t)
		}
	}
	return nil
}

func (idx *Index) applyTupleDeltaLocked(op store.ChangeOp, t tuple.Tuple) bool {
	nr := schema.NodeRef{Type: t.Object.Type, Name: t.Relation}
	if !idx.eligibleSet[nr] {
		return false
	}
	td := idx.schema.Type(t.Object.Type)
	if td == nil {
		return false
	}
	relDef := td.Relation(t.Relation)
	if relDef == nil || !relDef.AllowsSubject(t.Subject) {
		return false
	}

	parent := UsersetKey{Type: t.Object.Type, ID: t.Object.ID, Rel: t.Relation}

	switch op {
	case store.ChangeOpWrite:
		if _, exists := idx.activeTuples[t]; exists {
			return false
		}
		idx.activeTuples[t] = struct{}{}
		if t.Subject.IsUserset() {
			child := UsersetKey{Type: t.Subject.Type, ID: t.Subject.ID, Rel: t.Subject.Relation}
			m := idx.directGroupEdge[child]
			if m == nil {
				m = make(map[UsersetKey]struct{})
				idx.directGroupEdge[child] = m
			}
			m[parent] = struct{}{}
		} else {
			lk := leafKey{Type: t.Subject.Type, ID: t.Subject.ID}
			m := idx.directLeafEdge[lk]
			if m == nil {
				m = make(map[UsersetKey]struct{})
				idx.directLeafEdge[lk] = m
			}
			m[parent] = struct{}{}
		}
		return true

	case store.ChangeOpDelete:
		if _, exists := idx.activeTuples[t]; !exists {
			return false
		}
		delete(idx.activeTuples, t)
		if t.Subject.IsUserset() {
			child := UsersetKey{Type: t.Subject.Type, ID: t.Subject.ID, Rel: t.Subject.Relation}
			if m := idx.directGroupEdge[child]; m != nil {
				delete(m, parent)
				if len(m) == 0 {
					delete(idx.directGroupEdge, child)
				}
			}
		} else {
			lk := leafKey{Type: t.Subject.Type, ID: t.Subject.ID}
			if m := idx.directLeafEdge[lk]; m != nil {
				delete(m, parent)
				if len(m) == 0 {
					delete(idx.directLeafEdge, lk)
				}
			}
		}
		return true

	default:
		return false
	}
}

func (idx *Index) compileSnapshotLocked(rev store.Revision) *Snapshot {
	// Collect all distinct userset keys (stored parents, stored children, and schema-implied union permissions).
	usersetSet := make(map[UsersetKey]struct{})
	addWithPermClosure := func(k UsersetKey) {
		if _, seen := usersetSet[k]; seen {
			return
		}
		queue := []UsersetKey{k}
		usersetSet[k] = struct{}{}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, pPerm := range idx.permUnion[schema.NodeRef{Type: cur.Type, Name: cur.Rel}] {
				next := UsersetKey{Type: cur.Type, ID: cur.ID, Rel: pPerm}
				if _, seen := usersetSet[next]; !seen {
					usersetSet[next] = struct{}{}
					queue = append(queue, next)
				}
			}
		}
	}

	for child, parents := range idx.directGroupEdge {
		addWithPermClosure(child)
		for p := range parents {
			addWithPermClosure(p)
		}
	}
	for _, parents := range idx.directLeafEdge {
		for p := range parents {
			addWithPermClosure(p)
		}
	}

	// Assign dense deterministic uint32 IDs to usersets.
	allUsersets := make([]UsersetKey, 0, len(usersetSet))
	for k := range usersetSet {
		allUsersets = append(allUsersets, k)
	}
	sort.Slice(allUsersets, func(i, j int) bool {
		if allUsersets[i].Type != allUsersets[j].Type {
			return allUsersets[i].Type < allUsersets[j].Type
		}
		if allUsersets[i].ID != allUsersets[j].ID {
			return allUsersets[i].ID < allUsersets[j].ID
		}
		return allUsersets[i].Rel < allUsersets[j].Rel
	})

	idMap := make(map[UsersetKey]uint32, len(allUsersets))
	for i, k := range allUsersets {
		idMap[k] = uint32(i)
	}

	// Build integer adjacency list (stored group->parent edges + schema-implied same-object union edges).
	adj := make([][]uint32, len(allUsersets))
	for i, k := range allUsersets {
		if parents := idx.directGroupEdge[k]; len(parents) > 0 {
			for p := range parents {
				adj[i] = append(adj[i], idMap[p])
			}
		}
		for _, pPerm := range idx.permUnion[schema.NodeRef{Type: k.Type, Name: k.Rel}] {
			if pid, ok := idMap[UsersetKey{Type: k.Type, ID: k.ID, Rel: pPerm}]; ok {
				adj[i] = append(adj[i], pid)
			}
		}
	}

	// Compute reflexive G2G transitive closure via BFS (cycle-safe) and optimize each Roaring Bitmap.
	g2g := make([]*Bitmap, len(allUsersets))
	visitedStamp := make([]uint32, len(allUsersets))
	var stamp uint32
	queue := make([]uint32, 0, 64)

	for start := uint32(0); int(start) < len(allUsersets); start++ {
		stamp++
		bm := NewBitmap()
		bm.Add(start)
		visitedStamp[start] = stamp
		queue = append(queue[:0], start)
		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			for _, next := range adj[cur] {
				if visitedStamp[next] != stamp {
					visitedStamp[next] = stamp
					bm.Add(next)
					queue = append(queue, next)
				}
			}
		}
		bm.Optimize()
		g2g[start] = bm
	}

	// Compute M2G transitive closure by unioning G2G[directParent] for each leaf subject.
	m2g := make(map[leafKey]*Bitmap, len(idx.directLeafEdge))
	for lk, parents := range idx.directLeafEdge {
		bm := NewBitmap()
		for p := range parents {
			bm.Or(g2g[idMap[p]])
		}
		bm.Optimize()
		m2g[lk] = bm
	}

	return &Snapshot{
		rev:       rev,
		usersetID: idMap,
		g2g:       g2g,
		m2g:       m2g,
		permUnion: idx.permUnion,
	}
}

func (idx *Index) publishSnapshotLocked(snap *Snapshot) {
	old := idx.ring.Load()
	next := make([]*Snapshot, 0, snapshotRingSize)
	if old != nil && len(old.snaps) > 0 {
		start := 0
		if len(old.snaps) >= snapshotRingSize {
			start = len(old.snaps) - (snapshotRingSize - 1)
		}
		next = append(next, old.snaps[start:]...)
	}
	next = append(next, snap)
	idx.ring.Store(&snapshotRing{
		snaps:     next,
		latestRev: snap.rev,
		hasInit:   true,
	})
}

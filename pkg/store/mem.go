package store

import (
	"context"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

type memSnapshot struct {
	rev       Revision
	tuples    map[tuple.Tuple]struct{}
	byObj     map[tuple.ObjectRef][]tuple.Tuple
	sortedAll []tuple.Tuple
	changelog []ChangelogEntry
}

// MemStore is a lock-free RCU snapshot-consistent in-memory Store used for
// unit testing, differential fuzzing, and symbolic counterexample verification.
type MemStore struct {
	writeMu sync.Mutex
	closed  atomic.Bool
	snap    atomic.Pointer[memSnapshot]
}

// NewMemStore initializes an empty MemStore at Revision 0.
func NewMemStore() *MemStore {
	ms := &MemStore{}
	ms.snap.Store(&memSnapshot{
		rev:    0,
		tuples: make(map[tuple.Tuple]struct{}),
		byObj:  make(map[tuple.ObjectRef][]tuple.Tuple),
	})
	return ms
}

// LatestRevision returns the current committed revision.
func (m *MemStore) LatestRevision(_ context.Context) (Revision, error) {
	if m.closed.Load() {
		return 0, ErrStoreClosed
	}
	return m.snap.Load().rev, nil
}

// BeginRead captures an immutable snapshot pinned to the current revision.
func (m *MemStore) BeginRead(_ context.Context) (ReadTx, error) {
	if m.closed.Load() {
		return nil, ErrStoreClosed
	}
	return &memReadTx{snap: m.snap.Load()}, nil
}

// WriteTuples atomically applies writes and deletes and publishes a new RCU snapshot.
func (m *MemStore) WriteTuples(_ context.Context, writes, deletes []tuple.Tuple) (Revision, error) {
	if m.closed.Load() {
		return 0, ErrStoreClosed
	}
	cleanW, cleanD, err := ValidateAndDedupeBatch(writes, deletes)
	if err != nil {
		return 0, err
	}

	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if m.closed.Load() {
		return 0, ErrStoreClosed
	}

	old := m.snap.Load()
	var applied []ChangelogEntry
	for _, t := range cleanW {
		if _, exists := old.tuples[t]; !exists {
			applied = append(applied, ChangelogEntry{Op: ChangeOpWrite, Tuple: t})
		}
	}
	for _, t := range cleanD {
		if _, exists := old.tuples[t]; exists {
			applied = append(applied, ChangelogEntry{Op: ChangeOpDelete, Tuple: t})
		}
	}
	if len(applied) == 0 {
		return old.rev, nil
	}

	nextRev := old.rev + 1
	newTuples := make(map[tuple.Tuple]struct{}, len(old.tuples)+len(cleanW))
	for t := range old.tuples {
		newTuples[t] = struct{}{}
	}
	for i := range applied {
		applied[i].Revision = nextRev
		if applied[i].Op == ChangeOpWrite {
			newTuples[applied[i].Tuple] = struct{}{}
		} else {
			delete(newTuples, applied[i].Tuple)
		}
	}

	newLog := make([]ChangelogEntry, len(old.changelog)+len(applied))
	copy(newLog, old.changelog)
	copy(newLog[len(old.changelog):], applied)

	m.snap.Store(buildMemSnapshot(nextRev, newTuples, newLog))
	return nextRev, nil
}

// BulkLoad inserts a batch of tuples atomically and idempotently.
func (m *MemStore) BulkLoad(_ context.Context, tuples []tuple.Tuple) (Revision, error) {
	if m.closed.Load() {
		return 0, ErrStoreClosed
	}
	cleanW, _, err := ValidateAndDedupeBatch(tuples, nil)
	if err != nil {
		return 0, err
	}

	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if m.closed.Load() {
		return 0, ErrStoreClosed
	}

	old := m.snap.Load()
	var added []tuple.Tuple
	for _, t := range cleanW {
		if _, exists := old.tuples[t]; !exists {
			added = append(added, t)
		}
	}
	if len(added) == 0 {
		return old.rev, nil
	}

	nextRev := old.rev + 1
	newTuples := make(map[tuple.Tuple]struct{}, len(old.tuples)+len(added))
	for t := range old.tuples {
		newTuples[t] = struct{}{}
	}
	for _, t := range added {
		newTuples[t] = struct{}{}
	}

	var newLog []ChangelogEntry
	if len(added) <= BulkChangelogThreshold {
		newLog = make([]ChangelogEntry, len(old.changelog)+len(added))
		copy(newLog, old.changelog)
		for i, t := range added {
			newLog[len(old.changelog)+i] = ChangelogEntry{
				Revision: nextRev,
				Op:       ChangeOpWrite,
				Tuple:    t,
			}
		}
	} else {
		newLog = make([]ChangelogEntry, len(old.changelog)+1)
		copy(newLog, old.changelog)
		newLog[len(old.changelog)] = ChangelogEntry{
			Revision: nextRev,
			Op:       ChangeOpReset,
		}
	}

	m.snap.Store(buildMemSnapshot(nextRev, newTuples, newLog))
	return nextRev, nil
}

// Close marks the store closed.
func (m *MemStore) Close() error {
	m.closed.Store(true)
	return nil
}

func buildMemSnapshot(rev Revision, set map[tuple.Tuple]struct{}, log []ChangelogEntry) *memSnapshot {
	all := make([]tuple.Tuple, 0, len(set))
	for t := range set {
		all = append(all, t)
	}
	sort.Slice(all, func(i, j int) bool { return tuple.Compare(all[i], all[j]) < 0 })

	byObj := make(map[tuple.ObjectRef][]tuple.Tuple)
	for _, t := range all {
		byObj[t.Object] = append(byObj[t.Object], t)
	}

	return &memSnapshot{
		rev:       rev,
		tuples:    set,
		byObj:     byObj,
		sortedAll: all,
		changelog: log,
	}
}

type memReadTx struct {
	snap *memSnapshot
}

func (tx *memReadTx) Revision() Revision { return tx.snap.rev }

func (tx *memReadTx) ReadObjectTuples(_ context.Context, obj tuple.ObjectRef) ([]tuple.Tuple, error) {
	src := tx.snap.byObj[obj]
	if len(src) == 0 {
		return nil, nil
	}
	out := make([]tuple.Tuple, len(src))
	copy(out, src)
	return out, nil
}

func (tx *memReadTx) ReadTuples(_ context.Context, f Filter, limit, offset int) ([]tuple.Tuple, error) {
	var out []tuple.Tuple
	skipped := 0
	for _, t := range tx.snap.sortedAll {
		if !f.Matches(t) {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		out = append(out, t)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (tx *memReadTx) ReadAllTuples(_ context.Context, fn func(tuple.Tuple) error) error {
	for _, t := range tx.snap.sortedAll {
		if err := fn(t); err != nil {
			return err
		}
	}
	return nil
}

func (tx *memReadTx) ReadChangelog(_ context.Context, sinceRev Revision, limit int) ([]ChangelogEntry, error) {
	var out []ChangelogEntry
	for _, e := range tx.snap.changelog {
		if e.Revision <= sinceRev {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (tx *memReadTx) CountTuples(_ context.Context) (int64, error) {
	return int64(len(tx.snap.sortedAll)), nil
}

func (tx *memReadTx) Close() error { return nil }

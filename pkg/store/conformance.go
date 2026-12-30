package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

func mustTuple(t *testing.T, s string) tuple.Tuple {
	t.Helper()
	got, err := tuple.Parse(s)
	if err != nil {
		t.Fatalf("tuple.Parse(%q) failed: %v", s, err)
	}
	return got
}

// RunConformanceSuite verifies every Store invariant: gap-free Zookie revisions,
// idempotent no-op guard, conflicting mutation rejection, pinned snapshot isolation,
// filtered/paginated queries, changelog ordering, BulkLoad, and concurrent -race safety.
func RunConformanceSuite(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()

	// 1. Initial empty state at revision 0.
	rev0, err := s.LatestRevision(ctx)
	if err != nil {
		t.Fatalf("LatestRevision initial failed: %v", err)
	}
	if rev0 != 0 {
		t.Fatalf("initial revision = %d, want 0", rev0)
	}

	// 2. Conflicting write + delete in single batch rejected fail-closed.
	t1 := mustTuple(t, "doc:1#viewer@user:alice")
	t2 := mustTuple(t, "doc:1#editor@user:bob")
	t3 := mustTuple(t, "group:eng#member@user:alice")
	t4 := mustTuple(t, "doc:1#viewer@group:eng#member")

	if _, err = s.WriteTuples(ctx, []tuple.Tuple{t1}, []tuple.Tuple{t1}); !errors.Is(err, ErrConflictingMutation) {
		t.Fatalf("expected ErrConflictingMutation, got %v", err)
	}

	// 3. Atomic multi-tuple write bumps revision to 1.
	rev1, err := s.WriteTuples(ctx, []tuple.Tuple{t1, t2, t3}, nil)
	if err != nil {
		t.Fatalf("WriteTuples batch 1 failed: %v", err)
	}
	if rev1 != 1 {
		t.Fatalf("rev1 = %d, want 1", rev1)
	}

	// 4. Idempotent re-write & deleting non-existent tuple MUST NOT bump revision or emit changelog rows.
	revNoop, err := s.WriteTuples(ctx, []tuple.Tuple{t1}, []tuple.Tuple{t4})
	if err != nil {
		t.Fatalf("idempotent WriteTuples failed: %v", err)
	}
	if revNoop != rev1 {
		t.Fatalf("no-op write bumped revision from %d to %d", rev1, revNoop)
	}

	// 5. Pinned snapshot isolation: open tx1 at rev1, commit rev2 concurrently, assert tx1 still sees rev1.
	tx1, err := s.BeginRead(ctx)
	if err != nil {
		t.Fatalf("BeginRead tx1 failed: %v", err)
	}
	if tx1.Revision() != rev1 {
		_ = tx1.Close()
		t.Fatalf("tx1.Revision() = %d, want %d", tx1.Revision(), rev1)
	}

	rev2, err := s.WriteTuples(ctx, []tuple.Tuple{t4}, []tuple.Tuple{t2})
	if err != nil {
		_ = tx1.Close()
		t.Fatalf("WriteTuples batch 2 failed: %v", err)
	}
	if rev2 != 2 {
		_ = tx1.Close()
		t.Fatalf("rev2 = %d, want 2", rev2)
	}

	// tx1 must still see t1 and t2 (NOT t4).
	doc1Old, err := tx1.ReadObjectTuples(ctx, tuple.ObjectRef{Type: "doc", ID: "1"})
	if err != nil {
		_ = tx1.Close()
		t.Fatalf("tx1.ReadObjectTuples failed: %v", err)
	}
	if len(doc1Old) != 2 {
		_ = tx1.Close()
		t.Fatalf("tx1 doc:1 count = %d, want 2 (%v)", len(doc1Old), doc1Old)
	}
	foundOldT2 := false
	for _, tup := range doc1Old {
		if tup.Equal(t4) {
			_ = tx1.Close()
			t.Fatalf("snapshot isolation violated: tx1 at rev 1 saw rev 2 tuple %s", t4)
		}
		if tup.Equal(t2) {
			foundOldT2 = true
		}
	}
	if !foundOldT2 {
		_ = tx1.Close()
		t.Fatalf("snapshot isolation violated: tx1 at rev 1 missed deleted rev 2 tuple %s", t2)
	}
	if err = tx1.Close(); err != nil {
		t.Fatalf("tx1.Close failed: %v", err)
	}

	// 6. New tx2 at rev2 sees t1 and t4 (NOT t2), plus exact changelog & filters.
	tx2, err := s.BeginRead(ctx)
	if err != nil {
		t.Fatalf("BeginRead tx2 failed: %v", err)
	}
	defer func() { _ = tx2.Close() }()

	if tx2.Revision() != rev2 {
		t.Fatalf("tx2.Revision() = %d, want %d", tx2.Revision(), rev2)
	}
	cnt, err := tx2.CountTuples(ctx)
	if err != nil || cnt != 3 {
		t.Fatalf("CountTuples = (%d, %v), want (3, nil)", cnt, err)
	}

	filtered, err := tx2.ReadTuples(ctx, Filter{ObjectType: "doc", Relation: "viewer", SubjectType: "group", SubjectRelation: "member", HasSubjectRel: true}, 10, 0)
	if err != nil {
		t.Fatalf("ReadTuples filtered failed: %v", err)
	}
	if len(filtered) != 1 || !filtered[0].Equal(t4) {
		t.Fatalf("filtered = %v, want [%s]", filtered, t4)
	}

	// ReadAllTuples count check
	var allCount int
	if err = tx2.ReadAllTuples(ctx, func(_ tuple.Tuple) error {
		allCount++
		return nil
	}); err != nil {
		t.Fatalf("ReadAllTuples failed: %v", err)
	}
	if allCount != 3 {
		t.Fatalf("ReadAllTuples visited %d tuples, want 3", allCount)
	}

	// Changelog since rev 0: 3 writes at rev 1, 1 write + 1 delete at rev 2 = 5 entries total.
	cl, err := tx2.ReadChangelog(ctx, 0, 100)
	if err != nil {
		t.Fatalf("ReadChangelog failed: %v", err)
	}
	if len(cl) != 5 {
		t.Fatalf("changelog len = %d, want 5 (%+v)", len(cl), cl)
	}
	for i := 1; i < len(cl); i++ {
		if cl[i].Revision < cl[i-1].Revision {
			t.Fatalf("changelog revisions out of order at %d: %+v", i, cl)
		}
	}
	clAfter1, err := tx2.ReadChangelog(ctx, 1, 100)
	if err != nil {
		t.Fatalf("ReadChangelog(since=1) failed: %v", err)
	}
	if len(clAfter1) != 2 {
		t.Fatalf("changelog since 1 len = %d, want 2 (%+v)", len(clAfter1), clAfter1)
	}

	// Close tx2 before bulk load / concurrency tests.
	if err = tx2.Close(); err != nil {
		t.Fatalf("tx2.Close failed: %v", err)
	}

	// 7. BulkLoad idempotency + monotonic revision.
	bulk := make([]tuple.Tuple, 0, 64)
	for i := 0; i < 64; i++ {
		bulk = append(bulk, mustTuple(t, fmt.Sprintf("doc:bulk_%d#viewer@user:u_%d", i, i%8)))
	}
	rev3, err := s.BulkLoad(ctx, bulk)
	if err != nil {
		t.Fatalf("BulkLoad failed: %v", err)
	}
	if rev3 != 3 {
		t.Fatalf("rev3 after BulkLoad = %d, want 3", rev3)
	}
	// Re-running identical BulkLoad must be a no-op (no revision bump).
	rev3Again, err := s.BulkLoad(ctx, bulk)
	if err != nil {
		t.Fatalf("idempotent BulkLoad failed: %v", err)
	}
	if rev3Again != rev3 {
		t.Fatalf("idempotent BulkLoad bumped rev from %d to %d", rev3, rev3Again)
	}

	// 8. Concurrent readers and writers under -race.
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				tup := tuple.Tuple{
					Object:   tuple.ObjectRef{Type: "doc", ID: fmt.Sprintf("conc_%d_%d", worker, i)},
					Relation: "viewer",
					Subject:  tuple.SubjectRef{Type: "user", ID: fmt.Sprintf("u_%d", worker)},
				}
				if _, wErr := s.WriteTuples(ctx, []tuple.Tuple{tup}, nil); wErr != nil {
					errCh <- wErr
					return
				}
			}
		}(w)
	}
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func(reader int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				rtx, rErr := s.BeginRead(ctx)
				if rErr != nil {
					errCh <- rErr
					return
				}
				_, qErr := rtx.ReadObjectTuples(ctx, tuple.ObjectRef{Type: "doc", ID: fmt.Sprintf("bulk_%d", (reader+i)%64)})
				cErr := rtx.Close()
				if qErr != nil {
					errCh <- qErr
					return
				}
				if cErr != nil {
					errCh <- cErr
					return
				}
			}
		}(r)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent store error: %v", e)
	}

	finalRev, err := s.LatestRevision(ctx)
	if err != nil {
		t.Fatalf("final LatestRevision failed: %v", err)
	}
	if finalRev != rev3+4*15 {
		t.Fatalf("gap-free revision check failed: got %d, want %d", finalRev, rev3+4*15)
	}
}

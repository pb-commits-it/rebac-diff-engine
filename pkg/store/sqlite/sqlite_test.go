package sqlite_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store/sqlite"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

func TestSQLiteStoreConformanceAndQueryPlan(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "rebac.db")
	s, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	store.RunConformanceSuite(t, s)

	// Verify EXPLAIN QUERY PLAN uses PRIMARY KEY or COVERING INDEX (never full table SCAN).
	ctx := context.Background()
	plan, err := s.ExplainObjectQueryPlan(ctx, tuple.ObjectRef{Type: "doc", ID: "1"})
	if err != nil {
		t.Fatalf("ExplainObjectQueryPlan failed: %v", err)
	}
	upper := strings.ToUpper(plan)
	if strings.Contains(upper, "SCAN ") && !strings.Contains(upper, "SEARCH ") {
		t.Fatalf("expected indexed SEARCH plan, got: %s", plan)
	}
	if !strings.Contains(upper, "PRIMARY KEY") && !strings.Contains(upper, "COVERING INDEX") {
		t.Fatalf("expected PRIMARY KEY or COVERING INDEX in plan, got: %s", plan)
	}

	mode, err := s.JournalMode(ctx)
	if err != nil {
		t.Fatalf("JournalMode failed: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("expected WAL journal mode, got %q", mode)
	}
}

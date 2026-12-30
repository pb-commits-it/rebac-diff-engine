package postgres_test

import (
	"context"
	"os"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store/postgres"
)

func TestPostgresStoreConformance(t *testing.T) {
	dsn := os.Getenv("REBAC_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("REBAC_TEST_POSTGRES_DSN not set; skipping live PostgreSQL integration test")
	}

	ctx := context.Background()
	s, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("postgres.Open failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	if err := s.ResetForTest(ctx); err != nil {
		t.Fatalf("ResetForTest failed: %v", err)
	}
	store.RunConformanceSuite(t, s)
}

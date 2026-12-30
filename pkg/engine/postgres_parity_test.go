package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/engine"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store/postgres"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store/sqlite"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

func TestEngineSQLitePostgresParity(t *testing.T) {
	dsn := os.Getenv("REBAC_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("REBAC_TEST_POSTGRES_DSN not set; skipping Engine PostgreSQL parity test")
	}

	ctx := context.Background()
	s, err := schema.Parse(testSchemaDSL)
	if err != nil {
		t.Fatalf("schema.Parse: %v", err)
	}

	sqStore, err := sqlite.Open(filepath.Join(t.TempDir(), "parity.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = sqStore.Close() }()

	pgStore, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("postgres.Open: %v", err)
	}
	defer func() { _ = pgStore.Close() }()
	if err := pgStore.ResetForTest(ctx); err != nil {
		t.Fatalf("ResetForTest: %v", err)
	}

	tuples := []tuple.Tuple{
		mustParseTuple(t, "group:g0#member@user:alice"),
		mustParseTuple(t, "group:g1#member@group:g0#member"),
		mustParseTuple(t, "group:g2#member@group:g1#member"),
		mustParseTuple(t, "folder:f0#viewer@group:g2#member"),
		mustParseTuple(t, "folder:f1#parent@folder:f0"),
		mustParseTuple(t, "doc:d1#parent@folder:f1"),
		mustParseTuple(t, "doc:d1#reviewer@user:alice"),
		mustParseTuple(t, "doc:d1#cleared@group:g2#member"),
		mustParseTuple(t, "doc:d2#viewer@user:*"),
		mustParseTuple(t, "doc:d2#blocked@user:bob"),
	}
	if _, err := sqStore.WriteTuples(ctx, tuples, nil); err != nil {
		t.Fatalf("sqlite WriteTuples: %v", err)
	}
	if _, err := pgStore.WriteTuples(ctx, tuples, nil); err != nil {
		t.Fatalf("postgres WriteTuples: %v", err)
	}

	engSQ := engine.New(s, sqStore, engine.Config{})
	engPG := engine.New(s, pgStore, engine.Config{})

	checks := []engine.CheckRequest{
		{Object: tuple.ObjectRef{Type: "doc", ID: "d1"}, Relation: "view", Subject: tuple.SubjectRef{Type: "user", ID: "alice"}},
		{Object: tuple.ObjectRef{Type: "doc", ID: "d1"}, Relation: "approve", Subject: tuple.SubjectRef{Type: "user", ID: "alice"}},
		{Object: tuple.ObjectRef{Type: "doc", ID: "d1"}, Relation: "edit", Subject: tuple.SubjectRef{Type: "user", ID: "alice"}},
		{Object: tuple.ObjectRef{Type: "doc", ID: "d2"}, Relation: "view", Subject: tuple.SubjectRef{Type: "user", ID: "bob"}},
		{Object: tuple.ObjectRef{Type: "doc", ID: "d2"}, Relation: "view", Subject: tuple.SubjectRef{Type: "user", ID: "charlie"}},
	}
	for _, req := range checks {
		rSQ, eSQ := engSQ.Check(ctx, req)
		rPG, ePG := engPG.Check(ctx, req)
		if eSQ != nil || ePG != nil || rSQ.Allowed != rPG.Allowed {
			t.Fatalf("parity mismatch on %+v: sqlite=(%v,%v) postgres=(%v,%v)", req, rSQ.Allowed, eSQ, rPG.Allowed, ePG)
		}
	}
}

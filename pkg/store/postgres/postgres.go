// Package postgres implements a snapshot-consistent PostgreSQL Zanzibar tuple
// store backed by pgx/v5 with gap-free FOR UPDATE Zookie revisions and COPY bulk load.
package postgres

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const pgSchemaDDL = `
CREATE TABLE IF NOT EXISTS rebac_meta (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	revision BIGINT NOT NULL
);
INSERT INTO rebac_meta (id, revision) VALUES (1, 0) ON CONFLICT (id) DO NOTHING;

CREATE TABLE IF NOT EXISTS tuples (
	obj_type TEXT NOT NULL,
	obj_id TEXT NOT NULL,
	relation TEXT NOT NULL,
	subj_type TEXT NOT NULL,
	subj_id TEXT NOT NULL,
	subj_rel TEXT NOT NULL,
	PRIMARY KEY (obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
);

CREATE INDEX IF NOT EXISTS idx_tuples_subj
	ON tuples (subj_type, subj_id, subj_rel, relation, obj_type, obj_id);

CREATE TABLE IF NOT EXISTS tuple_changelog (
	seq BIGSERIAL PRIMARY KEY,
	revision BIGINT NOT NULL,
	op TEXT NOT NULL,
	obj_type TEXT NOT NULL,
	obj_id TEXT NOT NULL,
	relation TEXT NOT NULL,
	subj_type TEXT NOT NULL,
	subj_id TEXT NOT NULL,
	subj_rel TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_changelog_rev
	ON tuple_changelog (revision, seq);
`

// Store is a PostgreSQL Zanzibar tuple repository backed by pgxpool.Pool.
type Store struct {
	pool        *pgxpool.Pool
	redactedDSN string
	closed      atomic.Bool
}

// Open connects to PostgreSQL, ensures the tuple schema exists, and returns a ready Store.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		// Never echo the raw DSN on parse errors; only report sanitized parser reason.
		return nil, fmt.Errorf("parse postgres dsn (<redacted>): %s", store.RedactDSN(err.Error()))
	}
	host := cfg.ConnConfig.Host
	if strings.ContainsRune(host, '@') {
		// Guard against malformed unescaped '@' in passwords interpreted as host by driver.
		host = "<redacted-host>"
	}
	target := fmt.Sprintf("%s:%d/%s", host, cfg.ConnConfig.Port, cfg.ConnConfig.Database)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres (%s): %s", target, store.RedactDSN(err.Error()))
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres (%s): %s", target, store.RedactDSN(err.Error()))
	}
	if _, err := pool.Exec(ctx, pgSchemaDDL); err != nil {
		pool.Close()
		return nil, fmt.Errorf("initialize postgres schema (%s): %s", target, store.RedactDSN(err.Error()))
	}
	return &Store{
		pool:        pool,
		redactedDSN: target,
	}, nil
}

// ResetForTest truncates tuples and changelog and resets rebac_meta revision to 0.
func (s *Store) ResetForTest(ctx context.Context) error {
	if s.closed.Load() {
		return store.ErrStoreClosed
	}
	_, err := s.pool.Exec(ctx, `
		TRUNCATE TABLE tuples, tuple_changelog RESTART IDENTITY;
		UPDATE rebac_meta SET revision = 0 WHERE id = 1;
	`)
	return err
}

// LatestRevision returns the latest committed gap-free revision.
func (s *Store) LatestRevision(ctx context.Context) (store.Revision, error) {
	if s.closed.Load() {
		return 0, store.ErrStoreClosed
	}
	var rev int64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM rebac_meta WHERE id = 1`).Scan(&rev); err != nil {
		return 0, fmt.Errorf("postgres latest revision (%s): %w", s.redactedDSN, err)
	}
	return store.Revision(rev), nil
}

// BeginRead opens a REPEATABLE READ READ ONLY transaction pinned to the observed Revision.
func (s *Store) BeginRead(ctx context.Context) (store.ReadTx, error) {
	if s.closed.Load() {
		return nil, store.ErrStoreClosed
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("postgres begin read tx (%s): %w", s.redactedDSN, err)
	}
	var rev int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM rebac_meta WHERE id = 1`).Scan(&rev); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, fmt.Errorf("postgres pin read revision (%s): %w", s.redactedDSN, err)
	}
	return &pgReadTx{tx: tx, rev: store.Revision(rev)}, nil
}

// WriteTuples atomically applies writes and deletes using FOR UPDATE serialization on rebac_meta.
func (s *Store) WriteTuples(ctx context.Context, writes, deletes []tuple.Tuple) (store.Revision, error) {
	if s.closed.Load() {
		return 0, store.ErrStoreClosed
	}
	cleanW, cleanD, err := store.ValidateAndDedupeBatch(writes, deletes)
	if err != nil {
		return 0, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("postgres begin write tx (%s): %w", s.redactedDSN, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.Background())
		}
	}()

	// Row lock guarantees strict commit-ordered, gap-free revision numbering.
	var curRev int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM rebac_meta WHERE id = 1 FOR UPDATE`).Scan(&curRev); err != nil {
		return 0, fmt.Errorf("postgres lock rebac_meta: %w", err)
	}

	applied := make([]store.ChangelogEntry, 0, len(cleanW)+len(cleanD))
	for _, t := range cleanW {
		tag, err := tx.Exec(ctx, `
			INSERT INTO tuples (obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT DO NOTHING
		`, t.Object.Type, t.Object.ID, t.Relation, t.Subject.Type, t.Subject.ID, t.Subject.Relation)
		if err != nil {
			return 0, fmt.Errorf("postgres insert tuple %s: %w", t, err)
		}
		if tag.RowsAffected() > 0 {
			applied = append(applied, store.ChangelogEntry{Op: store.ChangeOpWrite, Tuple: t})
		}
	}

	for _, t := range cleanD {
		tag, err := tx.Exec(ctx, `
			DELETE FROM tuples
			WHERE obj_type = $1 AND obj_id = $2 AND relation = $3
			  AND subj_type = $4 AND subj_id = $5 AND subj_rel = $6
		`, t.Object.Type, t.Object.ID, t.Relation, t.Subject.Type, t.Subject.ID, t.Subject.Relation)
		if err != nil {
			return 0, fmt.Errorf("postgres delete tuple %s: %w", t, err)
		}
		if tag.RowsAffected() > 0 {
			applied = append(applied, store.ChangelogEntry{Op: store.ChangeOpDelete, Tuple: t})
		}
	}

	if len(applied) == 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, fmt.Errorf("postgres commit no-op: %w", err)
		}
		committed = true
		return store.Revision(curRev), nil
	}

	nextRev := curRev + 1
	if _, err := tx.Exec(ctx, `UPDATE rebac_meta SET revision = $1 WHERE id = 1`, nextRev); err != nil {
		return 0, fmt.Errorf("postgres update meta rev: %w", err)
	}

	for _, e := range applied {
		if _, err := tx.Exec(ctx, `
			INSERT INTO tuple_changelog (revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		`, nextRev, string(e.Op),
			e.Tuple.Object.Type, e.Tuple.Object.ID, e.Tuple.Relation,
			e.Tuple.Subject.Type, e.Tuple.Subject.ID, e.Tuple.Subject.Relation,
		); err != nil {
			return 0, fmt.Errorf("postgres insert changelog: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("postgres commit write: %w", err)
	}
	committed = true
	return store.Revision(nextRev), nil
}

// BulkLoad loads tuples via PostgreSQL binary COPY into a staging temp table and idempotent merge.
func (s *Store) BulkLoad(ctx context.Context, tuples []tuple.Tuple) (store.Revision, error) {
	if s.closed.Load() {
		return 0, store.ErrStoreClosed
	}
	for i := range tuples {
		if err := tuples[i].Validate(); err != nil {
			return 0, fmt.Errorf("tuple %d: %w", i, err)
		}
	}
	if len(tuples) == 0 {
		return s.LatestRevision(ctx)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("postgres begin bulk tx (%s): %w", s.redactedDSN, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.Background())
		}
	}()

	var curRev int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM rebac_meta WHERE id = 1 FOR UPDATE`).Scan(&curRev); err != nil {
		return 0, fmt.Errorf("postgres lock rebac_meta bulk: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE _rebac_stage (
			obj_type TEXT NOT NULL,
			obj_id TEXT NOT NULL,
			relation TEXT NOT NULL,
			subj_type TEXT NOT NULL,
			subj_id TEXT NOT NULL,
			subj_rel TEXT NOT NULL
		) ON COMMIT DROP
	`); err != nil {
		return 0, fmt.Errorf("postgres create stage table: %w", err)
	}

	rows := make([][]any, len(tuples))
	for i, t := range tuples {
		rows[i] = []any{t.Object.Type, t.Object.ID, t.Relation, t.Subject.Type, t.Subject.ID, t.Subject.Relation}
	}
	if _, err := tx.CopyFrom(
		ctx,
		pgx.Identifier{"_rebac_stage"},
		[]string{"obj_type", "obj_id", "relation", "subj_type", "subj_id", "subj_rel"},
		pgx.CopyFromRows(rows),
	); err != nil {
		return 0, fmt.Errorf("postgres copy bulk stage: %w", err)
	}

	var inserted []tuple.Tuple
	var insertedCount int64
	recordDetail := len(tuples) <= store.BulkChangelogThreshold
	if recordDetail {
		qRows, err := tx.Query(ctx, `
			INSERT INTO tuples (obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
			SELECT DISTINCT obj_type, obj_id, relation, subj_type, subj_id, subj_rel
			FROM _rebac_stage
			ON CONFLICT DO NOTHING
			RETURNING obj_type, obj_id, relation, subj_type, subj_id, subj_rel
		`)
		if err != nil {
			return 0, fmt.Errorf("postgres merge bulk stage: %w", err)
		}
		for qRows.Next() {
			var t tuple.Tuple
			if err := qRows.Scan(&t.Object.Type, &t.Object.ID, &t.Relation, &t.Subject.Type, &t.Subject.ID, &t.Subject.Relation); err != nil {
				qRows.Close()
				return 0, err
			}
			inserted = append(inserted, t)
		}
		qRows.Close()
		if err := qRows.Err(); err != nil {
			return 0, err
		}
		insertedCount = int64(len(inserted))
	} else {
		tag, err := tx.Exec(ctx, `
			INSERT INTO tuples (obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
			SELECT DISTINCT obj_type, obj_id, relation, subj_type, subj_id, subj_rel
			FROM _rebac_stage
			ON CONFLICT DO NOTHING
		`)
		if err != nil {
			return 0, fmt.Errorf("postgres merge bulk stage: %w", err)
		}
		insertedCount = tag.RowsAffected()
	}

	if insertedCount == 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, fmt.Errorf("postgres commit bulk no-op: %w", err)
		}
		committed = true
		return store.Revision(curRev), nil
	}

	nextRev := curRev + 1
	if _, err := tx.Exec(ctx, `UPDATE rebac_meta SET revision = $1 WHERE id = 1`, nextRev); err != nil {
		return 0, fmt.Errorf("postgres update meta rev bulk: %w", err)
	}

	if recordDetail {
		for _, t := range inserted {
			if _, err := tx.Exec(ctx, `
				INSERT INTO tuple_changelog (revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			`, nextRev, string(store.ChangeOpWrite),
				t.Object.Type, t.Object.ID, t.Relation,
				t.Subject.Type, t.Subject.ID, t.Subject.Relation,
			); err != nil {
				return 0, fmt.Errorf("postgres insert bulk changelog: %w", err)
			}
		}
	} else {
		if _, err := tx.Exec(ctx, `
			INSERT INTO tuple_changelog (revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
			VALUES ($1, $2, '', '', '', '', '', '')
		`, nextRev, string(store.ChangeOpReset)); err != nil {
			return 0, fmt.Errorf("postgres insert reset marker: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("postgres commit bulk: %w", err)
	}
	committed = true
	return store.Revision(nextRev), nil
}

// Close shuts down the pgxpool connection pool.
func (s *Store) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	s.pool.Close()
	return nil
}

type pgReadTx struct {
	tx     pgx.Tx
	rev    store.Revision
	closed bool
}

func (tx *pgReadTx) Revision() store.Revision { return tx.rev }

func (tx *pgReadTx) ReadObjectTuples(ctx context.Context, obj tuple.ObjectRef) ([]tuple.Tuple, error) {
	if tx.closed {
		return nil, store.ErrStoreClosed
	}
	rows, err := tx.tx.Query(ctx, `
		SELECT obj_type, obj_id, relation, subj_type, subj_id, subj_rel
		FROM tuples
		WHERE obj_type = $1 AND obj_id = $2
		ORDER BY relation COLLATE "C", subj_type COLLATE "C", subj_id COLLATE "C", subj_rel COLLATE "C"
	`, obj.Type, obj.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []tuple.Tuple
	for rows.Next() {
		var t tuple.Tuple
		if err := rows.Scan(&t.Object.Type, &t.Object.ID, &t.Relation, &t.Subject.Type, &t.Subject.ID, &t.Subject.Relation); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (tx *pgReadTx) ReadTuples(ctx context.Context, f store.Filter, limit, offset int) ([]tuple.Tuple, error) {
	if tx.closed {
		return nil, store.ErrStoreClosed
	}
	var conds []string
	var args []any
	add := func(col string, val any) {
		args = append(args, val)
		conds = append(conds, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	if f.ObjectType != "" {
		add("obj_type", f.ObjectType)
	}
	if f.ObjectID != "" {
		add("obj_id", f.ObjectID)
	}
	if f.Relation != "" {
		add("relation", f.Relation)
	}
	if f.SubjectType != "" {
		add("subj_type", f.SubjectType)
	}
	if f.SubjectID != "" {
		add("subj_id", f.SubjectID)
	}
	if f.HasSubjectRel {
		add("subj_rel", f.SubjectRelation)
	}

	var b strings.Builder
	b.WriteString("SELECT obj_type, obj_id, relation, subj_type, subj_id, subj_rel FROM tuples")
	if len(conds) > 0 {
		b.WriteString(" WHERE ")
		b.WriteString(strings.Join(conds, " AND "))
	}
	b.WriteString(` ORDER BY obj_type COLLATE "C", obj_id COLLATE "C", relation COLLATE "C", subj_type COLLATE "C", subj_id COLLATE "C", subj_rel COLLATE "C"`)
	if limit > 0 {
		args = append(args, limit)
		fmt.Fprintf(&b, " LIMIT $%d", len(args))
	}
	if offset > 0 {
		args = append(args, offset)
		fmt.Fprintf(&b, " OFFSET $%d", len(args))
	}

	rows, err := tx.tx.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []tuple.Tuple
	for rows.Next() {
		var t tuple.Tuple
		if err := rows.Scan(&t.Object.Type, &t.Object.ID, &t.Relation, &t.Subject.Type, &t.Subject.ID, &t.Subject.Relation); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (tx *pgReadTx) ReadAllTuples(ctx context.Context, fn func(tuple.Tuple) error) error {
	if tx.closed {
		return store.ErrStoreClosed
	}
	rows, err := tx.tx.Query(ctx, `
		SELECT obj_type, obj_id, relation, subj_type, subj_id, subj_rel
		FROM tuples
		ORDER BY obj_type COLLATE "C", obj_id COLLATE "C", relation COLLATE "C", subj_type COLLATE "C", subj_id COLLATE "C", subj_rel COLLATE "C"
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var t tuple.Tuple
		if err := rows.Scan(&t.Object.Type, &t.Object.ID, &t.Relation, &t.Subject.Type, &t.Subject.ID, &t.Subject.Relation); err != nil {
			return err
		}
		if err := fn(t); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (tx *pgReadTx) ReadChangelog(ctx context.Context, sinceRev store.Revision, limit int) ([]store.ChangelogEntry, error) {
	if tx.closed {
		return nil, store.ErrStoreClosed
	}
	var rows pgx.Rows
	var err error
	if limit > 0 {
		rows, err = tx.tx.Query(ctx, `
			SELECT revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel
			FROM tuple_changelog
			WHERE revision > $1
			ORDER BY revision ASC, seq ASC
			LIMIT $2
		`, int64(sinceRev), limit)
	} else {
		rows, err = tx.tx.Query(ctx, `
			SELECT revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel
			FROM tuple_changelog
			WHERE revision > $1
			ORDER BY revision ASC, seq ASC
		`, int64(sinceRev))
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []store.ChangelogEntry
	for rows.Next() {
		var e store.ChangelogEntry
		var rev int64
		var op string
		if err := rows.Scan(
			&rev, &op,
			&e.Tuple.Object.Type, &e.Tuple.Object.ID, &e.Tuple.Relation,
			&e.Tuple.Subject.Type, &e.Tuple.Subject.ID, &e.Tuple.Subject.Relation,
		); err != nil {
			return nil, err
		}
		e.Revision = store.Revision(rev)
		e.Op = store.ChangeOp(op)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (tx *pgReadTx) CountTuples(ctx context.Context) (int64, error) {
	if tx.closed {
		return 0, store.ErrStoreClosed
	}
	var cnt int64
	if err := tx.tx.QueryRow(ctx, `SELECT COUNT(*) FROM tuples`).Scan(&cnt); err != nil {
		return 0, err
	}
	return cnt, nil
}

func (tx *pgReadTx) Close() error {
	if tx.closed {
		return nil
	}
	tx.closed = true
	return tx.tx.Rollback(context.Background())
}

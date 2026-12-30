// Package sqlite implements a pure-Go, WAL-mode, WITHOUT ROWID,
// snapshot-consistent Zanzibar tuple store backed by modernc.org/sqlite.
package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	_ "modernc.org/sqlite" // Register pure-Go SQLite database/sql driver.

	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const schemaDDL = `
CREATE TABLE IF NOT EXISTS rebac_meta (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	revision INTEGER NOT NULL
);
INSERT OR IGNORE INTO rebac_meta (id, revision) VALUES (1, 0);

CREATE TABLE IF NOT EXISTS tuples (
	obj_type TEXT NOT NULL,
	obj_id TEXT NOT NULL,
	relation TEXT NOT NULL,
	subj_type TEXT NOT NULL,
	subj_id TEXT NOT NULL,
	subj_rel TEXT NOT NULL,
	PRIMARY KEY (obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS idx_tuples_subj
	ON tuples (subj_type, subj_id, subj_rel, relation, obj_type, obj_id);

CREATE TABLE IF NOT EXISTS tuple_changelog (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	revision INTEGER NOT NULL,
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

type readWorker struct {
	conn       *sql.Conn
	stmtRev    *sql.Stmt
	stmtObj    *sql.Stmt
	stmtCount  *sql.Stmt
	stmtAll    *sql.Stmt
	stmtLog    *sql.Stmt
	stmtLogLim *sql.Stmt
}

func newReadWorker(ctx context.Context, db *sql.DB) (*readWorker, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	w := &readWorker{conn: conn}
	cleanup := func(e error) (*readWorker, error) {
		_ = w.close()
		return nil, e
	}

	if _, err = conn.ExecContext(ctx, `
		PRAGMA query_only = ON;
		PRAGMA busy_timeout = 5000;
		PRAGMA cache_size = -65536;
		PRAGMA mmap_size = 536870912;
		PRAGMA temp_store = MEMORY;
	`); err != nil {
		return cleanup(err)
	}

	if w.stmtRev, err = conn.PrepareContext(ctx, `SELECT revision FROM rebac_meta WHERE id = 1`); err != nil {
		return cleanup(err)
	}
	if w.stmtObj, err = conn.PrepareContext(ctx, `
		SELECT obj_type, obj_id, relation, subj_type, subj_id, subj_rel
		FROM tuples
		WHERE obj_type = ? AND obj_id = ?
		ORDER BY relation, subj_type, subj_id, subj_rel
	`); err != nil {
		return cleanup(err)
	}
	if w.stmtCount, err = conn.PrepareContext(ctx, `SELECT COUNT(*) FROM tuples`); err != nil {
		return cleanup(err)
	}
	if w.stmtAll, err = conn.PrepareContext(ctx, `
		SELECT obj_type, obj_id, relation, subj_type, subj_id, subj_rel
		FROM tuples
		ORDER BY obj_type, obj_id, relation, subj_type, subj_id, subj_rel
	`); err != nil {
		return cleanup(err)
	}
	if w.stmtLog, err = conn.PrepareContext(ctx, `
		SELECT revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel
		FROM tuple_changelog
		WHERE revision > ?
		ORDER BY revision ASC, seq ASC
	`); err != nil {
		return cleanup(err)
	}
	if w.stmtLogLim, err = conn.PrepareContext(ctx, `
		SELECT revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel
		FROM tuple_changelog
		WHERE revision > ?
		ORDER BY revision ASC, seq ASC
		LIMIT ?
	`); err != nil {
		return cleanup(err)
	}
	return w, nil
}

func (w *readWorker) close() error {
	for _, st := range []*sql.Stmt{w.stmtRev, w.stmtObj, w.stmtCount, w.stmtAll, w.stmtLog, w.stmtLogLim} {
		if st != nil {
			_ = st.Close()
		}
	}
	if w.conn != nil {
		return w.conn.Close()
	}
	return nil
}

// Store is a pure-Go SQLite Zanzibar tuple repository with WAL mode,
// single serialized writer, and pre-prepared pooled read connections.
type Store struct {
	writeDB *sql.DB
	readDB  *sql.DB
	writeMu sync.Mutex

	workers   chan *readWorker
	workerMu  sync.Mutex
	allWorker []*readWorker
	closed    atomic.Bool
}

// Open opens or creates a SQLite tuple store at path with WAL mode and covering indexes.
func Open(path string) (*Store, error) {
	ctx := context.Background()
	dsn := buildFileURI(path)

	writeDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite writer: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)

	if _, err = writeDB.ExecContext(ctx, `
		PRAGMA journal_mode = WAL;
		PRAGMA synchronous = NORMAL;
		PRAGMA busy_timeout = 5000;
		PRAGMA cache_size = -65536;
		PRAGMA mmap_size = 536870912;
		PRAGMA temp_store = MEMORY;
	`); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("configure sqlite pragmas: %w", err)
	}

	if _, err = writeDB.ExecContext(ctx, schemaDDL); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("initialize sqlite schema: %w", err)
	}

	poolSize := runtime.NumCPU()
	if poolSize < 4 {
		poolSize = 4
	}
	if poolSize > 16 {
		poolSize = 16
	}

	readDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("open sqlite reader pool: %w", err)
	}
	readDB.SetMaxOpenConns(poolSize)
	readDB.SetMaxIdleConns(poolSize)

	s := &Store{
		writeDB:   writeDB,
		readDB:    readDB,
		workers:   make(chan *readWorker, poolSize),
		allWorker: make([]*readWorker, 0, poolSize),
	}

	for i := 0; i < poolSize; i++ {
		w, err := newReadWorker(ctx, readDB)
		if err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("prepare sqlite read worker %d: %w", i, err)
		}
		s.allWorker = append(s.allWorker, w)
		s.workers <- w
	}

	return s, nil
}

func buildFileURI(path string) string {
	if strings.HasPrefix(path, "file:") {
		return path
	}
	u := &url.URL{Scheme: "file", Path: path}
	return u.String() + "?_pragma=busy_timeout(5000)"
}

func (s *Store) acquireWorker(ctx context.Context) (*readWorker, error) {
	if s.closed.Load() {
		return nil, store.ErrStoreClosed
	}
	select {
	case w := <-s.workers:
		if s.closed.Load() {
			s.workers <- w
			return nil, store.ErrStoreClosed
		}
		return w, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Store) releaseWorker(w *readWorker) {
	s.workers <- w
}

// LatestRevision returns the current committed revision.
func (s *Store) LatestRevision(ctx context.Context) (store.Revision, error) {
	w, err := s.acquireWorker(ctx)
	if err != nil {
		return 0, err
	}
	defer s.releaseWorker(w)

	var rev int64
	if err := w.stmtRev.QueryRowContext(ctx).Scan(&rev); err != nil {
		return 0, fmt.Errorf("read latest revision: %w", err)
	}
	return store.Revision(rev), nil
}

// BeginRead opens a WAL read transaction pinned at the exact Revision observed on BEGIN.
func (s *Store) BeginRead(ctx context.Context) (store.ReadTx, error) {
	w, err := s.acquireWorker(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := w.conn.ExecContext(ctx, `BEGIN DEFERRED`); err != nil {
		s.releaseWorker(w)
		return nil, fmt.Errorf("sqlite begin read tx: %w", err)
	}
	// First SELECT pins the WAL snapshot to this exact committed revision.
	var rev int64
	if err := w.stmtRev.QueryRowContext(ctx).Scan(&rev); err != nil {
		_, _ = w.conn.ExecContext(context.Background(), `ROLLBACK`)
		s.releaseWorker(w)
		return nil, fmt.Errorf("sqlite pin read revision: %w", err)
	}
	return &readTx{
		store:  s,
		worker: w,
		rev:    store.Revision(rev),
	}, nil
}

// WriteTuples atomically writes and deletes tuples, advancing rebac_meta iff >= 1 row changed.
func (s *Store) WriteTuples(ctx context.Context, writes, deletes []tuple.Tuple) (store.Revision, error) {
	if s.closed.Load() {
		return 0, store.ErrStoreClosed
	}
	cleanW, cleanD, err := store.ValidateAndDedupeBatch(writes, deletes)
	if err != nil {
		return 0, err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return 0, store.ErrStoreClosed
	}

	conn, err := s.writeDB.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("sqlite acquire write conn: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return 0, fmt.Errorf("sqlite begin immediate: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()

	var curRev int64
	if err = conn.QueryRowContext(ctx, `SELECT revision FROM rebac_meta WHERE id = 1`).Scan(&curRev); err != nil {
		return 0, fmt.Errorf("sqlite read meta rev: %w", err)
	}

	applied := make([]store.ChangelogEntry, 0, len(cleanW)+len(cleanD))

	if len(cleanW) > 0 {
		var insStmt *sql.Stmt
		insStmt, err = conn.PrepareContext(ctx, `
			INSERT OR IGNORE INTO tuples (obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
			VALUES (?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return 0, fmt.Errorf("sqlite prepare insert: %w", err)
		}
		defer func() { _ = insStmt.Close() }()
		for _, t := range cleanW {
			var res sql.Result
			res, err = insStmt.ExecContext(ctx, t.Object.Type, t.Object.ID, t.Relation, t.Subject.Type, t.Subject.ID, t.Subject.Relation)
			if err != nil {
				return 0, fmt.Errorf("sqlite insert tuple %s: %w", t, err)
			}
			n, _ := res.RowsAffected()
			if n > 0 {
				applied = append(applied, store.ChangelogEntry{Op: store.ChangeOpWrite, Tuple: t})
			}
		}
	}

	if len(cleanD) > 0 {
		var delStmt *sql.Stmt
		delStmt, err = conn.PrepareContext(ctx, `
			DELETE FROM tuples
			WHERE obj_type = ? AND obj_id = ? AND relation = ? AND subj_type = ? AND subj_id = ? AND subj_rel = ?
		`)
		if err != nil {
			return 0, fmt.Errorf("sqlite prepare delete: %w", err)
		}
		defer func() { _ = delStmt.Close() }()
		for _, t := range cleanD {
			var res sql.Result
			res, err = delStmt.ExecContext(ctx, t.Object.Type, t.Object.ID, t.Relation, t.Subject.Type, t.Subject.ID, t.Subject.Relation)
			if err != nil {
				return 0, fmt.Errorf("sqlite delete tuple %s: %w", t, err)
			}
			n, _ := res.RowsAffected()
			if n > 0 {
				applied = append(applied, store.ChangelogEntry{Op: store.ChangeOpDelete, Tuple: t})
			}
		}
	}

	if len(applied) == 0 {
		if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
			return 0, fmt.Errorf("sqlite commit no-op: %w", err)
		}
		committed = true
		return store.Revision(curRev), nil
	}

	nextRev := curRev + 1
	if _, err = conn.ExecContext(ctx, `UPDATE rebac_meta SET revision = ? WHERE id = 1`, nextRev); err != nil {
		return 0, fmt.Errorf("sqlite update meta rev: %w", err)
	}

	logStmt, err := conn.PrepareContext(ctx, `
		INSERT INTO tuple_changelog (revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("sqlite prepare changelog insert: %w", err)
	}
	defer func() { _ = logStmt.Close() }()
	for _, e := range applied {
		if _, err = logStmt.ExecContext(
			ctx, nextRev, string(e.Op),
			e.Tuple.Object.Type, e.Tuple.Object.ID, e.Tuple.Relation,
			e.Tuple.Subject.Type, e.Tuple.Subject.ID, e.Tuple.Subject.Relation,
		); err != nil {
			return 0, fmt.Errorf("sqlite insert changelog: %w", err)
		}
	}

	if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
		return 0, fmt.Errorf("sqlite commit write: %w", err)
	}
	committed = true
	return store.Revision(nextRev), nil
}

// BulkLoad atomically inserts a large slice of tuples using a single prepared statement transaction.
func (s *Store) BulkLoad(ctx context.Context, tuples []tuple.Tuple) (store.Revision, error) {
	if s.closed.Load() {
		return 0, store.ErrStoreClosed
	}
	for i := range tuples {
		if err := tuples[i].Validate(); err != nil {
			return 0, fmt.Errorf("tuple %d: %w", i, err)
		}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return 0, store.ErrStoreClosed
	}

	conn, err := s.writeDB.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("sqlite acquire write conn: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return 0, fmt.Errorf("sqlite begin immediate bulk: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()

	var curRev int64
	if err = conn.QueryRowContext(ctx, `SELECT revision FROM rebac_meta WHERE id = 1`).Scan(&curRev); err != nil {
		return 0, fmt.Errorf("sqlite read meta rev: %w", err)
	}

	insStmt, err := conn.PrepareContext(ctx, `
		INSERT OR IGNORE INTO tuples (obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
		VALUES (?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("sqlite prepare bulk insert: %w", err)
	}
	defer func() { _ = insStmt.Close() }()

	var added []tuple.Tuple
	var insertedCount int64
	recordDetail := len(tuples) <= store.BulkChangelogThreshold
	if recordDetail {
		added = make([]tuple.Tuple, 0, len(tuples))
	}

	for _, t := range tuples {
		var res sql.Result
		res, err = insStmt.ExecContext(ctx, t.Object.Type, t.Object.ID, t.Relation, t.Subject.Type, t.Subject.ID, t.Subject.Relation)
		if err != nil {
			return 0, fmt.Errorf("sqlite bulk insert %s: %w", t, err)
		}
		n, _ := res.RowsAffected()
		if n > 0 {
			insertedCount += n
			if recordDetail {
				added = append(added, t)
			}
		}
	}

	if insertedCount == 0 {
		if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
			return 0, fmt.Errorf("sqlite commit bulk no-op: %w", err)
		}
		committed = true
		return store.Revision(curRev), nil
	}

	nextRev := curRev + 1
	if _, err = conn.ExecContext(ctx, `UPDATE rebac_meta SET revision = ? WHERE id = 1`, nextRev); err != nil {
		return 0, fmt.Errorf("sqlite update meta rev bulk: %w", err)
	}

	if recordDetail {
		var logStmt *sql.Stmt
		logStmt, err = conn.PrepareContext(ctx, `
			INSERT INTO tuple_changelog (revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return 0, fmt.Errorf("sqlite prepare bulk changelog: %w", err)
		}
		defer func() { _ = logStmt.Close() }()
		for _, t := range added {
			if _, err = logStmt.ExecContext(
				ctx, nextRev, string(store.ChangeOpWrite),
				t.Object.Type, t.Object.ID, t.Relation,
				t.Subject.Type, t.Subject.ID, t.Subject.Relation,
			); err != nil {
				return 0, fmt.Errorf("sqlite insert bulk changelog: %w", err)
			}
		}
	} else {
		if _, err = conn.ExecContext(ctx, `
			INSERT INTO tuple_changelog (revision, op, obj_type, obj_id, relation, subj_type, subj_id, subj_rel)
			VALUES (?, ?, '', '', '', '', '', '')
		`, nextRev, string(store.ChangeOpReset)); err != nil {
			return 0, fmt.Errorf("sqlite insert reset marker: %w", err)
		}
	}

	if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
		return 0, fmt.Errorf("sqlite commit bulk: %w", err)
	}
	committed = true
	return store.Revision(nextRev), nil
}

// ExplainObjectQueryPlan returns SQLite's EXPLAIN QUERY PLAN text for ReadObjectTuples.
func (s *Store) ExplainObjectQueryPlan(ctx context.Context, obj tuple.ObjectRef) (string, error) {
	w, err := s.acquireWorker(ctx)
	if err != nil {
		return "", err
	}
	defer s.releaseWorker(w)

	rows, err := w.conn.QueryContext(ctx, `
		EXPLAIN QUERY PLAN
		SELECT obj_type, obj_id, relation, subj_type, subj_id, subj_rel
		FROM tuples
		WHERE obj_type = ? AND obj_id = ?
		ORDER BY relation, subj_type, subj_id, subj_rel
	`, obj.Type, obj.ID)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()

	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			return "", err
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return strings.Join(lines, "\n"), nil
}

// JournalMode reports SQLite's active PRAGMA journal_mode.
func (s *Store) JournalMode(ctx context.Context) (string, error) {
	var mode string
	if err := s.writeDB.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		return "", err
	}
	return mode, nil
}

// Close closes all prepared read connections and database pools.
func (s *Store) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	s.workerMu.Lock()
	workers := append([]*readWorker(nil), s.allWorker...)
	s.workerMu.Unlock()
	for _, w := range workers {
		_ = w.close()
	}
	errR := s.readDB.Close()
	errW := s.writeDB.Close()
	if errW != nil {
		return errW
	}
	return errR
}

func (s *Store) replacePoisonedWorker(bad *readWorker) {
	_ = bad.close()
	if s.closed.Load() {
		return
	}
	fresh, err := newReadWorker(context.Background(), s.readDB)
	if err != nil {
		return
	}
	s.workerMu.Lock()
	if s.closed.Load() {
		s.workerMu.Unlock()
		_ = fresh.close()
		return
	}
	for i, w := range s.allWorker {
		if w == bad {
			s.allWorker[i] = fresh
			break
		}
	}
	s.workerMu.Unlock()
	s.workers <- fresh
}

type readTx struct {
	store  *Store
	worker *readWorker
	rev    store.Revision
	closed bool
}

func (tx *readTx) Revision() store.Revision { return tx.rev }

func (tx *readTx) ReadObjectTuples(ctx context.Context, obj tuple.ObjectRef) ([]tuple.Tuple, error) {
	if tx.closed {
		return nil, store.ErrStoreClosed
	}
	rows, err := tx.worker.stmtObj.QueryContext(ctx, obj.Type, obj.ID)
	if err != nil {
		return nil, fmt.Errorf("sqlite read object tuples: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []tuple.Tuple
	for rows.Next() {
		var t tuple.Tuple
		if err := rows.Scan(&t.Object.Type, &t.Object.ID, &t.Relation, &t.Subject.Type, &t.Subject.ID, &t.Subject.Relation); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (tx *readTx) ReadTuples(ctx context.Context, f store.Filter, limit, offset int) ([]tuple.Tuple, error) {
	if tx.closed {
		return nil, store.ErrStoreClosed
	}
	var conds []string
	var args []any
	if f.ObjectType != "" {
		conds = append(conds, "obj_type = ?")
		args = append(args, f.ObjectType)
	}
	if f.ObjectID != "" {
		conds = append(conds, "obj_id = ?")
		args = append(args, f.ObjectID)
	}
	if f.Relation != "" {
		conds = append(conds, "relation = ?")
		args = append(args, f.Relation)
	}
	if f.SubjectType != "" {
		conds = append(conds, "subj_type = ?")
		args = append(args, f.SubjectType)
	}
	if f.SubjectID != "" {
		conds = append(conds, "subj_id = ?")
		args = append(args, f.SubjectID)
	}
	if f.HasSubjectRel {
		conds = append(conds, "subj_rel = ?")
		args = append(args, f.SubjectRelation)
	}

	var b strings.Builder
	b.WriteString("SELECT obj_type, obj_id, relation, subj_type, subj_id, subj_rel FROM tuples")
	if len(conds) > 0 {
		b.WriteString(" WHERE ")
		b.WriteString(strings.Join(conds, " AND "))
	}
	b.WriteString(" ORDER BY obj_type, obj_id, relation, subj_type, subj_id, subj_rel")
	if limit > 0 {
		b.WriteString(" LIMIT ?")
		args = append(args, limit)
		if offset > 0 {
			b.WriteString(" OFFSET ?")
			args = append(args, offset)
		}
	} else if offset > 0 {
		b.WriteString(" LIMIT -1 OFFSET ?")
		args = append(args, offset)
	}

	rows, err := tx.worker.conn.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite read tuples: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []tuple.Tuple
	for rows.Next() {
		var t tuple.Tuple
		if err := rows.Scan(&t.Object.Type, &t.Object.ID, &t.Relation, &t.Subject.Type, &t.Subject.ID, &t.Subject.Relation); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (tx *readTx) ReadAllTuples(ctx context.Context, fn func(tuple.Tuple) error) error {
	if tx.closed {
		return store.ErrStoreClosed
	}
	rows, err := tx.worker.stmtAll.QueryContext(ctx)
	if err != nil {
		return fmt.Errorf("sqlite read all tuples: %w", err)
	}
	defer func() { _ = rows.Close() }()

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

func (tx *readTx) ReadChangelog(ctx context.Context, sinceRev store.Revision, limit int) ([]store.ChangelogEntry, error) {
	if tx.closed {
		return nil, store.ErrStoreClosed
	}
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = tx.worker.stmtLogLim.QueryContext(ctx, int64(sinceRev), limit)
	} else {
		rows, err = tx.worker.stmtLog.QueryContext(ctx, int64(sinceRev))
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite read changelog: %w", err)
	}
	defer func() { _ = rows.Close() }()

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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (tx *readTx) CountTuples(ctx context.Context) (int64, error) {
	if tx.closed {
		return 0, store.ErrStoreClosed
	}
	var cnt int64
	if err := tx.worker.stmtCount.QueryRowContext(ctx).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("sqlite count tuples: %w", err)
	}
	return cnt, nil
}

func (tx *readTx) Close() error {
	if tx.closed {
		return nil
	}
	tx.closed = true
	_, err := tx.worker.conn.ExecContext(context.Background(), `ROLLBACK`)
	if err != nil {
		// Never return a worker stuck inside an open transaction to the pool.
		tx.store.replacePoisonedWorker(tx.worker)
		return err
	}
	tx.store.releaseWorker(tx.worker)
	return nil
}

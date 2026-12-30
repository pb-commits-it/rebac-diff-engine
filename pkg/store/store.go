// Package store defines the snapshot-consistent Zanzibar relationship tuple
// storage contract, gap-free revision tokens (Zookies), and shared helpers.
package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

// Revision is a strictly monotonic, gap-free snapshot token (Zookie).
type Revision uint64

// ChangeOp classifies a tuple changelog record.
type ChangeOp string

const (
	ChangeOpWrite  ChangeOp = "write"
	ChangeOpDelete ChangeOp = "delete"
	// ChangeOpReset signals that a large BulkLoad replaced or massively updated
	// tuple state at Revision and incremental indexes should rebuild from snapshot.
	ChangeOpReset ChangeOp = "reset"

	// BulkChangelogThreshold is the maximum number of per-tuple changelog rows
	// written by BulkLoad before emitting a single ChangeOpReset marker instead.
	BulkChangelogThreshold = 4096
)

var (
	// ErrConflictingMutation indicates the same tuple was both written and deleted in one batch.
	ErrConflictingMutation = errors.New("conflicting write and delete for same tuple in single batch")
	// ErrStoreClosed indicates an operation was attempted after Close.
	ErrStoreClosed = errors.New("store is closed")
)

// ChangelogEntry records one committed tuple mutation or bulk reset marker.
type ChangelogEntry struct {
	Revision Revision    `json:"revision"`
	Op       ChangeOp    `json:"op"`
	Tuple    tuple.Tuple `json:"tuple"`
}

// Filter constrains ReadTuples queries. Empty string fields act as wildcards,
// except SubjectRelation which only filters when HasSubjectRel is true.
type Filter struct {
	ObjectType      string
	ObjectID        string
	Relation        string
	SubjectType     string
	SubjectID       string
	SubjectRelation string
	HasSubjectRel   bool
}

// Matches reports whether t satisfies f.
func (f Filter) Matches(t tuple.Tuple) bool {
	if f.ObjectType != "" && t.Object.Type != f.ObjectType {
		return false
	}
	if f.ObjectID != "" && t.Object.ID != f.ObjectID {
		return false
	}
	if f.Relation != "" && t.Relation != f.Relation {
		return false
	}
	if f.SubjectType != "" && t.Subject.Type != f.SubjectType {
		return false
	}
	if f.SubjectID != "" && t.Subject.ID != f.SubjectID {
		return false
	}
	if f.HasSubjectRel && t.Subject.Relation != f.SubjectRelation {
		return false
	}
	return true
}

// ReadTx represents a snapshot-pinned read-only view of the tuple store at Revision().
type ReadTx interface {
	Revision() Revision
	ReadObjectTuples(ctx context.Context, obj tuple.ObjectRef) ([]tuple.Tuple, error)
	ReadTuples(ctx context.Context, f Filter, limit, offset int) ([]tuple.Tuple, error)
	ReadAllTuples(ctx context.Context, fn func(tuple.Tuple) error) error
	ReadChangelog(ctx context.Context, sinceRev Revision, limit int) ([]ChangelogEntry, error)
	CountTuples(ctx context.Context) (int64, error)
	Close() error
}

// Store is the durable or in-memory tuple repository interface.
type Store interface {
	LatestRevision(ctx context.Context) (Revision, error)
	BeginRead(ctx context.Context) (ReadTx, error)
	WriteTuples(ctx context.Context, writes []tuple.Tuple, deletes []tuple.Tuple) (Revision, error)
	BulkLoad(ctx context.Context, tuples []tuple.Tuple) (Revision, error)
	Close() error
}

// ValidateAndDedupeBatch validates every tuple, deduplicates writes and deletes
// deterministically, and rejects batches containing conflicting add+delete pairs.
func ValidateAndDedupeBatch(writes, deletes []tuple.Tuple) ([]tuple.Tuple, []tuple.Tuple, error) {
	wSet := make(map[tuple.Tuple]struct{}, len(writes))
	for _, t := range writes {
		if err := t.Validate(); err != nil {
			return nil, nil, err
		}
		wSet[t] = struct{}{}
	}
	dSet := make(map[tuple.Tuple]struct{}, len(deletes))
	for _, t := range deletes {
		if err := t.Validate(); err != nil {
			return nil, nil, err
		}
		if _, conflict := wSet[t]; conflict {
			return nil, nil, fmt.Errorf("%w: %s", ErrConflictingMutation, t.String())
		}
		dSet[t] = struct{}{}
	}

	outW := make([]tuple.Tuple, 0, len(wSet))
	for t := range wSet {
		outW = append(outW, t)
	}
	sort.Slice(outW, func(i, j int) bool { return tuple.Compare(outW[i], outW[j]) < 0 })

	outD := make([]tuple.Tuple, 0, len(dSet))
	for t := range dSet {
		outD = append(outD, t)
	}
	sort.Slice(outD, func(i, j int) bool { return tuple.Compare(outD[i], outD[j]) < 0 })

	return outW, outD, nil
}

var (
	kvPasswordRe    = regexp.MustCompile(`(?i)\b(password\s*=\s*|pass\s*=\s*)(?:'[^']*'|"[^"]*"|[^\s&#]+)`)
	queryPasswordRe = regexp.MustCompile(`(?i)([?&](?:password|pass|pwd)=)[^&#]*`)
)

// RedactDSN strips credentials from PostgreSQL URLs (including malformed URLs with
// unescaped '#', '%', '@', or invalid ports), query-string passwords, and keyword/value DSNs
// so secrets never appear in error messages, logs, JSON, or SARIF reports.
func RedactDSN(dsn string) string {
	trimmed := strings.TrimSpace(dsn)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		schemeEnd := strings.Index(trimmed, "://") + 3
		rest := trimmed[schemeEnd:]

		// Locate authority boundary before query/path so '@' inside passwords is handled via LastIndex.
		authEnd := len(rest)
		if qIdx := strings.IndexByte(rest, '?'); qIdx >= 0 && qIdx < authEnd {
			authEnd = qIdx
		}
		if sIdx := strings.IndexByte(rest, '/'); sIdx >= 0 && sIdx < authEnd {
			authEnd = sIdx
		}
		authority := rest[:authEnd]
		suffix := rest[authEnd:]

		if atIdx := strings.LastIndexByte(authority, '@'); atIdx >= 0 {
			userInfo := authority[:atIdx]
			hostPart := authority[atIdx:]
			if colonIdx := strings.IndexByte(userInfo, ':'); colonIdx >= 0 {
				authority = userInfo[:colonIdx] + ":REDACTED" + hostPart
			}
		}

		redacted := trimmed[:schemeEnd] + authority + suffix
		redacted = queryPasswordRe.ReplaceAllString(redacted, "${1}REDACTED")
		return kvPasswordRe.ReplaceAllString(redacted, "${1}REDACTED")
	}
	redacted := queryPasswordRe.ReplaceAllString(dsn, "${1}REDACTED")
	return kvPasswordRe.ReplaceAllString(redacted, "${1}REDACTED")
}

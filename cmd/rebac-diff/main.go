// Command rebac-diff provides an embeddable Zanzibar authorization CLI,
// symbolic schema-change diff prover, policy-shadowing verifier, and benchmark runner.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/diff"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/engine"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store/postgres"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store/sqlite"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/version"
)

const (
	exitOK        = 0
	exitPolicy    = 1
	exitUsage     = 2
	exitSoundness = 3
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return exitUsage
	}

	switch args[0] {
	case "version", "--version", "-v":
		_, _ = fmt.Fprintln(stdout, version.Version)
		return exitOK
	case "help", "--help", "-h":
		printUsage(stdout)
		return exitOK
	case "check":
		return runCheck(args[1:], stdout, stderr)
	case "explain":
		return runExplain(args[1:], stdout, stderr)
	case "expand":
		return runExpand(args[1:], stdout, stderr)
	case "load":
		return runLoad(args[1:], stdout, stderr)
	case "diff":
		return runDiff(args[1:], stdout, stderr)
	case "shadow":
		return runShadow(args[1:], stdout, stderr)
	case "bench":
		return runBench(args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "unknown subcommand %q\n", args[0])
		printUsage(stderr)
		return exitUsage
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `rebac-diff — Zanzibar ReBAC engine & symbolic schema-diff verifier

Usage:
  rebac-diff check   --schema <file> --store <sqlite|pg-dsn> --object <t:id> --relation <rel> --subject <subj> [--min-rev N] [--format text|json]
  rebac-diff explain --schema <file> --store <sqlite|pg-dsn> --object <t:id> --relation <rel> --subject <subj> [--min-rev N] [--format text|json]
  rebac-diff expand  --schema <file> --store <sqlite|pg-dsn> --object <t:id> --relation <rel> [--min-rev N] [--format text|json]
  rebac-diff load    --store <sqlite|pg-dsn> --file <tuples.txt>
  rebac-diff diff    --old <old.rebac> --new <new.rebac> [--store <sqlite|pg-dsn>] [--max-checks N] [--depth D] [--instances K] [--fail-on widening|narrowing|any] [--format text|json|sarif]
  rebac-diff shadow  --schema <schema.rebac> [--depth D] [--instances K] [--format text|json|sarif]
  rebac-diff bench   [--tuples 1000000] [--checks 10000] [--db <path>] [--format text|json]
  rebac-diff version

Exit codes:
  0  Allowed / Equivalent / Clean
  1  Denied / Policy diff or shadowing findings detected
  2  Usage, parse, schema, or store error
  3  Internal soundness violation or solver budget exhausted (fail-closed)
`)
}

func loadSchemaFile(path string) (*schema.Schema, error) {
	cleanPath := filepath.Clean(path)
	f, err := os.Open(cleanPath) // #nosec G304 -- user-supplied CLI schema file path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	// Read at most MaxInputBytes + 1 to enforce hard 4 MiB input bound fail-closed.
	data, err := io.ReadAll(io.LimitReader(f, schema.MaxInputBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > schema.MaxInputBytes {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", schema.ErrInputTooLarge, path, schema.MaxInputBytes)
	}
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "{") {
		return schema.ParseJSON(data)
	}
	return schema.Parse(string(data))
}

func openStore(ctx context.Context, dsn string) (store.Store, error) {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		return nil, errors.New("--store path or PostgreSQL DSN is required")
	}
	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") || strings.Contains(trimmed, "host=") {
		return postgres.Open(ctx, trimmed)
	}
	return sqlite.Open(trimmed)
}

func writeJSON(w io.Writer, v any) int {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return exitUsage
	}
	return exitOK
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	schemaPath := fs.String("schema", "", "schema file path")
	storeDSN := fs.String("store", "", "SQLite file path or PostgreSQL DSN")
	objStr := fs.String("object", "", "object reference (type:id)")
	relStr := fs.String("relation", "", "relation or permission name")
	subjStr := fs.String("subject", "", "subject reference (type:id or type:id#rel)")
	minRev := fs.Uint64("min-rev", 0, "minimum Zookie revision")
	format := fs.String("format", "text", "output format: text|json")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	s, err := loadSchemaFile(*schemaPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "schema error: %v\n", err)
		return exitUsage
	}
	obj, err := tuple.ParseObject(*objStr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "object error: %v\n", err)
		return exitUsage
	}
	subj, err := tuple.ParseSubject(*subjStr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "subject error: %v\n", err)
		return exitUsage
	}

	ctx := context.Background()
	st, err := openStore(ctx, *storeDSN)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "store error: %v\n", err)
		return exitUsage
	}
	defer func() { _ = st.Close() }()

	eng := engine.New(s, st, engine.Config{})
	resp, err := eng.Check(ctx, engine.CheckRequest{
		Object:      obj,
		Relation:    *relStr,
		Subject:     subj,
		MinRevision: store.Revision(*minRev),
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "check error: %v\n", err)
		return exitUsage
	}

	switch *format {
	case "json":
		if writeJSON(stdout, resp) != exitOK {
			return exitUsage
		}
	case "text":
		verdict := "DENIED"
		if resp.Allowed {
			verdict = "ALLOWED"
		}
		_, _ = fmt.Fprintf(stdout, "%s  %s#%s@%s  (rev=%d source=%s)\n", verdict, obj, *relStr, subj, resp.Revision, resp.Source)
	default:
		_, _ = fmt.Fprintf(stderr, "unsupported format %q\n", *format)
		return exitUsage
	}
	if !resp.Allowed {
		return exitPolicy
	}
	return exitOK
}

func runExplain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("explain", flag.ContinueOnError)
	fs.SetOutput(stderr)
	schemaPath := fs.String("schema", "", "schema file path")
	storeDSN := fs.String("store", "", "SQLite file path or PostgreSQL DSN")
	objStr := fs.String("object", "", "object reference (type:id)")
	relStr := fs.String("relation", "", "relation or permission name")
	subjStr := fs.String("subject", "", "subject reference (type:id or type:id#rel)")
	minRev := fs.Uint64("min-rev", 0, "minimum Zookie revision")
	format := fs.String("format", "text", "output format: text|json")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	s, err := loadSchemaFile(*schemaPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "schema error: %v\n", err)
		return exitUsage
	}
	obj, err := tuple.ParseObject(*objStr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "object error: %v\n", err)
		return exitUsage
	}
	subj, err := tuple.ParseSubject(*subjStr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "subject error: %v\n", err)
		return exitUsage
	}

	ctx := context.Background()
	st, err := openStore(ctx, *storeDSN)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "store error: %v\n", err)
		return exitUsage
	}
	defer func() { _ = st.Close() }()

	eng := engine.New(s, st, engine.Config{})
	resp, err := eng.Explain(ctx, engine.CheckRequest{
		Object:      obj,
		Relation:    *relStr,
		Subject:     subj,
		MinRevision: store.Revision(*minRev),
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "explain error: %v\n", err)
		return exitUsage
	}

	switch *format {
	case "json":
		return writeJSON(stdout, resp)
	case "text":
		printTrace(stdout, resp.Trace, 0)
		return exitOK
	default:
		_, _ = fmt.Fprintf(stderr, "unsupported format %q\n", *format)
		return exitUsage
	}
}

func printTrace(w io.Writer, node *engine.TraceNode, indent int) {
	if node == nil {
		return
	}
	prefix := strings.Repeat("  ", indent)
	state := "FALSE"
	if node.Allowed {
		state = "TRUE"
	}
	if node.Detail != "" {
		_, _ = fmt.Fprintf(w, "%s[%s] %s %s#%s@%s (%s)\n", prefix, state, node.Kind, node.Object, node.Relation, node.Subject, node.Detail)
	} else {
		_, _ = fmt.Fprintf(w, "%s[%s] %s %s#%s@%s\n", prefix, state, node.Kind, node.Object, node.Relation, node.Subject)
	}
	for _, c := range node.Children {
		printTrace(w, c, indent+1)
	}
}

func runExpand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("expand", flag.ContinueOnError)
	fs.SetOutput(stderr)
	schemaPath := fs.String("schema", "", "schema file path")
	storeDSN := fs.String("store", "", "SQLite file path or PostgreSQL DSN")
	objStr := fs.String("object", "", "object reference (type:id)")
	relStr := fs.String("relation", "", "relation or permission name")
	minRev := fs.Uint64("min-rev", 0, "minimum Zookie revision")
	format := fs.String("format", "text", "output format: text|json")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	s, err := loadSchemaFile(*schemaPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "schema error: %v\n", err)
		return exitUsage
	}
	obj, err := tuple.ParseObject(*objStr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "object error: %v\n", err)
		return exitUsage
	}

	ctx := context.Background()
	st, err := openStore(ctx, *storeDSN)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "store error: %v\n", err)
		return exitUsage
	}
	defer func() { _ = st.Close() }()

	eng := engine.New(s, st, engine.Config{})
	resp, err := eng.Expand(ctx, engine.ExpandRequest{
		Object:      obj,
		Relation:    *relStr,
		MinRevision: store.Revision(*minRev),
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "expand error: %v\n", err)
		return exitUsage
	}

	switch *format {
	case "json":
		return writeJSON(stdout, resp)
	case "text":
		printExpand(stdout, resp.Tree, 0)
		return exitOK
	default:
		_, _ = fmt.Fprintf(stderr, "unsupported format %q\n", *format)
		return exitUsage
	}
}

func printExpand(w io.Writer, node *engine.ExpandNode, indent int) {
	if node == nil {
		return
	}
	prefix := strings.Repeat("  ", indent)
	_, _ = fmt.Fprintf(w, "%s(%s) %s#%s", prefix, node.Kind, node.Object, node.Relation)
	if len(node.Subjects) > 0 {
		_, _ = fmt.Fprintf(w, " [%s]", strings.Join(node.Subjects, ", "))
	}
	_, _ = fmt.Fprintln(w)
	for _, c := range node.Children {
		printExpand(w, c, indent+1)
	}
}

func runLoad(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storeDSN := fs.String("store", "", "SQLite file path or PostgreSQL DSN")
	filePath := fs.String("file", "", "tuple lines file path")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *filePath == "" {
		_, _ = fmt.Fprintln(stderr, "--file is required")
		return exitUsage
	}

	cleanFile := filepath.Clean(*filePath)
	f, err := os.Open(cleanFile) // #nosec G304 -- user-supplied CLI tuple file path
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "open tuple file: %v\n", err)
		return exitUsage
	}
	defer func() { _ = f.Close() }()

	ctx := context.Background()
	st, err := openStore(ctx, *storeDSN)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "store error: %v\n", err)
		return exitUsage
	}
	defer func() { _ = st.Close() }()

	const batchSize = 4096
	batch := make([]tuple.Tuple, 0, batchSize)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	total := 0
	lineNo := 0
	var lastRev store.Revision

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		rev, bErr := st.BulkLoad(ctx, batch)
		if bErr != nil {
			return bErr
		}
		lastRev = rev
		total += len(batch)
		batch = batch[:0]
		return nil
	}

	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		parsed, pErr := tuple.ParseChain(line)
		if pErr != nil {
			_, _ = fmt.Fprintf(stderr, "line %d parse error: %v\n", lineNo, pErr)
			return exitUsage
		}
		batch = append(batch, parsed...)
		if len(batch) >= batchSize {
			if err := flush(); err != nil {
				_, _ = fmt.Fprintf(stderr, "bulk load error: %v\n", err)
				return exitUsage
			}
		}
	}
	if err := scanner.Err(); err != nil {
		_, _ = fmt.Fprintf(stderr, "read tuple file: %v\n", err)
		return exitUsage
	}
	if err := flush(); err != nil {
		_, _ = fmt.Fprintf(stderr, "bulk load error: %v\n", err)
		return exitUsage
	}
	if total == 0 {
		lastRev, _ = st.LatestRevision(ctx)
	}
	_, _ = fmt.Fprintf(stdout, "loaded %d tuples (rev=%d)\n", total, lastRev)
	return exitOK
}

type diffCLIOutput struct {
	OldSchema string                   `json:"old_schema"`
	NewSchema string                   `json:"new_schema"`
	Symbolic  *diff.DiffReport         `json:"symbolic"`
	Corpus    *diff.CorpusImpactReport `json:"corpus,omitempty"`
}

func runDiff(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	oldPath := fs.String("old", "", "baseline schema file path")
	newPath := fs.String("new", "", "candidate schema file path")
	storeDSN := fs.String("store", "", "optional SQLite/PostgreSQL store for live blast-radius impact")
	maxChecks := fs.Int("max-checks", diff.DefaultCorpusMaxChecks, "max checks for optional live-store corpus diff")
	depth := fs.Int("depth", diff.DefaultDepth, "Kleene unrolling depth for cyclic permissions")
	instances := fs.Int("instances", diff.DefaultInstancesPerType, "symbolic instances per type K")
	timeoutSec := fs.Int("timeout-sec", 15, "solver wall-clock timeout in seconds")
	failOn := fs.String("fail-on", "widening", "exit 1 condition: widening|narrowing|any")
	format := fs.String("format", "text", "output format: text|json|sarif")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *oldPath == "" || *newPath == "" {
		_, _ = fmt.Fprintln(stderr, "--old and --new schema paths are required")
		return exitUsage
	}
	if *failOn != "widening" && *failOn != "narrowing" && *failOn != "any" {
		_, _ = fmt.Fprintf(stderr, "invalid --fail-on %q (expected widening|narrowing|any)\n", *failOn)
		return exitUsage
	}
	if *depth < 1 || *depth > diff.MaxSymbolicDepth {
		_, _ = fmt.Fprintf(stderr, "invalid --depth %d (must be in [1, %d])\n", *depth, diff.MaxSymbolicDepth)
		return exitUsage
	}
	if *instances < 1 || *instances > diff.MaxInstancesPerType {
		_, _ = fmt.Fprintf(stderr, "invalid --instances %d (must be in [1, %d])\n", *instances, diff.MaxInstancesPerType)
		return exitUsage
	}

	oldS, err := loadSchemaFile(*oldPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "old schema error: %v\n", err)
		return exitUsage
	}
	newS, err := loadSchemaFile(*newPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "new schema error: %v\n", err)
		return exitUsage
	}

	ctx := context.Background()
	opts := diff.Options{
		Depth:            *depth,
		InstancesPerType: *instances,
		Timeout:          time.Duration(*timeoutSec) * time.Second,
	}

	rep, err := diff.CompareSchemas(ctx, oldS, newS, opts)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "diff verification error: %v\n", err)
		if errors.Is(err, diff.ErrSoundnessViolation) || errors.Is(err, diff.ErrSolverBudgetExceeded) {
			return exitSoundness
		}
		return exitUsage
	}

	var corpusRep *diff.CorpusImpactReport
	if *storeDSN != "" {
		st, sErr := openStore(ctx, *storeDSN)
		if sErr != nil {
			_, _ = fmt.Fprintf(stderr, "store error: %v\n", sErr)
			return exitUsage
		}
		defer func() { _ = st.Close() }()
		corpusRep, err = diff.AnalyzeStoreImpact(ctx, oldS, newS, st, diff.CorpusOptions{
			MaxChecks:      *maxChecks,
			SymbolicOpt:    opts,
			SymbolicReport: rep,
		})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "corpus impact error: %v\n", err)
			return exitUsage
		}
	}

	switch *format {
	case "json":
		if writeJSON(stdout, diffCLIOutput{
			OldSchema: *oldPath,
			NewSchema: *newPath,
			Symbolic:  rep,
			Corpus:    corpusRep,
		}) != exitOK {
			return exitUsage
		}
	case "sarif":
		if writeJSON(stdout, buildDiffSARIF(*newPath, rep, corpusRep)) != exitOK {
			return exitUsage
		}
	case "text":
		printDiffText(stdout, rep, corpusRep)
	default:
		_, _ = fmt.Fprintf(stderr, "unsupported format %q\n", *format)
		return exitUsage
	}

	corpusGained := corpusRep != nil && len(corpusRep.Gained) > 0
	corpusLost := corpusRep != nil && len(corpusRep.Lost) > 0

	switch *failOn {
	case "widening":
		if rep.HasWidening() || corpusGained {
			return exitPolicy
		}
	case "narrowing":
		if rep.HasNarrowing() || corpusLost {
			return exitPolicy
		}
	case "any":
		if rep.HasAnyChange() || corpusGained || corpusLost {
			return exitPolicy
		}
	}
	return exitOK
}

func printDiffText(w io.Writer, rep *diff.DiffReport, corpus *diff.CorpusImpactReport) {
	for _, p := range rep.Permissions {
		proofTag := fmt.Sprintf("bounded(K=%d,D=%d)", p.InstancesPerType, p.DepthBound)
		if p.ExactProof {
			proofTag = "exact"
		}
		_, _ = fmt.Fprintf(w, "%-20s %s#%s  [%s]\n", p.Verdict, p.Type, p.Permission, proofTag)
		if p.WideningWitness != nil {
			_, _ = fmt.Fprintf(w, "  widening witness: %s#%s for %s (old=%v -> new=%v)\n",
				p.WideningWitness.Object, p.WideningWitness.Relation, p.WideningWitness.Subject,
				p.WideningWitness.OldAllowed, p.WideningWitness.NewAllowed)
			for _, t := range p.WideningWitness.Tuples {
				_, _ = fmt.Fprintf(w, "    + %s\n", t.String())
			}
		}
		if p.NarrowingWitness != nil {
			_, _ = fmt.Fprintf(w, "  narrowing witness: %s#%s for %s (old=%v -> new=%v)\n",
				p.NarrowingWitness.Object, p.NarrowingWitness.Relation, p.NarrowingWitness.Subject,
				p.NarrowingWitness.OldAllowed, p.NarrowingWitness.NewAllowed)
			for _, t := range p.NarrowingWitness.Tuples {
				_, _ = fmt.Fprintf(w, "    - %s\n", t.String())
			}
		}
	}
	_, _ = fmt.Fprintf(w, "solved in %.2f ms\n", rep.DurationMS)
	if corpus != nil {
		_, _ = fmt.Fprintf(w, "live-store impact (rev=%d, checks=%d, truncated=%v): gained=%d lost=%d\n",
			corpus.Revision, corpus.ChecksRun, corpus.Truncated, len(corpus.Gained), len(corpus.Lost))
	}
}

func runShadow(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("shadow", flag.ContinueOnError)
	fs.SetOutput(stderr)
	schemaPath := fs.String("schema", "", "schema file path")
	depth := fs.Int("depth", diff.DefaultDepth, "Kleene unrolling depth for cyclic permissions")
	instances := fs.Int("instances", diff.DefaultInstancesPerType, "symbolic instances per type K")
	timeoutSec := fs.Int("timeout-sec", 15, "solver wall-clock timeout in seconds")
	format := fs.String("format", "text", "output format: text|json|sarif")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *schemaPath == "" {
		_, _ = fmt.Fprintln(stderr, "--schema path is required")
		return exitUsage
	}
	if *depth < 1 || *depth > diff.MaxSymbolicDepth {
		_, _ = fmt.Fprintf(stderr, "invalid --depth %d (must be in [1, %d])\n", *depth, diff.MaxSymbolicDepth)
		return exitUsage
	}
	if *instances < 1 || *instances > diff.MaxInstancesPerType {
		_, _ = fmt.Fprintf(stderr, "invalid --instances %d (must be in [1, %d])\n", *instances, diff.MaxInstancesPerType)
		return exitUsage
	}

	s, err := loadSchemaFile(*schemaPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "schema error: %v\n", err)
		return exitUsage
	}

	ctx := context.Background()
	rep, err := diff.AuditShadowing(ctx, s, diff.Options{
		Depth:            *depth,
		InstancesPerType: *instances,
		Timeout:          time.Duration(*timeoutSec) * time.Second,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "shadow audit error: %v\n", err)
		if errors.Is(err, diff.ErrSolverBudgetExceeded) {
			return exitSoundness
		}
		return exitUsage
	}

	switch *format {
	case "json":
		if writeJSON(stdout, rep) != exitOK {
			return exitUsage
		}
	case "sarif":
		if writeJSON(stdout, buildShadowSARIF(*schemaPath, rep)) != exitOK {
			return exitUsage
		}
	case "text":
		if len(rep.Findings) == 0 {
			_, _ = fmt.Fprintf(stdout, "CLEAN: 0 policy-shadowing findings (%.2f ms)\n", rep.DurationMS)
		} else {
			for _, f := range rep.Findings {
				_, _ = fmt.Fprintf(stdout, "%-28s %s#%s (%d:%d): %s\n", f.Kind, f.Type, f.Permission, f.Span.Line, f.Span.Col, f.Message)
			}
			_, _ = fmt.Fprintf(stdout, "%d findings in %.2f ms\n", len(rep.Findings), rep.DurationMS)
		}
	default:
		_, _ = fmt.Fprintf(stderr, "unsupported format %q\n", *format)
		return exitUsage
	}

	if len(rep.Findings) > 0 {
		return exitPolicy
	}
	return exitOK
}

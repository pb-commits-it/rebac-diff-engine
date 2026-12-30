package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/engine"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/store/sqlite"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const benchSchemaDSL = `
type user {}

type group {
  relation member: user | group#member
}

type folder {
  relation parent: folder
  relation viewer: user | group#member
  relation blocked: user | group#member
  permission view = (viewer | parent->view) - blocked
}

type document {
  relation parent: folder
  relation owner: user
  relation editor: user | group#member
  relation viewer: user | group#member
  relation blocked: user | group#member
  permission edit = (owner | editor) - blocked
  permission view = (edit | viewer | parent->view) - blocked
}
`

type latencyStats struct {
	Samples int     `json:"samples"`
	Allowed int     `json:"allowed"`
	Denied  int     `json:"denied"`
	P50US   float64 `json:"p50_us"`
	P95US   float64 `json:"p95_us"`
	P99US   float64 `json:"p99_us"`
	MeanUS  float64 `json:"mean_us"`
	MaxUS   float64 `json:"max_us"`
}

type benchReport struct {
	TotalTuples         int64        `json:"total_tuples"`
	DBBytes             int64        `json:"db_bytes"`
	BulkLoadMS          float64      `json:"bulk_load_ms"`
	LeopardBuildMS      float64      `json:"leopard_build_ms"`
	LeopardUsersets     int          `json:"leopard_usersets"`
	LeopardMembers      int          `json:"leopard_members"`
	MixedLeopardCached  latencyStats `json:"mixed_leopard_cached"`
	ColdLeopardUncached latencyStats `json:"cold_leopard_uncached"`
	BaselineNoLeopard   latencyStats `json:"baseline_no_leopard"`
	LeopardP99Speedup   float64      `json:"leopard_p99_speedup"`
}

func runBench(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetTuples := fs.Int("tuples", 1000000, "target number of tuples in enterprise org graph")
	checks := fs.Int("checks", 10000, "number of Check() samples per regime")
	baselineChecks := fs.Int("baseline-checks", 0, "number of Check() samples for unindexed no-Leopard baseline (0 = same as --checks)")
	dbPath := fs.String("db", "", "optional SQLite path (uses temporary file if omitted)")
	format := fs.String("format", "text", "output format: text|json")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *targetTuples < 200 || *checks < 10 {
		_, _ = fmt.Fprintln(stderr, "--tuples must be >= 200 and --checks >= 10")
		return exitUsage
	}

	s, err := schema.Parse(benchSchemaDSL)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bench schema parse: %v\n", err)
		return exitUsage
	}

	cleanupTemp := false
	actualDB := *dbPath
	if actualDB == "" {
		var dir string
		dir, err = os.MkdirTemp("", "rebac-bench-*")
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "mktemp: %v\n", err)
			return exitUsage
		}
		actualDB = filepath.Join(dir, "enterprise.db")
		cleanupTemp = true
		defer func() {
			if cleanupTemp {
				_ = os.RemoveAll(dir)
			}
		}()
	}

	ctx := context.Background()
	st, err := sqlite.Open(actualDB)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "open sqlite: %v\n", err)
		return exitUsage
	}
	defer func() { _ = st.Close() }()

	tuples, numUsers, numDocs := generateEnterpriseGraph(*targetTuples)

	tLoadStart := time.Now()
	// BulkLoad in chunks of 100,000 tuples to keep peak RSS modest.
	const chunkSize = 100000
	for start := 0; start < len(tuples); start += chunkSize {
		end := min(start+chunkSize, len(tuples))
		if _, err = st.BulkLoad(ctx, tuples[start:end]); err != nil {
			_, _ = fmt.Fprintf(stderr, "bulk load chunk: %v\n", err)
			return exitUsage
		}
	}
	bulkLoadMS := float64(time.Since(tLoadStart).Microseconds()) / 1000.0

	tx, err := st.BeginRead(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "begin read: %v\n", err)
		return exitUsage
	}
	actualCount, err := tx.CountTuples(ctx)
	_ = tx.Close()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "count tuples: %v\n", err)
		return exitUsage
	}

	// Build Leopard Roaring Bitmap index & time cold construction.
	engMixed := engine.New(s, st, engine.Config{CacheCapacity: 65536, DisableLeopard: false})
	tLeoStart := time.Now()
	snap, err := engMixed.WarmLeopard(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warm leopard: %v\n", err)
		return exitUsage
	}
	leopardBuildMS := float64(time.Since(tLeoStart).Microseconds()) / 1000.0

	// Pre-generate deterministic query sequences for all 3 regimes.
	// 1. Realistic enterprise mixed workload: 80% hot working set (Zipfian hot docs/users) + 20% long-tail cold docs.
	//    Warm up with an independent request sequence (separate seed 9009) so warmup does not reuse measured queries.
	warmupReqs := buildBenchRequests(min(2000, *checks), numUsers, numDocs, true, 9009)
	mixedReqs := buildBenchRequests(*checks, numUsers, numDocs, true, 1001)
	// 2. 100% cold check cache (every request hits SQLite WAL + Leopard Roaring Bitmap).
	coldReqs := buildBenchRequests(*checks, numUsers, numDocs, false, 2002)
	// 3. Baseline unindexed recursive SQLite traversal (no Leopard, no check cache).
	nBase := *checks
	if *baselineChecks > 0 && *baselineChecks < nBase {
		nBase = *baselineChecks
	}
	baseReqs := coldReqs[:nBase]

	for i := 0; i < len(warmupReqs); i++ {
		if _, err = engMixed.Check(ctx, warmupReqs[i]); err != nil {
			_, _ = fmt.Fprintf(stderr, "warmup check error: %v\n", err)
			return exitUsage
		}
	}

	mixedStats, err := measureChecks(ctx, engMixed, mixedReqs)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mixed bench error: %v\n", err)
		return exitUsage
	}

	engCold := engine.New(s, st, engine.Config{DisableCache: true, DisableLeopard: false})
	if _, err = engCold.WarmLeopard(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "warm leopard cold: %v\n", err)
		return exitUsage
	}
	coldStats, err := measureChecks(ctx, engCold, coldReqs)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold bench error: %v\n", err)
		return exitUsage
	}

	engBase := engine.New(s, st, engine.Config{DisableCache: true, DisableLeopard: true})
	baseStats, err := measureChecks(ctx, engBase, baseReqs)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "baseline bench error: %v\n", err)
		return exitUsage
	}

	var dbBytes int64
	if fi, statErr := os.Stat(actualDB); statErr == nil {
		dbBytes = fi.Size()
	}

	speedup := 0.0
	if coldStats.P99US > 0 {
		speedup = baseStats.P99US / coldStats.P99US
	}

	rep := benchReport{
		TotalTuples:         actualCount,
		DBBytes:             dbBytes,
		BulkLoadMS:          bulkLoadMS,
		LeopardBuildMS:      leopardBuildMS,
		LeopardUsersets:     snap.UsersetCount(),
		LeopardMembers:      snap.MemberCount(),
		MixedLeopardCached:  mixedStats,
		ColdLeopardUncached: coldStats,
		BaselineNoLeopard:   baseStats,
		LeopardP99Speedup:   speedup,
	}

	switch *format {
	case "json":
		return writeJSON(stdout, rep)
	case "text":
		_, _ = fmt.Fprintf(stdout, "Enterprise ReBAC Benchmark (SQLite WAL WITHOUT ROWID, %d tuples, %.1f MiB)\n",
			rep.TotalTuples, float64(rep.DBBytes)/(1024*1024))
		_, _ = fmt.Fprintf(stdout, "  BulkLoad: %.1f ms | Leopard build: %.1f ms (%d usersets, %d members)\n",
			rep.BulkLoadMS, rep.LeopardBuildMS, rep.LeopardUsersets, rep.LeopardMembers)
		_, _ = fmt.Fprintf(stdout, "  [1] Mixed (Leopard + Cache, n=%d):  p50=%.1f us  p95=%.1f us  p99=%.1f us  max=%.1f us  (allow=%d deny=%d)\n",
			mixedStats.Samples, mixedStats.P50US, mixedStats.P95US, mixedStats.P99US, mixedStats.MaxUS, mixedStats.Allowed, mixedStats.Denied)
		_, _ = fmt.Fprintf(stdout, "  [2] Cold  (Leopard only,  n=%d):  p50=%.1f us  p95=%.1f us  p99=%.1f us  max=%.1f us  (allow=%d deny=%d)\n",
			coldStats.Samples, coldStats.P50US, coldStats.P95US, coldStats.P99US, coldStats.MaxUS, coldStats.Allowed, coldStats.Denied)
		_, _ = fmt.Fprintf(stdout, "  [3] Base  (No Leopard,    n=%d):  p50=%.1f us  p95=%.1f us  p99=%.1f us  max=%.1f us  (speedup=%.2fx cold p99)\n",
			baseStats.Samples, baseStats.P50US, baseStats.P95US, baseStats.P99US, baseStats.MaxUS, rep.LeopardP99Speedup)
		return exitOK
	default:
		_, _ = fmt.Fprintf(stderr, "unsupported format %q\n", *format)
		return exitUsage
	}
}

// generateEnterpriseGraph builds a deterministic enterprise org graph containing
// exactly targetTuples unique tuples:
//   - 5-level nested team/group DAG (fan-in/fan-out org -> division -> dept -> squad -> sub-team)
//   - 3-level folder hierarchy
//   - Documents inheriting view/edit through parent folders, nested groups, owners, and blocked exclusions
func generateEnterpriseGraph(targetTuples int) ([]tuple.Tuple, int, int) {
	tuples := make([]tuple.Tuple, 0, targetTuples)
	add := func(objType, objID, rel, sType, sID, sRel string) {
		if len(tuples) >= targetTuples {
			return
		}
		tuples = append(tuples, tuple.Tuple{
			Object:   tuple.ObjectRef{Type: objType, ID: objID},
			Relation: rel,
			Subject:  tuple.SubjectRef{Type: sType, ID: sID, Relation: sRel},
		})
	}

	// Scale entities smoothly for both smoke tests (1,000 tuples) and full 1,000,000-tuple benchmark.
	numUsers := max(50, min(10000, targetTuples/100))
	// 5-level nested group hierarchy: L4 (leaf teams) -> L3 -> L2 -> L1 -> L0 (top-level org groups).
	// Each group in level k has 2-3 sub-groups from level k+1, so naive unindexed recursive walks
	// traverse a fanout DAG of depth 5 while Leopard collapses it to 1 bitmap lookup.
	l0 := max(4, min(20, targetTuples/50000))
	l1 := l0 * 3
	l2 := l1 * 3
	l3 := l2 * 3
	l4 := l3 * 3

	for i := 0; i < l1; i++ {
		p := i % l0
		add("group", fmt.Sprintf("l0_%d", p), "member", "group", fmt.Sprintf("l1_%d", i), "member")
	}
	for i := 0; i < l2; i++ {
		p1 := i % l1
		p2 := (i + 1) % l1
		add("group", fmt.Sprintf("l1_%d", p1), "member", "group", fmt.Sprintf("l2_%d", i), "member")
		if p2 != p1 {
			add("group", fmt.Sprintf("l1_%d", p2), "member", "group", fmt.Sprintf("l2_%d", i), "member")
		}
	}
	for i := 0; i < l3; i++ {
		p1 := i % l2
		p2 := (i + 1) % l2
		add("group", fmt.Sprintf("l2_%d", p1), "member", "group", fmt.Sprintf("l3_%d", i), "member")
		if p2 != p1 {
			add("group", fmt.Sprintf("l2_%d", p2), "member", "group", fmt.Sprintf("l3_%d", i), "member")
		}
	}
	for i := 0; i < l4; i++ {
		p := i % l3
		add("group", fmt.Sprintf("l3_%d", p), "member", "group", fmt.Sprintf("l4_%d", i), "member")
	}

	// Assign every user to 2 leaf teams (L4).
	for u := 0; u < numUsers; u++ {
		g1 := u % l4
		g2 := (u*7 + 3) % l4
		add("group", fmt.Sprintf("l4_%d", g1), "member", "user", fmt.Sprintf("u%d", u), "")
		if g2 != g1 {
			add("group", fmt.Sprintf("l4_%d", g2), "member", "user", fmt.Sprintf("u%d", u), "")
		}
	}

	// 3-level folder hierarchy: root -> dept -> team.
	numRootF := max(4, min(100, targetTuples/10000))
	numDeptF := numRootF * 5
	numTeamF := numDeptF * 4
	for i := 0; i < numRootF; i++ {
		add("folder", fmt.Sprintf("rf_%d", i), "viewer", "group", fmt.Sprintf("l0_%d", i%l0), "member")
	}
	for i := 0; i < numDeptF; i++ {
		add("folder", fmt.Sprintf("df_%d", i), "parent", "folder", fmt.Sprintf("rf_%d", i%numRootF), "")
		add("folder", fmt.Sprintf("df_%d", i), "viewer", "group", fmt.Sprintf("l1_%d", i%l1), "member")
	}
	for i := 0; i < numTeamF; i++ {
		add("folder", fmt.Sprintf("tf_%d", i), "parent", "folder", fmt.Sprintf("df_%d", i%numDeptF), "")
		add("folder", fmt.Sprintf("tf_%d", i), "viewer", "group", fmt.Sprintf("l2_%d", i%l2), "member")
	}

	// Remaining budget fills documents (4 tuples/doc: parent, owner, viewer group, plus occasional editor/blocked).
	rem := targetTuples - len(tuples)
	numDocs := max(10, rem/4)
	for d := 0; d < numDocs && len(tuples) < targetTuples; d++ {
		docID := fmt.Sprintf("d%d", d)
		add("document", docID, "parent", "folder", fmt.Sprintf("tf_%d", d%numTeamF), "")
		add("document", docID, "owner", "user", fmt.Sprintf("u%d", d%numUsers), "")
		add("document", docID, "viewer", "group", fmt.Sprintf("l0_%d", d%l0), "member")
		if d%5 == 0 {
			add("document", docID, "blocked", "user", fmt.Sprintf("u%d", (d+1)%numUsers), "")
		} else {
			add("document", docID, "editor", "group", fmt.Sprintf("l1_%d", d%l1), "member")
		}
	}
	// Top off any remainder tuples deterministically on extra documents so len == targetTuples exactly.
	extra := numDocs
	for len(tuples) < targetTuples {
		add("document", fmt.Sprintf("d%d", extra), "owner", "user", fmt.Sprintf("u%d", extra%numUsers), "")
		extra++
	}
	return tuples, numUsers, extra
}

func buildBenchRequests(n, numUsers, numDocs int, zipfHot bool, seed uint64) []engine.CheckRequest {
	rng := rand.New(rand.NewPCG(seed, 85)) // #nosec G404 -- deterministic benchmark workload PRNG
	reqs := make([]engine.CheckRequest, n)
	hotDocs := max(1, min(100, numDocs/20))
	hotUsers := max(1, min(50, numUsers/10))
	for i := 0; i < n; i++ {
		var d, u int
		if zipfHot && rng.IntN(100) < 80 {
			d = rng.IntN(hotDocs)
			u = rng.IntN(hotUsers)
		} else {
			d = rng.IntN(numDocs)
			u = rng.IntN(numUsers)
		}
		reqs[i] = engine.CheckRequest{
			Object:   tuple.ObjectRef{Type: "document", ID: fmt.Sprintf("d%d", d)},
			Relation: "view",
			Subject:  tuple.SubjectRef{Type: "user", ID: fmt.Sprintf("u%d", u)},
		}
	}
	return reqs
}

func measureChecks(ctx context.Context, eng *engine.Engine, reqs []engine.CheckRequest) (latencyStats, error) {
	latUS := make([]float64, len(reqs))
	allowed := 0
	denied := 0
	var sum float64
	for i, req := range reqs {
		t0 := time.Now()
		resp, err := eng.Check(ctx, req)
		elapsedUS := float64(time.Since(t0).Nanoseconds()) / 1000.0
		if err != nil {
			return latencyStats{}, err
		}
		latUS[i] = elapsedUS
		sum += elapsedUS
		if resp.Allowed {
			allowed++
		} else {
			denied++
		}
	}
	sort.Float64s(latUS)
	pct := func(p float64) float64 {
		if len(latUS) == 0 {
			return 0
		}
		idx := int(float64(len(latUS)-1) * p)
		return latUS[idx]
	}
	return latencyStats{
		Samples: len(latUS),
		Allowed: allowed,
		Denied:  denied,
		P50US:   pct(0.50),
		P95US:   pct(0.95),
		P99US:   pct(0.99),
		MeanUS:  sum / float64(max(1, len(latUS))),
		MaxUS:   latUS[len(latUS)-1],
	}, nil
}

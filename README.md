# rebac-diff-engine

Embeddable Google Zanzibar-style relationship-based access control (ReBAC) engine in pure Go (`SQLite WAL` and `PostgreSQL`) paired with a Leopard-style Roaring Bitmap transitive group index, bounded-depth graph cache, and a CI symbolic schema-change diffing and policy-shadowing verifier.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/architecture-plate-dark.svg">
  <img alt="rebac-diff-engine architecture: runtime SQLite/PostgreSQL Leopard check plane and symbolic CDCL SAT schema verification plane" src="assets/architecture-plate.svg" width="100%">
</picture>

## Why This Exists

B2B applications rapidly outgrow flat `admin` / `member` roles once shared folders, nested teams, inherited document permissions, and explicit block lists appear. Teams face two recurring gaps:

1. **Operational weight of external authorization clusters.** Deploying dedicated SpiceDB or OpenFGA clusters adds network hops and cluster lifecycle overhead when an in-process Go library over SQLite or an existing PostgreSQL database suffices.
2. **Silent privilege leaks during schema migrations.** Unit tests only check tuples an engineer remembered to write. Subtle schema edits quietly widen access across the complement of those tests:
   - **Dropped exclusions:** removing `- blocked` from `document#view` re-exposes documents to suspended users.
   - **Inherited wildcard leaks:** adding `user:*` to `folder#viewer` exposes every child `document#view` via `parent->view`.
   - **Multi-parent existential arrow non-distributivity:** rewriting `parent->(viewer & editor)` into `(parent->viewer) & (parent->editor)` lets a user who is `viewer` on `folder_0` and `editor` on `folder_1` escalate on a multi-parented document.
   - **Transitive helper widening:** adding `org->guest` to `folder#view` widens `document#download` two hops away without modifying `type document`.
   - **Shadowed exclusions:** writing `view = editor | (editor - blocked)` makes `- blocked` completely ineffective because `editor` subsumes the entire right branch.

`rebac-diff-engine` combines an embeddable Go authorization runtime with a zero-external-solver symbolic verifier that proves schema edits equivalent (or synthesizes minimal concrete counterexamples verified by `Engine.Check()`).

## Measured CPU Performance & Trophy Verification

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/benchmark-diff-plate-dark.svg">
  <img alt="Measured 1,000,000-tuple Check() latency under 400 us p99 and 8 verified symbolic security trophies" src="assets/benchmark-diff-plate.svg" width="100%">
</picture>

Measured from a single unpinned sequential run on an 8-core x86_64 Linux host (Go 1.27.5, temporary `/tmp` SQLite WAL storage, non-idle host load, GPU: not measured) over a `90.6 MiB` SQLite WAL `WITHOUT ROWID` database (`1,000,000` tuples, `2,420` 5-level nested groups, `10,000` users, disjoint warmup seed, matched `n = 10,000` across all three check regimes):

| Workload / Verification | Samples (`n`) | p50 | p95 | p99 | Notes |
|---|---:|---:|---:|---:|---|
| `Check()` — Mixed Enterprise (Leopard + Bounded Cache) | `10,000` | `9.5 µs` | `82.0 µs` | **`107.4 µs`** | `3.7x` under `< 400 µs` target (disjoint warmup seed) |
| `Check()` — 100% Cold Check Cache (SQLite WAL + Leopard) | `10,000` | `39.4 µs` | `67.9 µs` | **`81.4 µs`** | `4.9x` under target; zero check-cache hits |
| `Check()` — Unindexed Baseline (No Leopard, No Cache) | `10,000` | `5,854.0 µs` | `10,853.9 µs` | `18,419.6 µs` | **`226.3x`** cold p99 speedup from Leopard |
| Symbolic Schema Diff (`examples/enterprise_org.rebac`) | `21` | `11.47 ms` | **`12.64 ms`** | — | Pure-Go CDCL SAT + concrete oracle verification |
| Policy-Shadowing Audit (`examples/enterprise_org.rebac`) | `21` | `5.68 ms` | **`6.87 ms`** | — | Universal across all subject types (`0` findings on clean schema) |
| All 8 Security Trophy Regressions (`testdata/trophies/`) | `8/8` | `0.04–0.46 ms` | — | — | `100%` detected with minimal verified witnesses |

- **Bulk load (`1,000,000` tuples into SQLite WAL):** `5.36 s` (`~186k tuples/s`).
- **Leopard Roaring Bitmap cold index build (`2,420` group usersets, `10,000` members):** `87.1 ms`.

### Benchmark Methodology & Conditions

- **Schema distinction:** Rows 1–3 (`rebac-diff bench`) evaluate the embedded 4-type `benchSchemaDSL` (`user`, `group`, `folder`, `document`) in `cmd/rebac-diff/bench_cmd.go`. Rows 4–5 evaluate `examples/enterprise_org.rebac` (which adds `organization` and `document#approve`) under default solver bounds (`--instances 2 --depth 4`). Row 6 evaluates the 8 schemas and pairs in `testdata/trophies/`.
- **Synthetic 1M-tuple graph (`generateEnterpriseGraph`):** Exactly `1,000,000` unique tuples bulk-loaded in `100,000`-tuple chunks into a temporary `/tmp` SQLite WAL `WITHOUT ROWID` database: `10,000` users (each assigned to 2 `L4` leaf groups), `2,420` 5-level nested groups (`L0=20`, `L1=60`, `L2=180`, `L3=540`, `L4=1,620` with fan-in 2 at `L2`/`L3`), `2,600` 3-level folders (`100` root, `500` dept, `2,000` team), and `~243,397` documents (`4` tuples/doc: `parent`, `owner`, `viewer` group, plus `blocked` on every 5th doc or `editor` group otherwise).
- **Check regimes, seeds, and percentiles:** Three sequential single-goroutine regimes timed per `Engine.Check()` call (`time.Since` in µs) using nearest-rank percentiles (`idx = int(float64(n-1) * p)`): **Mixed** (`CacheCapacity: 65536`, Leopard enabled, `2,000`-check warmup `PCG(9009, 85)` + `10,000` measured checks `PCG(1001, 85)` with `80%` hot working set over `100` docs × `50` users and `20%` uniform tail), **Cold** (`DisableCache: true`, Leopard enabled, `10,000` uniform checks `PCG(2002, 85)`), and **Baseline** (`DisableCache: true`, `DisableLeopard: true`, identical `10,000` uniform requests). Mixed p99 (`107.4 µs`) is higher than Cold p99 (`81.4 µs`) because the `20%` cold tail pays LRU shard lock and cache-insertion overhead on top of a cache miss, while p50 drops `4.1x` (`39.4 µs` to `9.5 µs`).
- **Measurement conditions:** Numbers come from a single unpinned sequential run under non-idle host load rather than idle multi-trial confidence intervals; absolute latency varies with CPU, storage, and background load.

Reproduce all six table rows directly:

```bash
go build -trimpath -ldflags="-s -w" -o ./rebac-diff ./cmd/rebac-diff

# Rows 1-3 + BulkLoad + Leopard cold build (benchSchemaDSL, 1M tuples, n=10,000 per regime)
./rebac-diff bench --tuples 1000000 --checks 10000 --format json

# Row 4: Symbolic Schema Diff on examples/enterprise_org.rebac (n=21, default --instances 2 --depth 4; read .symbolic.duration_ms)
for i in $(seq 1 21); do
  ./rebac-diff diff --old examples/enterprise_org.rebac --new examples/enterprise_org.rebac --format json
done

# Row 5: Policy-Shadowing Audit on examples/enterprise_org.rebac (n=21, default --instances 2 --depth 4; read .duration_ms)
for i in $(seq 1 21); do
  ./rebac-diff shadow --schema examples/enterprise_org.rebac --format json
done

# Row 6: All 8 Security Trophy Regressions (6 diff trophies + 2 shadow trophies; exit 1 expected when findings are detected)
for dir in \
  testdata/trophies/01_dropped_exclusion \
  testdata/trophies/02_wildcard_public_leak \
  testdata/trophies/03_multi_parent_arrow \
  testdata/trophies/04_transitive_helper_widening \
  testdata/trophies/05_dual_control_union \
  testdata/trophies/08_narrowing_org_admin; do
  ./rebac-diff diff --old "${dir}/old.rebac" --new "${dir}/new.rebac" --fail-on any --format json || true
done
for schema in \
  testdata/trophies/06_shadowed_exclusion/schema.rebac \
  testdata/trophies/07_disjoint_dead_exclusion/schema.rebac; do
  ./rebac-diff shadow --schema "${schema}" --format json || true
done
```

## Architecture & Formal Guarantees

### Runtime Authorization Engine (`pkg/schema`, `pkg/tuple`, `pkg/store`, `pkg/leopard`, `pkg/engine`)
- **Userset Rewrites & Stratification:** Recursive-descent parser and JSON IR codec for `union` (`|`), `intersection` (`&`), `exclusion` (`-`), `tupleToUserset` (`->`), typed usersets (`group#member`), and typed wildcards (`user:*`). Full cross-type Tarjan SCC stratification rejects negative dependency cycles (`p = a - p`, including cross-type cycles via usersets and arrows) and rejects wildcard or userset arrow tuplesets fail-closed.
- **Canonical Tuples & Chain Shorthand:** Strict injective validation for canonical `object#relation@subject` tuples plus subject-first chain parsing (`user:alice#member@group:eng#viewer@doc:1` expands into `[group:eng#member@user:alice, doc:1#viewer@group:eng#member]`).
- **Gap-Free Zookie Snapshots (SQLite & PostgreSQL):** Both pure-Go SQLite (`modernc.org/sqlite`, WAL mode, `WITHOUT ROWID` clustered primary key, pre-prepared pooled read workers) and PostgreSQL (`pgx/v5`, `REPEATABLE READ READ ONLY`, binary `COPY` bulk loader) maintain a gap-free single-row revision counter (`rebac_meta`), pinned `ReadTx` snapshots, and no-op mutation guards.
- **Leopard Roaring Bitmap Index:** Zero-dependency pure-Go Roaring Bitmap (`Array`, `Bitmap`, and `Run` containers with zero-allocation `Intersects()` across all 9 container pairs). Strictly scoped to monotone userset-referenced group subgraphs, maintained in a 16-revision immutable RCU snapshot ring keyed by exact `Revision`, with safe in-memory adjacency recomputation on deletes.
- **Tarjan Cycle-Depth Cache Soundness & Fail-Closed Bounds:** 32-shard bounded LRU cache keyed by `(rev, obj, rel, subj)`, top-level-only `singleflight` deduplication, Tarjan `minCycleDepth` propagation preventing cycle-tainted cache poisoning, per-request `ReadObjectTuples` memoization (at most 1 SQL query per object), and fail-closed `ErrMaxDepthExceeded` propagation across every rewrite node including exclusion right-hand sides.

### Symbolic Schema-Diff & Policy-Shadowing Verifier (`pkg/diff`)
- **Pure-Go CDCL SAT Solver:** Self-contained 2-watched-literal solver with 1-UIP conflict learning, VSIDS activity, Luby restarts, deterministic ordering, and fail-closed `StatusUnknown` budget handling (`exit 3`).
- **Stratified SCC Fixed-Point Encoding:** Encodes shared tuple variables over the union of `S_old` and `S_new` using `K >= 2` symbolic instances per type (auto-bumped when `>= 3` arrow/userset terms interact under `&`/`-`), exact 1-step evaluation for acyclic SCCs, and `D`-step Kleene fixed-point unrolling for cyclic SCCs. Explicitly labels proofs `exact` vs `bounded(K, D)`.
- **Mandatory Concrete Soundness Gate:** Every `SAT` model is materialized into a concrete tuple graph and checked **raw and unminimized** through the real concrete `Engine.Check()` on both schemas before greedy 1-minimal tuple reduction. Any mismatch halts with `ErrSoundnessViolation` (`exit 3`).
- **Universal Policy-Shadowing Audit:** Verifies `UNSAT` across every candidate subject type before emitting `SHADOWED_UNION_BRANCH`, `DEAD_EXCLUSION`, `SHADOWED_EXCLUSION` (contextual), `TOTAL_EXCLUSION_ANNIHILATION`, `EMPTY_INTERSECTION`, `REDUNDANT_INTERSECTION`, `UNREACHABLE_PERMISSION`, or `DEAD_ARROW`.
- **Tier-2 Live-Store Corpus Diff:** Skips Tier-1 equivalent permissions, pins a single `ReadTx` snapshot, and computes budgeted real-world `GAINED` / `LOST` impact counts against live SQLite or PostgreSQL databases.

## Quickstart

### CLI (`rebac-diff`)

```bash
go build -trimpath -ldflags="-s -w" -o ./rebac-diff ./cmd/rebac-diff

# 1. Prove schema edits don't widen privileges (text, json, or SARIF 2.1.0)
./rebac-diff diff \
  --old testdata/trophies/03_multi_parent_arrow/old.rebac \
  --new testdata/trophies/03_multi_parent_arrow/new.rebac \
  --format sarif

# 2. Audit a single schema for shadowed exclusions and dead rules
./rebac-diff shadow \
  --schema testdata/trophies/06_shadowed_exclusion/schema.rebac \
  --format text

# 3. Load tuples into SQLite (supports canonical tuples & chain shorthand) and run Check / Explain / Expand
./rebac-diff load --store ./app.db --file ./tuples.txt
./rebac-diff check   --schema examples/enterprise_org.rebac --store ./app.db --object document:spec_1 --relation view --subject user:alice
./rebac-diff explain --schema examples/enterprise_org.rebac --store ./app.db --object document:spec_1 --relation view --subject user:alice
./rebac-diff expand  --schema examples/enterprise_org.rebac --store ./app.db --object document:spec_1 --relation view
```

Exit codes: `0` Allowed / Equivalent / Clean; `1` Denied / Widening or policy findings detected; `2` Usage, parse, schema, or store error; `3` Soundness violation or solver budget exhausted.

### Embed in Go

```go
s, err := schema.Parse(dsl)
st, err := sqlite.Open("./authz.db")
defer st.Close()

eng := engine.New(s, st, engine.Config{})
resp, err := eng.Check(ctx, engine.CheckRequest{
    Object:   tuple.ObjectRef{Type: "document", ID: "spec_1"},
    Relation: "view",
    Subject:  tuple.SubjectRef{Type: "user", ID: "alice"},
})

report, err := diff.CompareSchemas(ctx, oldSchema, newSchema, diff.Options{})
```

## Local Verification & Security Checks

All verification runs locally with pinned toolchains (`Go 1.26.12` MSRV and `Go 1.27.5` stable):

```bash
# Format, vet, golangci-lint, race-detector tests, and builds on MSRV + stable
./scripts/verify.sh

# Module checksum verification, gitleaks (working tree + git history), and govulncheck
./scripts/security.sh

# Optional live PostgreSQL parity suite (store + engine)
REBAC_TEST_POSTGRES_DSN="postgres://user:pass@127.0.0.1:5432/rebac?sslmode=disable" \
  go test -race -count=1 ./pkg/store/postgres ./pkg/engine

# Verify SVG plates (strict XML, embedded WOFF2 fonts, >= 8% text headroom, 0px overflow)
node scripts/verify_plates.mjs

# Strict offline execution against pre-seeded toolchains and module cache
GOPROXY=off GOSUMDB=off REBAC_OFFLINE=1 \
  REBAC_TOOLCHAIN_DIR="/path/to/toolchain" \
  GOMODCACHE="/path/to/gomodcache" \
  ./scripts/verify.sh

# Offline security checks require a local Go vulnerability database mirror via GOVULNCHECK_DB
GOPROXY=off GOSUMDB=off REBAC_OFFLINE=1 \
  REBAC_TOOLCHAIN_DIR="/path/to/toolchain" \
  GOMODCACHE="/path/to/gomodcache" \
  GOVULNCHECK_DB="file:///path/to/vuln-db" \
  ./scripts/security.sh
```

## License

MIT (`LICENSE`). Third-party notices for bundled SIL Open Font License 1.1 fonts (`assets/fonts/LICENSE-*.txt`) and Go module dependencies are documented in `THIRD_PARTY_NOTICES.md`.

#!/usr/bin/env python3
"""Generate light and dark SVG plates for rebac-diff-engine with embedded WOFF2 fonts."""
from __future__ import annotations

import base64
from pathlib import Path
from xml.sax.saxutils import escape

ROOT = Path(__file__).resolve().parent.parent
FONTS = ROOT / "assets" / "fonts"
ASSETS = ROOT / "assets"

THEMES = {
    "light": {
        "suffix": "",
        "bg": "#EDEBE6",
        "card": "#F5F3EE",
        "card_alt": "#E7E4DC",
        "ink": "#1B1B22",
        "muted": "#52525E",
        "accent": "#1F3FA8",
        "accent_soft": "#DDE4F6",
        "alert": "#D8432A",
        "alert_soft": "#F7DFDA",
        "ok": "#1F3FA8",
        "border": "#1B1B22",
        "border_op": "0.22",
        "grid_op": "0.10",
    },
    "dark": {
        "suffix": "-dark",
        "bg": "#0A1834",
        "card": "#102348",
        "card_alt": "#142B56",
        "ink": "#E9E6DD",
        "muted": "#A9B4C9",
        "accent": "#7DA3FF",
        "accent_soft": "#193469",
        "alert": "#EE5C40",
        "alert_soft": "#3D1F28",
        "ok": "#7DA3FF",
        "border": "#E9E6DD",
        "border_op": "0.22",
        "grid_op": "0.12",
    },
}


def b64(path: Path) -> str:
    return base64.b64encode(path.read_bytes()).decode("ascii")


def plate_metadata() -> str:
    notice = (
        "Embedded WOFF2 Font Notices (License: SIL Open Font License 1.1)\n"
        "- Inter Tight: Copyright 2022 The Inter Project Authors (assets/fonts/LICENSE-inter-tight.txt)\n"
        "- Instrument Serif: Copyright 2022 The Instrument Serif Project Authors (assets/fonts/LICENSE-instrument-serif.txt)\n"
        "- Plate Mono (280-glyph Latin-subset monospace derivative): Copyright 2017 IBM Corp. All rights reserved. (assets/fonts/LICENSE-plate-mono.txt)\n"
        "Full third-party notices and verbatim license texts: THIRD_PARTY_NOTICES.md and assets/fonts/LICENSE-*.txt."
    )
    return f"  <metadata>\n{escape(notice)}\n  </metadata>"


def font_css(theme: dict[str, str]) -> str:
    it400 = b64(FONTS / "inter-tight-latin-400-normal.woff2")
    it600 = b64(FONTS / "inter-tight-latin-600-normal.woff2")
    mono400 = b64(FONTS / "plate-mono-latin-400-normal.woff2")
    mono600 = b64(FONTS / "plate-mono-latin-600-normal.woff2")
    serif400 = b64(FONTS / "instrument-serif-latin-400-normal.woff2")
    return f"""
      @font-face {{
        font-family: "Inter Tight";
        font-style: normal;
        font-weight: 400;
        src: url("data:font/woff2;base64,{it400}") format("woff2");
      }}
      @font-face {{
        font-family: "Inter Tight";
        font-style: normal;
        font-weight: 600;
        src: url("data:font/woff2;base64,{it600}") format("woff2");
      }}
      @font-face {{
        font-family: "Plate Mono";
        font-style: normal;
        font-weight: 400;
        src: url("data:font/woff2;base64,{mono400}") format("woff2");
      }}
      @font-face {{
        font-family: "Plate Mono";
        font-style: normal;
        font-weight: 600;
        src: url("data:font/woff2;base64,{mono600}") format("woff2");
      }}
      @font-face {{
        font-family: "Instrument Serif";
        font-style: normal;
        font-weight: 400;
        src: url("data:font/woff2;base64,{serif400}") format("woff2");
      }}
      .serif {{ font-family: "Instrument Serif", Georgia, serif; }}
      .sans {{ font-family: "Inter Tight", sans-serif; }}
      .mono {{ font-family: "Plate Mono", monospace; font-variant-numeric: tabular-nums; }}
      .ink {{ fill: {theme['ink']}; }}
      .muted {{ fill: {theme['muted']}; }}
      .accent {{ fill: {theme['accent']}; }}
      .alert {{ fill: {theme['alert']}; }}
    """


def build_architecture_plate(theme_name: str, t: dict[str, str]) -> str:
    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1120 620" width="1120" height="620" role="img" aria-labelledby="arch-title arch-desc">
  <title id="arch-title">rebac-diff-engine Architecture and Verification Boundary ({theme_name})</title>
  <desc id="arch-desc">Two-plane Zanzibar authorization architecture: runtime plane with SQLite WAL or PostgreSQL Zookie snapshots, Leopard Roaring Bitmap transitive group index, and Tarjan cycle-sound bounded check cache; verification plane with stratified SCC SAT schema diffing, policy-shadowing verifier, and mandatory concrete Engine.Check soundness oracle.</desc>
{plate_metadata()}
  <defs>
    <style>{font_css(t)}</style>
    <marker id="arr" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="6.5" markerHeight="6.5" orient="auto-start-reverse">
      <path d="M 1 1.5 L 8.5 5 L 1 8.5 z" fill="{t['ink']}"/>
    </marker>
    <marker id="arr-acc" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="6.5" markerHeight="6.5" orient="auto-start-reverse">
      <path d="M 1 1.5 L 8.5 5 L 1 8.5 z" fill="{t['accent']}"/>
    </marker>
    <marker id="arr-al" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="6.5" markerHeight="6.5" orient="auto-start-reverse">
      <path d="M 1 1.5 L 8.5 5 L 1 8.5 z" fill="{t['alert']}"/>
    </marker>
  </defs>

  <!-- Ground & Outer Technical Rule -->
  <rect width="1120" height="620" fill="{t['bg']}"/>
  <rect x="16" y="16" width="1088" height="588" fill="none" stroke="{t['border']}" stroke-opacity="{t['border_op']}" stroke-width="1"/>

  <!-- Header -->
  <text x="36" y="48" class="serif ink" font-size="25" data-box-width="760">rebac-diff-engine · Zanzibar Engine &amp; Symbolic Schema-Diff Verifier</text>
  <text x="1084" y="46" text-anchor="end" class="mono muted" font-size="11" data-box-width="290">v0.1.0 · GO 1.26+ · SQLITE / POSTGRES</text>
  <line x1="36" y1="60" x2="1084" y2="60" stroke="{t['border']}" stroke-opacity="{t['border_op']}" stroke-width="1"/>

  <!-- Plane 01: Runtime Check Plane -->
  <text x="36" y="84" class="mono accent" font-size="11" font-weight="600" letter-spacing="0.7" data-box-width="1048">01 / RUNTIME AUTHORIZATION PLANE (SNAPSHOT-CONSISTENT CHECK / EXPAND / EXPLAIN)</text>

  <!-- Box 1: Schema & Tuple Frontends -->
  <rect x="36" y="98" width="210" height="170" rx="4" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.30" stroke-width="1.1"/>
  <text x="50" y="120" class="mono accent" font-size="10" font-weight="600" data-box-width="182">SCHEMA &amp; TUPLES</text>
  <text x="50" y="142" class="sans ink" font-size="14" font-weight="600" data-box-width="182">DSL Parser &amp; Validator</text>
  <text x="50" y="164" class="mono muted" font-size="10.5" data-box-width="182">· |  &amp;  -  -&gt; rewrites</text>
  <text x="50" y="182" class="mono muted" font-size="10.5" data-box-width="182">· Tarjan stratification</text>
  <text x="50" y="200" class="mono muted" font-size="10.5" data-box-width="182">· Typed wildcards (u:*)</text>
  <text x="50" y="218" class="mono muted" font-size="10.5" data-box-width="182">· Chain shorthand parser</text>
  <text x="50" y="248" class="mono alert" font-size="9.5" data-box-width="182">Neg cycles / arrows: exit 2</text>

  <line x1="246" y1="183" x2="278" y2="183" stroke="{t['ink']}" stroke-width="1.2" marker-end="url(#arr)"/>

  <!-- Box 2: Durable Stores -->
  <rect x="284" y="98" width="232" height="170" rx="4" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.30" stroke-width="1.1"/>
  <text x="298" y="120" class="mono accent" font-size="10" font-weight="600" data-box-width="204">DURABLE TUPLE STORES</text>
  <text x="298" y="142" class="sans ink" font-size="14" font-weight="600" data-box-width="204">SQLite WAL &amp; PostgreSQL</text>
  <text x="298" y="164" class="mono muted" font-size="10.5" data-box-width="204">· WITHOUT ROWID PK index</text>
  <text x="298" y="182" class="mono muted" font-size="10.5" data-box-width="204">· pgx/v5 COPY bulk loader</text>
  <text x="298" y="200" class="mono muted" font-size="10.5" data-box-width="204">· Gap-free Zookie rev</text>
  <text x="298" y="218" class="mono muted" font-size="10.5" data-box-width="204">· Pinned ReadTx snapshots</text>
  <text x="298" y="248" class="mono accent" font-size="10" data-box-width="204">0 SQLITE_BUSY · 0 New Enemy</text>

  <line x1="516" y1="183" x2="548" y2="183" stroke="{t['ink']}" stroke-width="1.2" marker-end="url(#arr)"/>

  <!-- Box 3: Leopard Roaring Bitmap Index -->
  <rect x="554" y="98" width="248" height="170" rx="4" fill="{t['card']}" stroke="{t['accent']}" stroke-opacity="0.55" stroke-width="1.3"/>
  <text x="568" y="120" class="mono accent" font-size="10" font-weight="600" data-box-width="220">LEOPARD TRANSITIVE INDEX</text>
  <text x="568" y="142" class="sans ink" font-size="14" font-weight="600" data-box-width="220">Roaring Bitmap M2G / G2G</text>
  <text x="568" y="164" class="mono muted" font-size="10.5" data-box-width="220">· Array / Bitmap / Run chunks</text>
  <text x="568" y="182" class="mono muted" font-size="10.5" data-box-width="220">· 0-alloc Intersects() loop</text>
  <text x="568" y="200" class="mono muted" font-size="10.5" data-box-width="220">· Monotone userset cone only</text>
  <text x="568" y="218" class="mono muted" font-size="10.5" data-box-width="220">· 16-rev immutable RCU ring</text>
  <text x="568" y="248" class="mono accent" font-size="10" data-box-width="220">5-hop group DAG -&gt; O(1) bit</text>

  <line x1="802" y1="183" x2="834" y2="183" stroke="{t['accent']}" stroke-width="1.3" marker-end="url(#arr-acc)"/>

  <!-- Box 4: Evaluator & Cache -->
  <rect x="840" y="98" width="244" height="170" rx="4" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.30" stroke-width="1.1"/>
  <text x="854" y="120" class="mono accent" font-size="10" font-weight="600" data-box-width="216">BOUNDED GRAPH EVALUATOR</text>
  <text x="854" y="142" class="sans ink" font-size="14" font-weight="600" data-box-width="216">Cached Check &amp; Explain</text>
  <text x="854" y="164" class="mono muted" font-size="10.5" data-box-width="216">· 32-shard LRU (rev keyed)</text>
  <text x="854" y="182" class="mono muted" font-size="10.5" data-box-width="216">· Top-level singleflight</text>
  <text x="854" y="200" class="mono muted" font-size="10.5" data-box-width="216">· Tarjan minCycleDepth guard</text>
  <text x="854" y="218" class="mono muted" font-size="10.5" data-box-width="216">· 1 SQL query / object memo</text>
  <text x="854" y="248" class="mono alert" font-size="10" data-box-width="216">MaxDepth overflow: fail closed</text>

  <!-- Trust Boundary Dashed Rule -->
  <line x1="36" y1="298" x2="1084" y2="298" stroke="{t['border']}" stroke-opacity="0.35" stroke-width="1" stroke-dasharray="5 4"/>
  <rect x="400" y="287" width="320" height="22" rx="3" fill="{t['bg']}"/>
  <text x="560" y="302" text-anchor="middle" class="mono muted" font-size="10" font-weight="600" data-box-width="300">CI SCHEMA-MIGRATION VERIFICATION BOUNDARY</text>

  <!-- Plane 02: Symbolic Verification Plane -->
  <text x="36" y="334" class="mono alert" font-size="11" font-weight="600" letter-spacing="0.7" data-box-width="640">02 / SYMBOLIC SCHEMA-DIFF &amp; POLICY-SHADOWING PLANE (PURE-GO CDCL SAT + ORACLE)</text>

  <!-- Box 5: Stratified Encoder -->
  <rect x="36" y="348" width="240" height="190" rx="4" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.30" stroke-width="1.1"/>
  <text x="50" y="370" class="mono accent" font-size="10" font-weight="600" data-box-width="212">BOUNDED RELATIONAL MODEL</text>
  <text x="50" y="392" class="sans ink" font-size="14" font-weight="600" data-box-width="212">SCC Fixed-Point Encoder</text>
  <text x="50" y="414" class="mono muted" font-size="10.5" data-box-width="212">· Shared tuple vars (S0 U S1)</text>
  <text x="50" y="432" class="mono muted" font-size="10.5" data-box-width="212">· K &gt;= 2 instances per type</text>
  <text x="50" y="450" class="mono muted" font-size="10.5" data-box-width="212">· Exact acyclic, D-step cyclic</text>
  <text x="50" y="468" class="mono muted" font-size="10.5" data-box-width="212">· Multi-parent arrow semantics</text>
  <text x="50" y="486" class="mono muted" font-size="10.5" data-box-width="212">· Universal forall S_u shadow</text>
  <text x="50" y="518" class="mono accent" font-size="10" data-box-width="212">Exact vs Bounded(K, D) tagged</text>

  <line x1="276" y1="443" x2="308" y2="443" stroke="{t['ink']}" stroke-width="1.2" marker-end="url(#arr)"/>

  <!-- Box 6: Pure-Go CDCL SAT Solver -->
  <rect x="314" y="348" width="234" height="190" rx="4" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.30" stroke-width="1.1"/>
  <text x="328" y="370" class="mono accent" font-size="10" font-weight="600" data-box-width="206">ZERO-EXTERNAL-SOLVER SAT</text>
  <text x="328" y="392" class="sans ink" font-size="14" font-weight="600" data-box-width="206">Pure-Go CDCL Engine</text>
  <text x="328" y="414" class="mono muted" font-size="10.5" data-box-width="206">· 2-watched literal BCP</text>
  <text x="328" y="432" class="mono muted" font-size="10.5" data-box-width="206">· 1-UIP conflict learning</text>
  <text x="328" y="450" class="mono muted" font-size="10.5" data-box-width="206">· VSIDS + Luby restarts</text>
  <text x="328" y="468" class="mono muted" font-size="10.5" data-box-width="206">· Warm assumption queries</text>
  <text x="328" y="486" class="mono muted" font-size="10.5" data-box-width="206">· 11.5 ms p50 enterprise diff</text>
  <text x="328" y="518" class="mono alert" font-size="10" data-box-width="206">Budget UNKNOWN -&gt; exit 3</text>

  <line x1="548" y1="443" x2="580" y2="443" stroke="{t['alert']}" stroke-width="1.3" marker-end="url(#arr-al)"/>

  <!-- Box 7: Mandatory Concrete Soundness Gate -->
  <rect x="586" y="348" width="246" height="190" rx="4" fill="{t['alert_soft']}" stroke="{t['alert']}" stroke-opacity="0.70" stroke-width="1.3"/>
  <text x="600" y="370" class="mono alert" font-size="10" font-weight="600" data-box-width="218">MANDATORY SOUNDNESS GATE</text>
  <text x="600" y="392" class="sans ink" font-size="14" font-weight="600" data-box-width="218">Concrete Engine Oracle</text>
  <text x="600" y="414" class="mono ink" font-size="10.5" data-box-width="218">1. Materialize raw SAT model</text>
  <text x="600" y="432" class="mono ink" font-size="10.5" data-box-width="218">2. Check(S0) vs Check(S1)</text>
  <text x="600" y="450" class="mono ink" font-size="10.5" data-box-width="218">3. Mismatch -&gt; halt exit 3</text>
  <text x="600" y="468" class="mono ink" font-size="10.5" data-box-width="218">4. Greedy 1-minimal shrink</text>
  <text x="600" y="486" class="mono ink" font-size="10.5" data-box-width="218">5. Re-verify final witness</text>
  <text x="600" y="518" class="mono alert" font-size="10" font-weight="600" data-box-width="218">0 false counterexamples</text>

  <!-- Vertical verification link from Plane 01 Evaluator to Plane 02 Oracle -->
  <path d="M 962 268 L 962 318 L 709 318 L 709 348" fill="none" stroke="{t['accent']}" stroke-width="1.1" stroke-dasharray="4 3" marker-end="url(#arr-acc)"/>

  <line x1="832" y1="443" x2="864" y2="443" stroke="{t['ink']}" stroke-width="1.2" marker-end="url(#arr)"/>

  <!-- Box 8: CI & Blast-Radius Outputs -->
  <rect x="870" y="348" width="214" height="190" rx="4" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.30" stroke-width="1.1"/>
  <text x="884" y="370" class="mono accent" font-size="10" font-weight="600" data-box-width="186">CI &amp; AUDIT OUTPUTS</text>
  <text x="884" y="392" class="sans ink" font-size="14" font-weight="600" data-box-width="186">Actionable Verdicts</text>
  <text x="884" y="414" class="mono muted" font-size="10.5" data-box-width="186">· SARIF 2.1.0 w/ spans</text>
  <text x="884" y="432" class="mono muted" font-size="10.5" data-box-width="186">· JSON &amp; human text</text>
  <text x="884" y="450" class="mono muted" font-size="10.5" data-box-width="186">· Tier-2 live store diff</text>
  <text x="884" y="468" class="mono muted" font-size="10.5" data-box-width="186">· --fail-on widening|any</text>
  <text x="884" y="486" class="mono muted" font-size="10.5" data-box-width="186">· Shadowed exclusions</text>
  <text x="884" y="518" class="mono accent" font-size="10" data-box-width="186">exit 0 ok · 1 diff · 2 err</text>

  <!-- Footer -->
  <line x1="36" y1="560" x2="1084" y2="560" stroke="{t['border']}" stroke-opacity="{t['border_op']}" stroke-width="1"/>
  <text x="36" y="584" class="mono muted" font-size="10.5" data-box-width="640">Zero CGO runtime deps · 5,000-graph engine fuzz + 500-pair symbolic diff fuzz · 0 races</text>
  <text x="1084" y="584" text-anchor="end" class="mono muted" font-size="10.5" data-box-width="340">pb-commits-it/rebac-diff-engine · v0.1.0</text>
</svg>
"""


def build_benchmark_plate(theme_name: str, t: dict[str, str]) -> str:
    # Real measured numbers from `rebac-diff bench --tuples 1000000 --checks 10000 --format json`
    # Matched n=10,000 across all 3 regimes, disjoint warmup seed (9009), non-idle host load:
    # Mixed (Leopard + Cache): p50=9.5 us, p95=82.0 us, p99=107.4 us (n=10,000)
    # Cold (Leopard only):     p50=39.4 us, p95=67.9 us, p99=81.4 us (n=10,000)
    # Baseline (No Leopard):   p50=5854.0 us, p95=10853.9 us, p99=18419.6 us (n=10,000)
    # Speedup: 226.3x cold p99 reduction; Target: <400 us p99
    # Full comparison panel uses zero-baseline linear scale 0..20000 us (width 420px -> 0.021 px/us)
    # Zoom panel uses zero-baseline linear scale 0..400 us (width 420px -> 1.05 px/us)
    scale_full = 420.0 / 20000.0
    scale_zoom = 420.0 / 400.0

    w_base_p99 = 18419.6 * scale_full
    w_base_p50 = 5854.0 * scale_full
    w_cold_full = max(4.5, 81.4 * scale_full)
    w_mix_full = max(4.5, 107.4 * scale_full)

    w_mix_p50 = 9.5 * scale_zoom
    w_mix_p95 = 82.0 * scale_zoom
    w_mix_p99 = 107.4 * scale_zoom
    w_cold_p50 = 39.4 * scale_zoom
    w_cold_p95 = 67.9 * scale_zoom
    w_cold_p99 = 81.4 * scale_zoom

    trophies = [
        ("01 Dropped -blocked", "WIDENED", "0.09 ms", True),
        ("02 Parent user:* leak", "WIDENED", "0.27 ms", True),
        ("03 Multi-parent arrow", "WIDENED", "0.27 ms", True),
        ("04 2-hop org -> guest", "WIDENED", "0.46 ms", True),
        ("05 Dual-control: & to |", "WIDENED", "0.07 ms", True),
        ("06 Shadowed exclusion", "SHADOWED", "0.04 ms", True),
        ("07 Disjoint dead excl.", "DEAD_EXCL", "0.04 ms", True),
        ("08 Org admin removed", "NARROWED", "0.11 ms", False),
    ]

    trophy_rows = []
    y0 = 158
    for idx, (label, badge, ms, is_alert) in enumerate(trophies):
        y = y0 + idx * 44
        b_fill = t["alert_soft"] if is_alert else t["accent_soft"]
        b_col = t["alert"] if is_alert else t["accent"]
        trophy_rows.append(
            f"""  <rect x="616" y="{y}" width="468" height="34" rx="3" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.16" stroke-width="1"/>
  <text x="630" y="{y + 21}" class="sans ink" font-size="12.5" font-weight="600" data-box-width="210">{escape(label)}</text>
  <rect x="852" y="{y + 6}" width="110" height="22" rx="3" fill="{b_fill}"/>
  <text x="907" y="{y + 21}" text-anchor="middle" class="mono" fill="{b_col}" font-size="10" font-weight="600" data-box-width="102">{escape(badge)}</text>
  <text x="1070" y="{y + 21}" text-anchor="end" class="mono muted" font-size="11" data-box-width="84">{escape(ms)}</text>"""
        )
    trophy_svg = "\n".join(trophy_rows)

    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1120 620" width="1120" height="620" role="img" aria-labelledby="bench-title bench-desc">
  <title id="bench-title">Measured 1,000,000-Tuple Check Latency and Security Trophy Verification ({theme_name})</title>
  <desc id="bench-desc">CPU-only measured Check() latencies on a 1,000,000-tuple SQLite WAL enterprise org graph with matched n=10,000 samples across all three regimes (107.4 us p99 mixed cached, 81.4 us p99 cold Leopard, 18419.6 us p99 without Leopard — 226.3x cold p99 speedup, well under the 400 us target) alongside 8 verified symbolic schema-diff and policy-shadowing trophies solving in 0.04 to 0.46 ms.</desc>
{plate_metadata()}
  <defs>
    <style>{font_css(t)}</style>
  </defs>

  <!-- Ground & Outer Frame -->
  <rect width="1120" height="620" fill="{t['bg']}"/>
  <rect x="16" y="16" width="1088" height="588" fill="none" stroke="{t['border']}" stroke-opacity="{t['border_op']}" stroke-width="1"/>

  <!-- Header -->
  <text x="36" y="48" class="serif ink" font-size="25" data-box-width="760">Measured 1M-Tuple Check() Latency &amp; Symbolic Trophy Corpus</text>
  <text x="1084" y="46" text-anchor="end" class="mono muted" font-size="11" data-box-width="290">v0.1.0 · CPU-ONLY · 1,000,000 TUPLES</text>
  <line x1="36" y1="60" x2="1084" y2="60" stroke="{t['border']}" stroke-opacity="{t['border_op']}" stroke-width="1"/>

  <!-- Left Column: 1M-Tuple SQLite WAL Benchmarks -->
  <text x="36" y="86" class="mono accent" font-size="11" font-weight="600" letter-spacing="0.7" data-box-width="540">01 / 1M-TUPLE ENTERPRISE SQLITE WAL CHECK() LATENCY (ZERO BASELINE)</text>
  <text x="36" y="106" class="mono muted" font-size="9.5" data-box-width="548">90.6 MiB WITHOUT ROWID DB · 2,420 5-level groups · 10k users · Leopard 87.1 ms</text>

  <!-- Panel A: Full Scale Comparison (0..20000 us) -->
  <rect x="36" y="122" width="548" height="196" rx="4" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.24" stroke-width="1"/>
  <text x="52" y="145" class="sans ink" font-size="13" font-weight="600" data-box-width="340">Leopard Roaring Bitmap Speedup (0 to 20,000 us)</text>
  <text x="568" y="145" text-anchor="end" class="mono accent" font-size="11" font-weight="600" data-box-width="160">226.3x cold p99</text>

  <!-- Axis grid lines (x=148 to x=568, width=420) -->
  <line x1="148" y1="160" x2="148" y2="288" stroke="{t['border']}" stroke-opacity="0.30" stroke-width="1"/>
  <line x1="253" y1="160" x2="253" y2="288" stroke="{t['border']}" stroke-opacity="{t['grid_op']}" stroke-width="1"/>
  <line x1="358" y1="160" x2="358" y2="288" stroke="{t['border']}" stroke-opacity="{t['grid_op']}" stroke-width="1"/>
  <line x1="463" y1="160" x2="463" y2="288" stroke="{t['border']}" stroke-opacity="{t['grid_op']}" stroke-width="1"/>
  <line x1="568" y1="160" x2="568" y2="288" stroke="{t['border']}" stroke-opacity="{t['grid_op']}" stroke-width="1"/>

  <!-- Bar 1: Baseline No Leopard -->
  <text x="52" y="180" class="mono muted" font-size="10.5" data-box-width="90">No Leopard</text>
  <rect x="148" y="166" width="{w_base_p99:.1f}" height="20" rx="2" fill="{t['alert']}" fill-opacity="0.30"/>
  <rect x="148" y="166" width="{w_base_p50:.1f}" height="20" rx="2" fill="{t['alert']}"/>
  <text x="562" y="199" text-anchor="end" class="mono alert" font-size="10" data-box-width="340">p50 5,854.0 us · p99 18,419.6 us (n=10,000)</text>

  <!-- Bar 2: Cold Leopard -->
  <text x="52" y="228" class="mono muted" font-size="10.5" data-box-width="90">Cold Leo.</text>
  <rect x="148" y="214" width="{w_cold_full:.1f}" height="20" rx="2" fill="{t['accent']}"/>
  <text x="162" y="228" class="mono ink" font-size="10.5" data-box-width="360">p50 39.4 us · p99 81.4 us (n=10,000)</text>

  <!-- Bar 3: Mixed Cached + Leopard -->
  <text x="52" y="268" class="mono muted" font-size="10.5" data-box-width="90">Mixed+Cache</text>
  <rect x="148" y="254" width="{w_mix_full:.1f}" height="20" rx="2" fill="{t['accent']}"/>
  <text x="162" y="268" class="mono ink" font-size="10.5" data-box-width="360">p50 9.5 us · p99 107.4 us (n=10,000)</text>

  <text x="148" y="305" class="mono muted" font-size="9.5" data-box-width="40">0 us</text>
  <text x="253" y="305" text-anchor="middle" class="mono muted" font-size="9.5" data-box-width="58">5,000</text>
  <text x="358" y="305" text-anchor="middle" class="mono muted" font-size="9.5" data-box-width="64">10,000</text>
  <text x="463" y="305" text-anchor="middle" class="mono muted" font-size="9.5" data-box-width="64">15,000</text>
  <text x="568" y="305" text-anchor="end" class="mono muted" font-size="9.5" data-box-width="76">20,000 us</text>

  <!-- Panel B: Target Budget Zoom (0..400 us) -->
  <rect x="36" y="334" width="548" height="204" rx="4" fill="{t['card']}" stroke="{t['border']}" stroke-opacity="0.24" stroke-width="1"/>
  <text x="52" y="357" class="sans ink" font-size="13" font-weight="600" data-box-width="350">Target Budget Detail (0 to 400 us p99 Target)</text>
  <text x="568" y="357" text-anchor="end" class="mono accent" font-size="11" font-weight="600" data-box-width="150">3.7x-4.9x under</text>

  <!-- Zoom axis grid (x=148 to x=568, width=420 -> 1.05 px/us) -->
  <line x1="148" y1="372" x2="148" y2="506" stroke="{t['border']}" stroke-opacity="0.30" stroke-width="1"/>
  <line x1="253" y1="372" x2="253" y2="506" stroke="{t['border']}" stroke-opacity="{t['grid_op']}" stroke-width="1"/>
  <line x1="358" y1="372" x2="358" y2="506" stroke="{t['border']}" stroke-opacity="{t['grid_op']}" stroke-width="1"/>
  <line x1="463" y1="372" x2="463" y2="506" stroke="{t['border']}" stroke-opacity="{t['grid_op']}" stroke-width="1"/>
  <line x1="568" y1="372" x2="568" y2="506" stroke="{t['alert']}" stroke-opacity="0.75" stroke-width="1.3" stroke-dasharray="4 3"/>

  <!-- Zoom Row 1: Mixed + Cache p50 / p95 / p99 -->
  <text x="52" y="405" class="mono ink" font-size="10.5" font-weight="600" data-box-width="90">Mixed+Cache</text>
  <rect x="148" y="388" width="{w_mix_p99:.1f}" height="24" rx="2" fill="{t['accent']}" fill-opacity="0.25"/>
  <rect x="148" y="388" width="{w_mix_p95:.1f}" height="24" rx="2" fill="{t['accent']}" fill-opacity="0.52"/>
  <rect x="148" y="388" width="{w_mix_p50:.1f}" height="24" rx="2" fill="{t['accent']}"/>
  <text x="270" y="404" class="mono ink" font-size="10.5" data-box-width="290">p50 9.5 · p95 82.0 · p99 107.4 us</text>

  <!-- Zoom Row 2: Cold Leopard p50 / p95 / p99 -->
  <text x="52" y="460" class="mono ink" font-size="10.5" font-weight="600" data-box-width="90">Cold Leopard</text>
  <rect x="148" y="443" width="{w_cold_p99:.1f}" height="24" rx="2" fill="{t['accent']}" fill-opacity="0.25"/>
  <rect x="148" y="443" width="{w_cold_p95:.1f}" height="24" rx="2" fill="{t['accent']}" fill-opacity="0.52"/>
  <rect x="148" y="443" width="{w_cold_p50:.1f}" height="24" rx="2" fill="{t['accent']}"/>
  <text x="246" y="459" class="mono ink" font-size="10.5" data-box-width="310">p50 39.4 · p95 67.9 · p99 81.4 us</text>

  <text x="562" y="497" text-anchor="end" class="mono alert" font-size="10" font-weight="600" data-box-width="180">400 us p99 SLA ceiling</text>

  <text x="148" y="523" class="mono muted" font-size="9.5" data-box-width="40">0 us</text>
  <text x="253" y="523" text-anchor="middle" class="mono muted" font-size="9.5" data-box-width="48">100</text>
  <text x="358" y="523" text-anchor="middle" class="mono muted" font-size="9.5" data-box-width="48">200</text>
  <text x="463" y="523" text-anchor="middle" class="mono muted" font-size="9.5" data-box-width="48">300</text>
  <text x="568" y="523" text-anchor="end" class="mono alert" font-size="9.5" data-box-width="58">400 us</text>

  <!-- Right Column: 8 Verified Symbolic Trophies -->
  <text x="616" y="86" class="mono alert" font-size="11" font-weight="600" letter-spacing="0.7" data-box-width="468">02 / SYMBOLIC DIFF &amp; SHADOWING TROPHY CORPUS (8/8)</text>
  <text x="616" y="106" class="mono muted" font-size="10.5" data-box-width="468">Pure-Go CDCL SAT + concrete oracle · enterprise diff 12.6 ms p95</text>

  <!-- Column Headers -->
  <text x="630" y="144" class="mono muted" font-size="10" font-weight="600" data-box-width="200">SCENARIO</text>
  <text x="907" y="144" text-anchor="middle" class="mono muted" font-size="10" font-weight="600" data-box-width="110">VERDICT</text>
  <text x="1070" y="144" text-anchor="end" class="mono muted" font-size="10" font-weight="600" data-box-width="84">SOLVE</text>

{trophy_svg}

  <!-- Summary Stat Bar -->
  <rect x="616" y="510" width="468" height="28" rx="3" fill="{t['accent_soft']}"/>
  <text x="850" y="528" text-anchor="middle" class="mono accent" font-size="9.5" font-weight="600" data-box-width="456">Enterprise diff (n=21): p50 11.47 ms · p95 12.64 ms · shadow 6.87 ms</text>

  <!-- Footer -->
  <line x1="36" y1="560" x2="1084" y2="560" stroke="{t['border']}" stroke-opacity="{t['border_op']}" stroke-width="1"/>
  <text x="36" y="584" class="mono muted" font-size="10.5" data-box-width="720">Reproduce: rebac-diff bench --tuples 1000000 --checks 10000 · GPU: not measured</text>
  <text x="1084" y="584" text-anchor="end" class="mono muted" font-size="10.5" data-box-width="300">pb-commits-it/rebac-diff-engine · v0.1.0</text>
</svg>
"""


def main() -> None:
    ASSETS.mkdir(parents=True, exist_ok=True)
    for name, theme in THEMES.items():
        arch_path = ASSETS / f"architecture-plate{theme['suffix']}.svg"
        bench_path = ASSETS / f"benchmark-diff-plate{theme['suffix']}.svg"
        arch_path.write_text(build_architecture_plate(name, theme), encoding="utf-8")
        bench_path.write_text(build_benchmark_plate(name, theme), encoding="utf-8")
        print(f"wrote {arch_path.name} ({arch_path.stat().st_size} bytes)")
        print(f"wrote {bench_path.name} ({bench_path.stat().st_size} bytes)")


if __name__ == "__main__":
    main()

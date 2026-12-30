package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestCLIDiffShadowSARIFAndExitCodes(t *testing.T) {
	// 1. Version subcommand
	code, out, errOut := runCLI(t, "version")
	if code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "v") {
		t.Fatalf("version failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// 2. Trophy 01 widening detected: exit 1 under default --fail-on=widening, valid SARIF 2.1.0 output
	oldPath := filepath.Join("..", "..", "testdata", "trophies", "01_dropped_exclusion", "old.rebac")
	newPath := filepath.Join("..", "..", "testdata", "trophies", "01_dropped_exclusion", "new.rebac")
	code, out, errOut = runCLI(t, "diff", "--old", oldPath, "--new", newPath, "--format", "sarif")
	if code != 1 {
		t.Fatalf("diff widening exit code = %d, want 1 (stderr=%q)", code, errOut)
	}
	var sarifDoc struct {
		Version string `json:"version"`
		Runs    []struct {
			Tool struct {
				Driver struct {
					Name  string `json:"name"`
					Rules []struct {
						ID string `json:"id"`
					} `json:"rules"`
				} `json:"driver"`
			} `json:"tool"`
			Results []struct {
				RuleID    string `json:"ruleId"`
				Locations []struct {
					PhysicalLocation struct {
						Region struct {
							StartLine int `json:"startLine"`
						} `json:"region"`
					} `json:"physicalLocation"`
				} `json:"locations"`
			} `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal([]byte(out), &sarifDoc); err != nil {
		t.Fatalf("invalid SARIF JSON: %v\n%s", err, out)
	}
	if sarifDoc.Version != "2.1.0" || len(sarifDoc.Runs) != 1 || len(sarifDoc.Runs[0].Results) == 0 {
		t.Fatalf("unexpected SARIF structure: %+v", sarifDoc)
	}
	if sarifDoc.Runs[0].Results[0].Locations[0].PhysicalLocation.Region.StartLine <= 0 {
		t.Fatalf("expected positive SARIF startLine, got %+v", sarifDoc.Runs[0].Results[0])
	}

	// 3. Trophy 08 narrowing: exit 0 under --fail-on=widening, exit 1 under --fail-on=narrowing and --fail-on=any
	nOld := filepath.Join("..", "..", "testdata", "trophies", "08_narrowing_org_admin", "old.rebac")
	nNew := filepath.Join("..", "..", "testdata", "trophies", "08_narrowing_org_admin", "new.rebac")
	if code, _, errOut = runCLI(t, "diff", "--old", nOld, "--new", nNew, "--fail-on", "widening"); code != 0 {
		t.Fatalf("narrowing with --fail-on=widening got code=%d, want 0 (err=%q)", code, errOut)
	}
	if code, _, _ = runCLI(t, "diff", "--old", nOld, "--new", nNew, "--fail-on", "narrowing"); code != 1 {
		t.Fatalf("narrowing with --fail-on=narrowing got code=%d, want 1", code)
	}
	if code, _, _ = runCLI(t, "diff", "--old", nOld, "--new", nNew, "--fail-on", "any"); code != 1 {
		t.Fatalf("narrowing with --fail-on=any got code=%d, want 1", code)
	}

	// 4. Trophy 06 contextual shadowed exclusion via shadow subcommand -> exit 1 + SARIF
	shPath := filepath.Join("..", "..", "testdata", "trophies", "06_shadowed_exclusion", "schema.rebac")
	code, out, errOut = runCLI(t, "shadow", "--schema", shPath, "--format", "sarif")
	if code != 1 || !strings.Contains(out, "SHADOWED_EXCLUSION") {
		t.Fatalf("shadow trophy 06 failed: code=%d err=%q out=%s", code, errOut, out)
	}

	// 5. Clean equivalent diff & clean shadow audit emit JSON arrays [] (never null) and relative SARIF URIs.
	entPath := filepath.Join("..", "..", "examples", "enterprise_org.rebac")
	code, out, errOut = runCLI(t, "diff", "--old", entPath, "--new", entPath, "--format", "sarif")
	if code != 0 || strings.Contains(out, `"results": null`) || !strings.Contains(out, `"results": []`) {
		t.Fatalf("clean diff SARIF expected exit 0 and empty array results: code=%d err=%q out=%s", code, errOut, out)
	}
	code, out, errOut = runCLI(t, "shadow", "--schema", entPath, "--format", "sarif")
	if code != 0 || strings.Contains(out, `"rules": null`) || strings.Contains(out, `"results": null`) {
		t.Fatalf("clean shadow SARIF expected exit 0 and non-null arrays: code=%d err=%q out=%s", code, errOut, out)
	}

	// 6. Out-of-bounds --instances / --depth rejected with exit 2.
	if code, _, _ = runCLI(t, "diff", "--old", oldPath, "--new", newPath, "--instances", "99"); code != 2 {
		t.Fatalf("--instances 99 expected exit 2, got %d", code)
	}
	if code, _, _ = runCLI(t, "shadow", "--schema", shPath, "--depth", "999"); code != 2 {
		t.Fatalf("--depth 999 expected exit 2, got %d", code)
	}

	// 7. Parse error -> exit 2
	badFile := filepath.Join(t.TempDir(), "bad.rebac")
	_ = os.WriteFile(badFile, []byte("type doc { permission p = a - p }"), 0o600)
	if code, _, _ = runCLI(t, "shadow", "--schema", badFile); code != 2 {
		t.Fatalf("parse error exit code = %d, want 2", code)
	}
}

func TestCLILoadCheckExpandExplainAndBenchSmoke(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "test.db")
	tupFile := filepath.Join(tmp, "tuples.txt")
	schemaPath := filepath.Join("..", "..", "examples", "enterprise_org.rebac")

	// Include both canonical tuples and subject-first chain shorthand!
	tuplesContent := `
// Seed enterprise tuples
user:alice#member@group:eng#viewer@document:spec_1
document:spec_1#reviewer@user:alice
document:spec_1#security_cleared@group:eng#member
document:spec_1#blocked@user:mallory
document:spec_1#viewer@user:mallory
`
	if err := os.WriteFile(tupFile, []byte(tuplesContent), 0o600); err != nil {
		t.Fatalf("write tuples file: %v", err)
	}

	code, out, errOut := runCLI(t, "load", "--store", dbPath, "--file", tupFile)
	if code != 0 {
		t.Fatalf("load failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// Alice allowed to view & approve document:spec_1
	code, out, errOut = runCLI(t, "check", "--schema", schemaPath, "--store", dbPath, "--object", "document:spec_1", "--relation", "view", "--subject", "user:alice", "--format", "json")
	if code != 0 || !strings.Contains(out, `"allowed": true`) {
		t.Fatalf("check alice view failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// Mallory denied by - blocked -> exit 1
	code, out, _ = runCLI(t, "check", "--schema", schemaPath, "--store", dbPath, "--object", "document:spec_1", "--relation", "view", "--subject", "user:mallory", "--format", "json")
	if code != 1 || !strings.Contains(out, `"allowed": false`) {
		t.Fatalf("check mallory view expected exit 1 denied: code=%d out=%q", code, out)
	}

	// Explain & Expand return exit 0 JSON
	if code, out, errOut = runCLI(t, "explain", "--schema", schemaPath, "--store", dbPath, "--object", "document:spec_1", "--relation", "approve", "--subject", "user:alice", "--format", "json"); code != 0 || !strings.Contains(out, `"trace"`) {
		t.Fatalf("explain failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, errOut = runCLI(t, "expand", "--schema", schemaPath, "--store", dbPath, "--object", "document:spec_1", "--relation", "view", "--format", "json"); code != 0 || !strings.Contains(out, `"tree"`) {
		t.Fatalf("expand failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// Fast bench smoke test (--tuples 1000 --checks 100)
	benchDB := filepath.Join(tmp, "bench.db")
	code, out, errOut = runCLI(t, "bench", "--tuples", "1000", "--checks", "100", "--db", benchDB, "--format", "json")
	if code != 0 || !strings.Contains(out, `"mixed_leopard_cached"`) || !strings.Contains(out, `"cold_leopard_uncached"`) {
		t.Fatalf("bench smoke failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// PostgreSQL DSN credentials MUST NEVER leak on stderr for valid, malformed, or query-param DSNs.
	badDSNs := []struct {
		dsn    string
		secret string
	}{
		{"postgres://rebac:SUPER_SECRET_PASS_99@127.0.0.1:1/rebac?sslmode=disable", "SUPER_SECRET_PASS_99"},
		{"postgres://app:S3cr#tPw@127.0.0.1:1/db", "S3cr#tPw"},
		{"postgres://app:S3cr%tPw@127.0.0.1:1/db", "S3cr%tPw"},
		{"postgres://app@127.0.0.1:1/db?password=QuerySecret42&sslmode=disable", "QuerySecret42"},
		{"postgres://app:BadPortSecret@127.0.0.1:notaport/db", "BadPortSecret"},
	}
	for _, tc := range badDSNs {
		code, _, errOut = runCLI(t, "check", "--schema", schemaPath, "--store", tc.dsn, "--object", "document:spec_1", "--relation", "view", "--subject", "user:alice")
		if code != 2 || strings.Contains(errOut, tc.secret) {
			t.Fatalf("DSN redaction failed for %q: code=%d err=%q", tc.dsn, code, errOut)
		}
	}
}

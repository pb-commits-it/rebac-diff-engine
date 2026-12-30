package version

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root %q missing go.mod: %v", root, err)
	}
	return root
}

func TestRepoHygieneNoGitHubActions(t *testing.T) {
	root := repoRoot(t)
	for _, rel := range []string{".github", filepath.Join(".github", "workflows")} {
		p := filepath.Join(root, rel)
		if _, err := os.Stat(p); err == nil {
			t.Errorf("forbidden path exists: %s", rel)
		} else if !os.IsNotExist(err) {
			t.Fatalf("stat %s: %v", rel, err)
		}
	}
}

func TestRepoHygieneSVGWellFormedMetadataAndNoCDN(t *testing.T) {
	root := repoRoot(t)
	expectedPlates := []string{
		"architecture-plate.svg",
		"architecture-plate-dark.svg",
		"benchmark-diff-plate.svg",
		"benchmark-diff-plate-dark.svg",
	}
	matches, err := filepath.Glob(filepath.Join(root, "assets", "*.svg"))
	if err != nil {
		t.Fatalf("glob assets/*.svg: %v", err)
	}
	sort.Strings(matches)
	if len(matches) != len(expectedPlates) {
		t.Fatalf("found %d SVG plates, want %d (%v)", len(matches), len(expectedPlates), matches)
	}

	forbiddenSubstrings := []string{
		"url(http",
		`url("http`,
		"url('http",
		`href="http`,
		"href='http",
		"<script",
		"<link",
		"@import",
	}

	for _, svgPath := range matches {
		data, readErr := os.ReadFile(svgPath)
		if readErr != nil {
			t.Fatalf("read %s: %v", svgPath, readErr)
		}
		rel, _ := filepath.Rel(root, svgPath)

		lower := strings.ToLower(string(data))
		for _, bad := range forbiddenSubstrings {
			if strings.Contains(lower, bad) {
				t.Errorf("%s contains forbidden external/active directive %q", rel, bad)
			}
		}

		dec := xml.NewDecoder(bytes.NewReader(data))
		inMetadata := false
		hasMetadata := false
		var metadataText strings.Builder
		var parseErr error

		for {
			tok, tokErr := dec.Token()
			if errors.Is(tokErr, io.EOF) {
				break
			}
			if tokErr != nil {
				parseErr = tokErr
				break
			}
			switch v := tok.(type) {
			case xml.StartElement:
				if v.Name.Local == "metadata" {
					inMetadata = true
					hasMetadata = true
				}
			case xml.EndElement:
				if v.Name.Local == "metadata" {
					inMetadata = false
				}
			case xml.CharData:
				if inMetadata {
					metadataText.Write(v)
				}
			}
		}

		if parseErr != nil {
			t.Errorf("%s failed strict XML 1.0 parse: %v", rel, parseErr)
			continue
		}
		if !hasMetadata {
			t.Errorf("%s missing <metadata> license notice element", rel)
			continue
		}
		meta := metadataText.String()
		for _, want := range []string{
			"SIL Open Font License 1.1",
			"Inter Tight",
			"Instrument Serif",
			"Plate Mono",
			"THIRD_PARTY_NOTICES.md",
		} {
			if !strings.Contains(meta, want) {
				t.Errorf("%s <metadata> missing required notice string %q", rel, want)
			}
		}
	}
}

func TestRepoHygieneNoticesAndBenchmarkDocs(t *testing.T) {
	root := repoRoot(t)

	noticesPath := filepath.Join(root, "THIRD_PARTY_NOTICES.md")
	noticesBytes, err := os.ReadFile(noticesPath)
	if err != nil {
		t.Errorf("read THIRD_PARTY_NOTICES.md: %v", err)
	} else {
		notices := string(noticesBytes)
		for _, want := range []string{
			"SIL Open Font License 1.1",
			"Plate Mono",
			"Inter Tight",
			"Instrument Serif",
			"LICENSE-plate-mono.txt",
			"LICENSE-inter-tight.txt",
			"LICENSE-instrument-serif.txt",
			"modernc.org/sqlite",
			"github.com/jackc/pgx/v5",
		} {
			if !strings.Contains(notices, want) {
				t.Errorf("THIRD_PARTY_NOTICES.md missing required entry %q", want)
			}
		}
	}

	readmeBytes, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(readmeBytes)
	for _, want := range []string{
		"THIRD_PARTY_NOTICES.md",
		"rebac-diff bench",
		"rebac-diff diff",
		"rebac-diff shadow",
		"--old examples/enterprise_org.rebac --new examples/enterprise_org.rebac",
		"--schema examples/enterprise_org.rebac",
		"testdata/trophies/07_disjoint_dead_exclusion/schema.rebac",
		"benchSchemaDSL",
		"non-idle host load",
		"GPU: not measured",
		"REBAC_TOOLCHAIN_DIR",
		"REBAC_OFFLINE=1",
		"GOMODCACHE",
		"GOVULNCHECK_DB",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md missing required documentation item %q", want)
		}
	}
}

func TestRepoHygieneFontRFNCompliance(t *testing.T) {
	root := repoRoot(t)

	expectedWOFF2 := []string{
		"instrument-serif-latin-400-normal.woff2",
		"inter-tight-latin-400-normal.woff2",
		"inter-tight-latin-600-normal.woff2",
		"plate-mono-latin-400-normal.woff2",
		"plate-mono-latin-600-normal.woff2",
	}
	woffMatches, err := filepath.Glob(filepath.Join(root, "assets", "fonts", "*.woff2"))
	if err != nil {
		t.Fatalf("glob woff2: %v", err)
	}
	gotWOFF2 := make([]string, 0, len(woffMatches))
	for _, p := range woffMatches {
		gotWOFF2 = append(gotWOFF2, filepath.Base(p))
	}
	sort.Strings(gotWOFF2)
	if strings.Join(gotWOFF2, ",") != strings.Join(expectedWOFF2, ",") {
		t.Errorf("assets/fonts/*.woff2 = %v, want %v", gotWOFF2, expectedWOFF2)
	}

	expectedLicenses := []string{
		"LICENSE-instrument-serif.txt",
		"LICENSE-inter-tight.txt",
		"LICENSE-plate-mono.txt",
	}
	licMatches, err := filepath.Glob(filepath.Join(root, "assets", "fonts", "LICENSE-*.txt"))
	if err != nil {
		t.Fatalf("glob font licenses: %v", err)
	}
	gotLic := make([]string, 0, len(licMatches))
	for _, p := range licMatches {
		gotLic = append(gotLic, filepath.Base(p))
	}
	sort.Strings(gotLic)
	if strings.Join(gotLic, ",") != strings.Join(expectedLicenses, ",") {
		t.Errorf("assets/fonts/LICENSE-*.txt = %v, want %v", gotLic, expectedLicenses)
	}

	checkFiles := []string{
		filepath.Join("scripts", "gen_plates.py"),
		filepath.Join("scripts", "verify_plates.mjs"),
		filepath.Join("assets", "architecture-plate.svg"),
		filepath.Join("assets", "architecture-plate-dark.svg"),
		filepath.Join("assets", "benchmark-diff-plate.svg"),
		filepath.Join("assets", "benchmark-diff-plate-dark.svg"),
	}
	for _, rel := range checkFiles {
		data, readErr := os.ReadFile(filepath.Join(root, rel))
		if readErr != nil {
			t.Fatalf("read %s: %v", rel, readErr)
		}
		text := string(data)
		if strings.Contains(strings.ToLower(text), "ibm plex") {
			t.Errorf("%s references reserved font name with subsetted WOFF2 fonts", rel)
		}
		if !strings.Contains(text, "Plate Mono") {
			t.Errorf("%s missing renamed monospace family %q", rel, "Plate Mono")
		}
	}
}

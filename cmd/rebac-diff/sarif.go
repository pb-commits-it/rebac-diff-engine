package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/diff"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/schema"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/version"
)

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name    string      `json:"name"`
	Version string      `json:"version"`
	Rules   []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID               string       `json:"id"`
	ShortDescription sarifMessage `json:"shortDescription"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	Level     string          `json:"level"`
	Message   sarifMessage    `json:"message"`
	Locations []sarifLocation `json:"locations"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysicalLocation `json:"physicalLocation"`
}

type sarifPhysicalLocation struct {
	ArtifactLocation sarifArtifactLocation `json:"artifactLocation"`
	Region           sarifRegion           `json:"region"`
}

type sarifArtifactLocation struct {
	URI string `json:"uri"`
}

type sarifRegion struct {
	StartLine   int `json:"startLine"`
	StartColumn int `json:"startColumn,omitempty"`
}

// toSARIFURI converts a local filesystem path into a clean relative, percent-encoded
// forward-slash URI so absolute host directory layouts are never leaked in SARIF output.
func toSARIFURI(p string) string {
	cleaned := filepath.Clean(p)
	if cwd, err := os.Getwd(); err == nil {
		if rel, rErr := filepath.Rel(cwd, cleaned); rErr == nil && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
			cleaned = rel
		} else if filepath.IsAbs(cleaned) {
			cleaned = filepath.Base(cleaned)
		}
	} else if filepath.IsAbs(cleaned) {
		cleaned = filepath.Base(cleaned)
	}
	slashed := filepath.ToSlash(cleaned)
	segs := strings.Split(slashed, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}

func makeLocation(uri string, sp schema.Span) []sarifLocation {
	line := sp.Line
	if line <= 0 {
		line = 1
	}
	col := sp.Col
	if col <= 0 {
		col = 1
	}
	return []sarifLocation{{
		PhysicalLocation: sarifPhysicalLocation{
			ArtifactLocation: sarifArtifactLocation{URI: toSARIFURI(uri)},
			Region:           sarifRegion{StartLine: line, StartColumn: col},
		},
	}}
}

func formatWitnessTuples(w *diff.Witness) string {
	if w == nil || len(w.Tuples) == 0 {
		return "(empty tuple graph)"
	}
	parts := make([]string, len(w.Tuples))
	for i, t := range w.Tuples {
		parts[i] = t.String()
	}
	return strings.Join(parts, "; ")
}

func buildDiffSARIF(schemaURI string, rep *diff.DiffReport, corpus *diff.CorpusImpactReport) sarifLog {
	rules := []sarifRule{
		{ID: "REBAC_PRIVILEGE_WIDENING", ShortDescription: sarifMessage{Text: "Schema edit widens effective authorization permissions"}},
		{ID: "REBAC_PRIVILEGE_NARROWING", ShortDescription: sarifMessage{Text: "Schema edit narrows effective authorization permissions"}},
		{ID: "REBAC_PERMISSION_ADDED", ShortDescription: sarifMessage{Text: "New permission introduced in candidate schema"}},
		{ID: "REBAC_PERMISSION_REMOVED", ShortDescription: sarifMessage{Text: "Existing permission removed in candidate schema"}},
		{ID: "REBAC_CORPUS_GAINED", ShortDescription: sarifMessage{Text: "Live tuple snapshot gained access under candidate schema"}},
		{ID: "REBAC_CORPUS_LOST", ShortDescription: sarifMessage{Text: "Live tuple snapshot lost access under candidate schema"}},
	}

	results := make([]sarifResult, 0)
	for _, p := range rep.Permissions {
		switch p.Verdict {
		case diff.VerdictWidened, diff.VerdictBoth:
			msg := fmt.Sprintf("Privilege widening on %s#%s: %s gains access on %s with tuples [%s]",
				p.Type, p.Permission, p.WideningWitness.Subject, p.WideningWitness.Object, formatWitnessTuples(p.WideningWitness))
			results = append(results, sarifResult{
				RuleID:    "REBAC_PRIVILEGE_WIDENING",
				Level:     "error",
				Message:   sarifMessage{Text: msg},
				Locations: makeLocation(schemaURI, p.Span),
			})
			if p.Verdict == diff.VerdictBoth && p.NarrowingWitness != nil {
				nMsg := fmt.Sprintf("Privilege narrowing on %s#%s: %s loses access on %s with tuples [%s]",
					p.Type, p.Permission, p.NarrowingWitness.Subject, p.NarrowingWitness.Object, formatWitnessTuples(p.NarrowingWitness))
				results = append(results, sarifResult{
					RuleID:    "REBAC_PRIVILEGE_NARROWING",
					Level:     "warning",
					Message:   sarifMessage{Text: nMsg},
					Locations: makeLocation(schemaURI, p.Span),
				})
			}
		case diff.VerdictNarrowed:
			msg := fmt.Sprintf("Privilege narrowing on %s#%s: %s loses access on %s with tuples [%s]",
				p.Type, p.Permission, p.NarrowingWitness.Subject, p.NarrowingWitness.Object, formatWitnessTuples(p.NarrowingWitness))
			results = append(results, sarifResult{
				RuleID:    "REBAC_PRIVILEGE_NARROWING",
				Level:     "warning",
				Message:   sarifMessage{Text: msg},
				Locations: makeLocation(schemaURI, p.Span),
			})
		case diff.VerdictAdded:
			results = append(results, sarifResult{
				RuleID:    "REBAC_PERMISSION_ADDED",
				Level:     "note",
				Message:   sarifMessage{Text: fmt.Sprintf("Permission %s#%s was added", p.Type, p.Permission)},
				Locations: makeLocation(schemaURI, p.Span),
			})
		case diff.VerdictRemoved:
			results = append(results, sarifResult{
				RuleID:    "REBAC_PERMISSION_REMOVED",
				Level:     "warning",
				Message:   sarifMessage{Text: fmt.Sprintf("Permission %s#%s was removed", p.Type, p.Permission)},
				Locations: makeLocation(schemaURI, p.Span),
			})
		}
	}

	if corpus != nil {
		for _, g := range corpus.Gained {
			results = append(results, sarifResult{
				RuleID:    "REBAC_CORPUS_GAINED",
				Level:     "error",
				Message:   sarifMessage{Text: fmt.Sprintf("Live store impact: %s gained %s on %s (rev=%d)", g.Subject, g.Permission, g.Object, corpus.Revision)},
				Locations: makeLocation(schemaURI, schema.Span{Line: 1, Col: 1}),
			})
		}
		for _, l := range corpus.Lost {
			results = append(results, sarifResult{
				RuleID:    "REBAC_CORPUS_LOST",
				Level:     "warning",
				Message:   sarifMessage{Text: fmt.Sprintf("Live store impact: %s lost %s on %s (rev=%d)", l.Subject, l.Permission, l.Object, corpus.Revision)},
				Locations: makeLocation(schemaURI, schema.Span{Line: 1, Col: 1}),
			})
		}
	}

	return sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{
				Driver: sarifDriver{
					Name:    "rebac-diff",
					Version: version.Version,
					Rules:   rules,
				},
			},
			Results: results,
		}},
	}
}

func buildShadowSARIF(schemaURI string, rep *diff.ShadowReport) sarifLog {
	ruleSeen := make(map[string]bool)
	rules := make([]sarifRule, 0)
	results := make([]sarifResult, 0, len(rep.Findings))

	for _, f := range rep.Findings {
		ruleID := string(f.Kind)
		if !ruleSeen[ruleID] {
			ruleSeen[ruleID] = true
			rules = append(rules, sarifRule{
				ID:               ruleID,
				ShortDescription: sarifMessage{Text: "Static ReBAC policy-shadowing finding: " + ruleID},
			})
		}
		level := "warning"
		if f.Kind == diff.ShadowContextualExclusion || f.Kind == diff.ShadowDeadExclusion || f.Kind == diff.ShadowUnreachablePerm || f.Kind == diff.ShadowTotalAnnihilation {
			level = "error"
		}
		results = append(results, sarifResult{
			RuleID:    ruleID,
			Level:     level,
			Message:   sarifMessage{Text: fmt.Sprintf("%s#%s: %s", f.Type, f.Permission, f.Message)},
			Locations: makeLocation(schemaURI, f.Span),
		})
	}

	return sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{
				Driver: sarifDriver{
					Name:    "rebac-diff",
					Version: version.Version,
					Rules:   rules,
				},
			},
			Results: results,
		}},
	}
}

package main

import (
	"encoding/json"
	"go/token"
	"os"
	"path/filepath"

	"github.com/vamsiramakrishnan/aiplex/tools/plexlint/analyzers"
)

// The minimal SARIF 2.1.0 structure GitHub code scanning and SARIF viewers
// accept: one run, the rule catalogue, and one result per finding with its
// location relative to the checkout and any suggested fix.

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool               sarifTool                `json:"tool"`
	OriginalURIBaseIDs map[string]sarifLocation `json:"originalUriBaseIds,omitempty"`
	Results            []sarifResult            `json:"results"`
	ColumnKind         string                   `json:"columnKind"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	ShortDescription sarifMessage `json:"shortDescription"`
	FullDescription  sarifMessage `json:"fullDescription"`
	Help             sarifMessage `json:"help"`
	HelpURI          string       `json:"helpUri"`
	DefaultConfig    struct {
		Level string `json:"level"`
	} `json:"defaultConfiguration"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifLocation struct {
	URI string `json:"uri"`
}

type sarifRegion struct {
	StartLine   int `json:"startLine"`
	StartColumn int `json:"startColumn"`
	EndLine     int `json:"endLine,omitempty"`
	EndColumn   int `json:"endColumn,omitempty"`
}

type sarifPhysical struct {
	ArtifactLocation sarifLocation `json:"artifactLocation"`
	Region           sarifRegion   `json:"region"`
}

type sarifResultLocation struct {
	PhysicalLocation sarifPhysical `json:"physicalLocation"`
}

type sarifReplacement struct {
	DeletedRegion   sarifRegion   `json:"deletedRegion"`
	InsertedContent *sarifMessage `json:"insertedContent,omitempty"`
}

type sarifArtifactChange struct {
	ArtifactLocation sarifLocation      `json:"artifactLocation"`
	Replacements     []sarifReplacement `json:"replacements"`
}

type sarifFix struct {
	Description     sarifMessage          `json:"description"`
	ArtifactChanges []sarifArtifactChange `json:"artifactChanges"`
}

type sarifResult struct {
	RuleID    string                `json:"ruleId"`
	RuleIndex int                   `json:"ruleIndex"`
	Level     string                `json:"level"`
	Message   sarifMessage          `json:"message"`
	Locations []sarifResultLocation `json:"locations"`
	Fixes     []sarifFix            `json:"fixes,omitempty"`
}

// Paths are relative to the checkout root, which is where GitHub resolves
// relative artifact URIs.
func sarifURI(name string) sarifLocation {
	return sarifLocation{URI: filepath.ToSlash(name)}
}

func buildSARIF(fset *token.FileSet, found []diagnostic) sarifLog {
	var rules []sarifRule
	index := make(map[string]int)
	for i, r := range analyzers.Rules {
		index[r.ID] = i
		rule := sarifRule{
			ID:               r.ID,
			Name:             r.Analyzer.Name,
			ShortDescription: sarifMessage{firstLine(r.Analyzer.Doc)},
			FullDescription:  sarifMessage{r.Analyzer.Doc},
			Help:             sarifMessage{r.Help},
			HelpURI:          r.Analyzer.URL,
		}
		rule.DefaultConfig.Level = "error"
		rules = append(rules, rule)
	}
	results := make([]sarifResult, 0, len(found))
	for _, d := range found {
		pos := fset.PositionFor(d.Pos, false)
		res := sarifResult{
			RuleID:    d.Rule,
			RuleIndex: index[d.Rule],
			Level:     "error",
			Message:   sarifMessage{d.Message},
			Locations: []sarifResultLocation{{PhysicalLocation: sarifPhysical{
				ArtifactLocation: sarifURI(pos.Filename),
				Region:           sarifRegion{StartLine: pos.Line, StartColumn: pos.Column},
			}}},
		}
		for _, fix := range d.SuggestedFixes {
			f := sarifFix{Description: sarifMessage{fix.Message}}
			for _, edit := range fix.TextEdits {
				start, end := fset.PositionFor(edit.Pos, false), fset.PositionFor(edit.End, false)
				f.ArtifactChanges = append(f.ArtifactChanges, sarifArtifactChange{
					ArtifactLocation: sarifURI(start.Filename),
					Replacements: []sarifReplacement{{
						DeletedRegion:   sarifRegion{StartLine: start.Line, StartColumn: start.Column, EndLine: end.Line, EndColumn: end.Column},
						InsertedContent: &sarifMessage{string(edit.NewText)},
					}},
				})
			}
			res.Fixes = append(res.Fixes, f)
		}
		results = append(results, res)
	}
	return sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{Driver: sarifDriver{
				Name:           "plexlint",
				InformationURI: "https://github.com/vamsiramakrishnan/aiplex/tree/main/tools/plexlint",
				Rules:          rules,
			}},
			Results:    results,
			ColumnKind: "utf16CodeUnits",
		}},
	}
}

func firstLine(s string) string {
	for i, r := range s {
		if r == '\n' {
			return s[:i]
		}
	}
	return s
}

func writeSARIF(path string, fset *token.FileSet, found []diagnostic) error {
	data, err := json.MarshalIndent(buildSARIF(fset, found), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

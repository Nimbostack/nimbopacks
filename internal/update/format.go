package update

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

// Format writes report to w in the requested format.
// Valid formats: "text", "table", "json", "sarif".
func Format(report *types.UpdateReport, format string, w io.Writer) error {
	switch format {
	case "text":
		return formatText(report, w)
	case "table":
		return formatTable(report, w)
	case "json":
		return formatJSON(report, w)
	case "sarif":
		return formatSARIF(report, w)
	default:
		return fmt.Errorf("unknown format %q: must be text, table, json, or sarif", format)
	}
}

func formatText(r *types.UpdateReport, w io.Writer) error {
	fmt.Fprintf(w, "nimbopacks CVE scan — %s\n\n", r.CheckedAt.Format(time.RFC3339))

	if len(r.Packages) == 0 {
		fmt.Fprintln(w, "✓ No CVEs found")
		return nil
	}

	fmt.Fprintf(w, "Found vulnerabilities in %d package(s):\n\n", len(r.Packages))
	for _, p := range r.Packages {
		pinned := ""
		if p.Pinned {
			pinned = "  [PINNED]"
		}
		archs := ""
		if len(p.Archs) > 0 {
			archs = "  (" + strings.Join(p.Archs, ", ") + ")"
		}
		kind := ""
		if p.Type != "" {
			kind = "  " + p.Type
		}
		fmt.Fprintf(w, "  %s@%s  [%s]%s%s%s\n", p.Package, p.CurrentVersion, strings.ToUpper(p.Severity), kind, pinned, archs)
		for _, cve := range p.CVEs {
			fix := ""
			if p.LatestVersion == "" && len(p.Fixes[cve]) > 0 {
				fix = "  (fixed in " + strings.Join(p.Fixes[cve], ", ") + ")"
			}
			fmt.Fprintf(w, "    → %s%s\n", cve, fix)
		}
		if p.LatestVersion != "" && p.LatestVersion != p.CurrentVersion {
			fmt.Fprintf(w, "    Fix available: %s\n", p.LatestVersion)
		}
	}

	fmt.Fprintln(w)
	isSystem := func(p types.PackageUpdate) bool { return isSystemPackage(p.Type) }
	if slices.ContainsFunc(r.Packages, isSystem) {
		fmt.Fprintln(w, "Run `nimbopacks build` to rebuild with the latest Wolfi packages.")
		fmt.Fprintln(w, "Wolfi packages are updated continuously — a rebuild applies the patches they have released.")
	}
	if slices.ContainsFunc(r.Packages, func(p types.PackageUpdate) bool { return !isSystem(p) }) {
		fmt.Fprintln(w, "Libraries inside the application are not fixed by a rebuild: update them in its dependencies,")
		fmt.Fprintln(w, "or move source.git.commit to an upstream commit that has.")
	}
	return nil
}

func formatTable(r *types.UpdateReport, w io.Writer) error {
	fmt.Fprintf(w, "nimbopacks CVE scan — %s\n\n", r.CheckedAt.Format(time.RFC3339))

	if len(r.Packages) == 0 {
		fmt.Fprintln(w, "No CVEs found.")
		return nil
	}

	// The ARCH column appears only when several architectures were scanned.
	multiArch := len(r.Packages[0].Archs) > 0
	header := "PACKAGE\tVERSION\tTYPE\tSEVERITY\tCVE\tFIX AVAILABLE\tPINNED"
	if multiArch {
		header += "\tARCH"
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, header)
	for _, p := range r.Packages {
		fix := fixColumn(p)
		kind := p.Type
		if kind == "" {
			kind = "-"
		}
		cves := strings.Join(p.CVEs, ", ")
		pinned := "-"
		if p.Pinned {
			pinned = "yes"
		}
		row := []string{p.Package, p.CurrentVersion, kind, strings.ToUpper(p.Severity), cves, fix, pinned}
		if multiArch {
			row = append(row, strings.Join(p.Archs, ", "))
		}
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	return tw.Flush()
}

// fixColumn lists the fix versions of p once when they apply to all its CVEs,
// and per CVE otherwise, so that a CVE without a fix never looks fixed.
func fixColumn(p types.PackageUpdate) string {
	if len(p.Fixes) == 0 {
		if p.LatestVersion == "" || p.LatestVersion == p.CurrentVersion {
			return "-"
		}
		return p.LatestVersion
	}
	shared := !slices.ContainsFunc(p.CVEs, func(cve string) bool {
		return !slices.Equal(p.Fixes[cve], p.Fixes[p.CVEs[0]])
	})
	if shared {
		fix := strings.Join(fixVersions(p), ", ")
		if fix == "" || fix == p.CurrentVersion {
			return "-"
		}
		return fix
	}
	perCVE := make([]string, 0, len(p.CVEs))
	for _, cve := range p.CVEs {
		fix := "none"
		if len(p.Fixes[cve]) > 0 {
			fix = strings.Join(p.Fixes[cve], ", ")
		}
		perCVE = append(perCVE, cve+": "+fix)
	}
	return strings.Join(perCVE, "; ")
}

func formatJSON(r *types.UpdateReport, w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// sarifLevel maps CVE severity to SARIF result level.
func sarifLevel(severity string) string {
	switch strings.ToLower(severity) {
	case "critical", "high":
		return "error"
	case "medium":
		return "warning"
	default:
		return "note"
	}
}

// advisoryURL links to the database that issued the ID. NVD has only CVEs.
func advisoryURL(id string) string {
	switch {
	case strings.HasPrefix(id, "GHSA-"):
		return "https://github.com/advisories/" + id
	case strings.HasPrefix(id, "GO-"):
		return "https://pkg.go.dev/vuln/" + id
	}
	return "https://nvd.nist.gov/vuln/detail/" + id
}

func formatSARIF(r *types.UpdateReport, w io.Writer) error {
	type sarifMessage struct {
		Text string `json:"text"`
	}
	type sarifShortDesc struct {
		Text string `json:"text"`
	}
	type sarifRuleProperties struct {
		Severity string `json:"severity"`
	}
	type sarifResultProperties struct {
		Pinned      bool   `json:"pinned"`
		PackageType string `json:"packageType,omitempty"`
	}
	type sarifRule struct {
		ID               string              `json:"id"`
		ShortDescription sarifShortDesc      `json:"shortDescription"`
		HelpURI          string              `json:"helpUri"`
		Properties       sarifRuleProperties `json:"properties"`
	}
	type sarifDriver struct {
		Name    string      `json:"name"`
		Version string      `json:"version"`
		Rules   []sarifRule `json:"rules"`
	}
	type sarifTool struct {
		Driver sarifDriver `json:"driver"`
	}
	type sarifRegion struct {
		StartLine int `json:"startLine"`
	}
	type sarifArtifactLocation struct {
		URI string `json:"uri"`
	}
	type sarifPhysicalLocation struct {
		ArtifactLocation sarifArtifactLocation `json:"artifactLocation"`
		Region           sarifRegion           `json:"region"`
	}
	type sarifLocation struct {
		PhysicalLocation sarifPhysicalLocation `json:"physicalLocation"`
	}
	type sarifResult struct {
		RuleID     string                `json:"ruleId"`
		Level      string                `json:"level"`
		Message    sarifMessage          `json:"message"`
		Locations  []sarifLocation       `json:"locations"`
		Properties sarifResultProperties `json:"properties"`
	}
	type sarifRun struct {
		Tool    sarifTool     `json:"tool"`
		Results []sarifResult `json:"results"`
	}
	type sarifDoc struct {
		Schema  string     `json:"$schema"`
		Version string     `json:"version"`
		Runs    []sarifRun `json:"runs"`
	}

	rules := make([]sarifRule, 0)
	results := make([]sarifResult, 0)

	// One rule per unique CVE ID.
	seen := map[string]bool{}
	for _, p := range r.Packages {
		for _, cve := range p.CVEs {
			if !seen[cve] {
				seen[cve] = true
				rules = append(rules, sarifRule{
					ID:               cve,
					ShortDescription: sarifShortDesc{Text: fmt.Sprintf("%s in %s", cve, p.Package)},
					HelpURI:          advisoryURL(cve),
					Properties:       sarifRuleProperties{Severity: p.Severity},
				})
			}
			msg := fmt.Sprintf("%s@%s: %s (%s)", p.Package, p.CurrentVersion, cve, p.Severity)
			if fixes := p.Fixes[cve]; len(fixes) > 0 {
				msg += ", fixed in " + strings.Join(fixes, ", ")
			}
			if p.Pinned {
				msg += " [pinned]"
			}
			if len(p.Archs) > 0 {
				msg += " [" + strings.Join(p.Archs, ", ") + "]"
			}
			results = append(results, sarifResult{
				RuleID:  cve,
				Level:   sarifLevel(p.Severity),
				Message: sarifMessage{Text: msg},
				Locations: []sarifLocation{{
					PhysicalLocation: sarifPhysicalLocation{
						ArtifactLocation: sarifArtifactLocation{URI: "nimpack.yaml"},
						Region:           sarifRegion{StartLine: 1},
					},
				}},
				Properties: sarifResultProperties{Pinned: p.Pinned, PackageType: p.Type},
			})
		}
	}

	doc := sarifDoc{
		Schema:  "https://raw.githubusercontent.com/oasis-tcs/sarif-spec/master/Schemata/sarif-schema-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{Driver: sarifDriver{
				Name:    "nimbopacks/grype",
				Version: "dev",
				Rules:   rules,
			}},
			Results: results,
		}},
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

package update

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

func makeReport(pkgs ...types.PackageUpdate) *types.UpdateReport {
	r := &types.UpdateReport{
		CheckedAt: time.Date(2026, 4, 9, 12, 0, 0, 0, time.UTC),
		Packages:  pkgs,
	}
	for _, p := range pkgs {
		switch strings.ToLower(p.Severity) {
		case "critical":
			r.HasCritical = true
		case "high":
			r.HasHigh = true
		}
	}
	if len(pkgs) == 0 {
		r.Summary = "No CVEs found"
	} else {
		r.Summary = "CVEs found"
	}
	return r
}

func TestFormatText_NoCVEs(t *testing.T) {
	var buf bytes.Buffer
	if err := Format(makeReport(), "text", &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "No CVEs found") {
		t.Errorf("want 'No CVEs found', got:\n%s", got)
	}
}

func TestFormatText_WithCVEs(t *testing.T) {
	pkg := types.PackageUpdate{
		Package:        "openssl",
		CurrentVersion: "3.1.4-r0",
		LatestVersion:  "3.1.5-r0",
		CVEs:           []string{"CVE-2024-1234"},
		Severity:       "High",
	}
	var buf bytes.Buffer
	if err := Format(makeReport(pkg), "text", &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "openssl") {
		t.Errorf("expected package name in output:\n%s", got)
	}
	if !strings.Contains(got, "CVE-2024-1234") {
		t.Errorf("expected CVE ID in output:\n%s", got)
	}
	if !strings.Contains(got, "HIGH") {
		t.Errorf("expected severity in output:\n%s", got)
	}
	if !strings.Contains(got, "nimbopacks build") {
		t.Errorf("expected remediation hint in output:\n%s", got)
	}
}

func TestFormatJSON_Valid(t *testing.T) {
	pkg := types.PackageUpdate{
		Package:  "curl",
		Severity: "Critical",
		CVEs:     []string{"CVE-2024-9999"},
	}
	var buf bytes.Buffer
	if err := Format(makeReport(pkg), "json", &buf); err != nil {
		t.Fatal(err)
	}
	var out types.UpdateReport
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, buf.String())
	}
	if len(out.Packages) != 1 || out.Packages[0].Package != "curl" {
		t.Errorf("unexpected packages: %v", out.Packages)
	}
}

func TestFormatTable_Headers(t *testing.T) {
	pkg := types.PackageUpdate{
		Package:        "zlib",
		CurrentVersion: "1.2.11-r0",
		Severity:       "Medium",
		CVEs:           []string{"CVE-2024-5555"},
	}
	var buf bytes.Buffer
	if err := Format(makeReport(pkg), "table", &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, col := range []string{"PACKAGE", "VERSION", "SEVERITY", "CVE"} {
		if !strings.Contains(got, col) {
			t.Errorf("table missing column %q:\n%s", col, got)
		}
	}
	if !strings.Contains(got, "zlib") {
		t.Errorf("table missing package name:\n%s", got)
	}
}

func TestFormatSARIF_Structure(t *testing.T) {
	pkg := types.PackageUpdate{
		Package:  "libssl",
		Severity: "High",
		CVEs:     []string{"CVE-2024-7777"},
	}
	var buf bytes.Buffer
	if err := Format(makeReport(pkg), "sarif", &buf); err != nil {
		t.Fatal(err)
	}

	var out map[string]any
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("SARIF is not valid JSON: %v", err)
	}
	if out["version"] != "2.1.0" {
		t.Errorf("SARIF version: got %v", out["version"])
	}
	runs, ok := out["runs"].([]any)
	if !ok || len(runs) == 0 {
		t.Fatal("SARIF missing runs")
	}
}

func TestFormatText_FlagsPinned(t *testing.T) {
	pkg := types.PackageUpdate{
		Package:        "openssl",
		CurrentVersion: "3.1.4-r0",
		CVEs:           []string{"CVE-2024-1234"},
		Severity:       "Critical",
		Pinned:         true,
	}
	var buf bytes.Buffer
	if err := Format(makeReport(pkg), "text", &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "openssl") || !strings.Contains(got, "CVE-2024-1234") {
		t.Errorf("pinned finding must still be reported, not hidden:\n%s", got)
	}
	if !strings.Contains(got, "PINNED") {
		t.Errorf("expected pinned flag in text output:\n%s", got)
	}
}

func TestFormatTable_FlagsPinned(t *testing.T) {
	pkg := types.PackageUpdate{
		Package:  "openssl",
		Severity: "Critical",
		CVEs:     []string{"CVE-2024-1234"},
		Pinned:   true,
	}
	var buf bytes.Buffer
	if err := Format(makeReport(pkg), "table", &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "PINNED") {
		t.Errorf("table missing PINNED column:\n%s", got)
	}
	if !strings.Contains(got, "yes") {
		t.Errorf("expected pinned row marked yes:\n%s", got)
	}
}

func TestFormatSARIF_FlagsPinned(t *testing.T) {
	pkg := types.PackageUpdate{
		Package:  "openssl",
		Severity: "Critical",
		CVEs:     []string{"CVE-2024-1234"},
		Pinned:   true,
	}
	var buf bytes.Buffer
	if err := Format(makeReport(pkg), "sarif", &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"pinned": true`) {
		t.Errorf("expected pinned property in SARIF output:\n%s", buf.String())
	}
}

func TestFormatJSON_IncludesPinned(t *testing.T) {
	pkg := types.PackageUpdate{Package: "openssl", Severity: "Critical", Pinned: true}
	var buf bytes.Buffer
	if err := Format(makeReport(pkg), "json", &buf); err != nil {
		t.Fatal(err)
	}
	var out types.UpdateReport
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Packages) != 1 || !out.Packages[0].Pinned {
		t.Errorf("expected pinned=true in JSON output: %+v", out.Packages)
	}
}

func TestFormat_UnknownFormat(t *testing.T) {
	var buf bytes.Buffer
	err := Format(makeReport(), "xml", &buf)
	if err == nil {
		t.Error("expected error for unknown format")
	}
}

func TestFormatTable_FixPerCVE(t *testing.T) {
	cases := []struct {
		name   string
		latest string
		cves   []string
		fixes  map[string][]string
		want   string
	}{
		{"common fix", "2", []string{"GO-1", "GO-2"}, map[string][]string{"GO-1": {"2"}, "GO-2": {"2"}}, "GO-1, GO-2  2  "},
		{"one unfixed", "", []string{"GO-1", "GO-2"}, map[string][]string{"GO-1": {"2"}}, "GO-1, GO-2  GO-1: 2; GO-2: none  "},
		{"different fixes", "", []string{"GO-1", "GO-2"}, map[string][]string{"GO-1": {"2"}, "GO-2": {"3", "4"}}, "GO-1, GO-2  GO-1: 2; GO-2: 3, 4  "},
		{"same release lines", "", []string{"GO-1", "GO-2"}, map[string][]string{"GO-1": {"2", "3"}, "GO-2": {"2", "3"}}, "GO-1, GO-2  2, 3  "},
		{"none fixed", "", []string{"GO-1", "GO-2"}, nil, "GO-1, GO-2  -  "},
		{"fix is the current version", "1", []string{"GO-1"}, nil, "GO-1  -  "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkg := types.PackageUpdate{Package: "lib", CurrentVersion: "1", LatestVersion: tc.latest, Severity: "High", CVEs: tc.cves, Fixes: tc.fixes}
			var buf bytes.Buffer
			if err := Format(makeReport(pkg), "table", &buf); err != nil {
				t.Fatal(err)
			}
			// Column padding depends on the header, so compare single-spaced.
			squeeze := func(s string) string { return strings.Join(strings.Fields(s), " ") }
			if got := squeeze(buf.String()); !strings.Contains(got, squeeze("HIGH "+tc.want+" -")) {
				t.Errorf("want %q in:\n%s", tc.want, buf.String())
			}
		})
	}
}

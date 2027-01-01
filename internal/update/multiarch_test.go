package update

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func grypeJSON(id, severity, version string) string {
	return `{"matches":[{"vulnerability":{"id":"` + id + `","severity":"` + severity + `"},"artifact":{"name":"openssl","version":"` + version + `"}}]}`
}

// scan runs Check over sbom files with grype replaced by canned output.
func scan(t *testing.T, results map[string]string, order ...string) (text string, failsHigh bool, archs [][]string) {
	t.Helper()
	orig := execGrype
	t.Cleanup(func() { execGrype = orig })
	execGrype = func(_ context.Context, _ string, args, _ []string) ([]byte, error) {
		return []byte(results[filepath.Base(strings.TrimPrefix(args[0], "sbom:"))]), nil
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nimpack.yaml"), []byte("project: {name: a, version: 1.0.0}\nbuild: {pack: go}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := Check(t.Context(), CheckOptions{SourceDir: dir, SBOMPaths: order})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, format := range []string{"text", "table", "sarif"} {
		if err := Format(report, format, &buf); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range report.Packages {
		archs = append(archs, p.Archs)
	}
	return buf.String(), MeetsThreshold(report, "high"), archs
}

func TestCheck_WorstSeverityAcrossArchs(t *testing.T) {
	const x, a = "sbom-x86_64.spdx.json", "sbom-aarch64.spdx.json"
	low, critical := grypeJSON("CVE-1", "Low", "1"), grypeJSON("CVE-2", "Critical", "1")

	// The bad arch must fail the check wherever it is in the list.
	for _, results := range []map[string]string{{x: low, a: critical}, {x: critical, a: low}, {x: `{"matches":[]}`, a: critical}} {
		if _, fails, _ := scan(t, results, x, a); !fails {
			t.Errorf("%v: a critical CVE in one arch must meet the threshold", results)
		}
	}

	text, _, archs := scan(t, map[string]string{x: low, a: low}, x, a)
	if len(archs) != 1 || !slices.Equal(archs[0], []string{"x86_64", "aarch64"}) {
		t.Errorf("an identical finding must be listed once with both archs, got %v", archs)
	}
	if strings.Count(text, "x86_64, aarch64") != 3 {
		t.Errorf("text, table and sarif must all name the archs:\n%s", text)
	}

	text, _, archs = scan(t, map[string]string{x: low}, x)
	if archs[0] != nil || strings.Contains(text, "x86_64") {
		t.Errorf("a single SBOM must stay unlabelled:\n%s", text)
	}
}

func TestSBOMLabel(t *testing.T) {
	for path, want := range map[string]string{"out/sbom-aarch64.spdx.json": "aarch64", "x/custom.json": "custom.json"} {
		if got := sbomLabel(path); got != want {
			t.Errorf("sbomLabel(%q) = %q, want %q", path, got, want)
		}
	}
}

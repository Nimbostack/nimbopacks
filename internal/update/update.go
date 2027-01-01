package update

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Nimbostack/nimbopacks/internal/config"
	"github.com/Nimbostack/nimbopacks/internal/pipeline"
	"github.com/Nimbostack/nimbopacks/internal/source"
	"github.com/Nimbostack/nimbopacks/internal/types"
	"github.com/Nimbostack/nimbopacks/pkg/backend"
)

// CheckOptions configures a CVE scan run.
type CheckOptions struct {
	// SourceDir is the project root (where nimpack.yaml lives).
	SourceDir string

	// ConfigPath overrides the default nimpack.yaml path.
	ConfigPath string

	// SBOMPaths, if set, skips the build step and scans these SBOMs directly.
	SBOMPaths []string

	// GrypeConfig overrides the grype policy file path.
	// Priority: this field > update.grype_config in nimpack.yaml > grype's default discovery (.grype.yaml in project root).
	// The NIMBOPACKS_GRYPE_CONFIG env var is resolved by the caller before populating this field.
	GrypeConfig string

	// DBCachePath overrides GRYPE_DB_CACHE_DIR.
	DBCachePath string

	// BackendName selects the build backend ("wolfi", or "" for auto-select).
	BackendName string

	// Runner is the --runner build sandbox, passed through to the backend.
	Runner string

	// Archs and Source are passed through to the build.
	Archs  []string
	Source source.Policy
}

// Check runs a CVE scan and returns a structured report.
// If opts.SBOMPath is set, the build step is skipped.
// Otherwise, the image is built first and the resulting SBOM or OCI tarball is scanned.
func Check(ctx context.Context, opts CheckOptions) (*types.UpdateReport, error) {
	// Load nimpack.yaml to get pinned packages and grype config.
	cfg, err := config.Load(opts.SourceDir, opts.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	if cfg == nil {
		return nil, fmt.Errorf("nimpack.yaml not found in %s", opts.SourceDir)
	}
	if err := config.ValidateProject(opts.SourceDir, cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	// Resolve grype config path (CLI flag > yaml field > default discovery by grype).
	grypeConfig := opts.GrypeConfig
	if grypeConfig == "" {
		grypeConfig = cfg.Update.GrypeConfig
	}

	// Resolve scan inputs: one per architecture.
	var inputs []ScanInput
	if len(opts.SBOMPaths) > 0 {
		for _, path := range opts.SBOMPaths {
			inputs = append(inputs, ScanInput{Type: ScanSBOM, Path: path, Arch: sbomLabel(path)})
		}
	} else {
		imgResult, err := buildForScan(ctx, opts)
		if err != nil {
			return nil, err
		}
		inputs, err = resolveScanInputs(imgResult)
		if err != nil {
			return nil, err
		}
	}

	// Run grype.
	reports := make([]*types.UpdateReport, 0, len(inputs))
	labels := make([]string, 0, len(inputs))
	for _, input := range inputs {
		matches, err := RunGrype(ctx, input, grypeConfig, opts.DBCachePath)
		if err != nil {
			return nil, fmt.Errorf("grype scan of %s: %w", input.Path, err)
		}
		reports = append(reports, buildReport(matches, cfg.Update.Pinned))
		labels = append(labels, input.Arch)
	}
	return mergeReports(reports, labels), nil
}

// sbomLabel names an SBOM given with --sbom: the arch in apko's
// sbom-<arch>.spdx.json, or the file name for any other file.
func sbomLabel(path string) string {
	base := filepath.Base(path)
	if rest, ok := strings.CutPrefix(base, "sbom-"); ok {
		if arch, ok := strings.CutSuffix(rest, ".spdx.json"); ok {
			return arch
		}
	}
	return base
}

// mergeReports combines one report per architecture. A finding that is
// identical in several is listed once with all their labels; one that differs
// (another version, or another set of CVEs) keeps its own entry. A single
// report is returned unlabelled.
func mergeReports(reports []*types.UpdateReport, labels []string) *types.UpdateReport {
	if len(reports) == 1 {
		return reports[0]
	}
	merged := &types.UpdateReport{CheckedAt: time.Now()}
	byFinding := map[string]int{}
	for i, r := range reports {
		merged.HasCritical = merged.HasCritical || r.HasCritical
		merged.HasHigh = merged.HasHigh || r.HasHigh
		for _, p := range r.Packages {
			cves := slices.Sorted(slices.Values(p.CVEs))
			key := strings.Join(append([]string{p.Package, p.CurrentVersion, p.LatestVersion, p.Severity}, cves...), "\x00")
			if at, ok := byFinding[key]; ok {
				merged.Packages[at].Archs = append(merged.Packages[at].Archs, labels[i])
				continue
			}
			p.Archs = []string{labels[i]}
			byFinding[key] = len(merged.Packages)
			merged.Packages = append(merged.Packages, p)
		}
	}
	merged.Summary = summarize(merged.Packages)
	return merged
}

// buildForScan calls pipeline.Build and returns the image result.
func buildForScan(ctx context.Context, opts CheckOptions) (*backend.ImageResult, error) {
	buildOpts := pipeline.BuildOptions{
		SourceDir:   opts.SourceDir,
		ConfigPath:  opts.ConfigPath,
		BackendName: opts.BackendName,
		Runner:      opts.Runner,
		Archs:       opts.Archs,
		Source:      opts.Source,
	}
	imgResult, err := pipeline.Build(ctx, buildOpts)
	if err != nil {
		return nil, fmt.Errorf("build: %w", err)
	}
	return imgResult, nil
}

// resolveScanInputs picks the grype inputs from the build result: every
// architecture's SBOM when the backend produced them, else the OCI archive.
func resolveScanInputs(img *backend.ImageResult) ([]ScanInput, error) {
	var inputs []ScanInput
	for _, s := range img.SBOMs {
		inputs = append(inputs, ScanInput{Type: ScanSBOM, Path: s.Path, Arch: s.Arch})
	}
	if len(inputs) > 0 {
		return inputs, nil
	}
	if img.SBOMPath != "" { // A backend that predates SBOMs.
		return []ScanInput{{Type: ScanSBOM, Path: img.SBOMPath}}, nil
	}
	if img.TarballPath != "" {
		return []ScanInput{{Type: ScanOCIArchive, Path: img.TarballPath}}, nil
	}
	return nil, errors.New("no scannable artifact from build: neither SBOM nor OCI tarball found in build result")
}

// buildReport groups grype matches by package and produces an UpdateReport.
// Matches for the same package+version are merged; the worst severity wins.
func buildReport(matches []GrypeMatch, pinned []string) *types.UpdateReport {
	type key struct{ name, version string }
	grouped := map[key]*types.PackageUpdate{}
	// Track CVE IDs already recorded per package — grype can emit the same
	// match more than once when a package appears multiple times in the SBOM.
	seenCVE := map[key]map[string]bool{}
	var order []key

	for _, m := range matches {
		k := key{m.Artifact.Name, m.Artifact.Version}
		p, exists := grouped[k]
		if !exists {
			fix := ""
			if len(m.Vulnerability.Fix.Versions) > 0 {
				fix = m.Vulnerability.Fix.Versions[0]
			}
			p = &types.PackageUpdate{
				Package:        m.Artifact.Name,
				CurrentVersion: m.Artifact.Version,
				LatestVersion:  fix,
				UpdatedAt:      time.Now(),
				Pinned:         isPinned(m.Artifact.Name, m.Artifact.Version, pinned),
			}
			grouped[k] = p
			seenCVE[k] = map[string]bool{}
			order = append(order, k)
		}
		if !seenCVE[k][m.Vulnerability.ID] {
			seenCVE[k][m.Vulnerability.ID] = true
			p.CVEs = append(p.CVEs, m.Vulnerability.ID)
		}
		if severityRank(m.Vulnerability.Severity) > severityRank(p.Severity) {
			p.Severity = m.Vulnerability.Severity
		}
	}

	report := &types.UpdateReport{
		CheckedAt: time.Now(),
	}
	for _, k := range order {
		pkg := *grouped[k]
		report.Packages = append(report.Packages, pkg)
		switch strings.ToLower(pkg.Severity) {
		case "critical":
			report.HasCritical = true
			report.HasHigh = true
		case "high":
			report.HasHigh = true
		}
	}

	report.Summary = summarize(report.Packages)
	return report
}

func summarize(pkgs []types.PackageUpdate) string {
	if len(pkgs) == 0 {
		return "No CVEs found"
	}
	return fmt.Sprintf("%d CVE(s) found across %d package(s)", countCVEs(pkgs), len(pkgs))
}

func countCVEs(pkgs []types.PackageUpdate) int {
	n := 0
	for _, p := range pkgs {
		n += len(p.CVEs)
	}
	return n
}

// severityRank returns a numeric rank for severity comparison. Higher = more severe.
func severityRank(s string) int {
	switch strings.ToLower(s) {
	case "critical":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	case "negligible":
		return 0
	default:
		return -1
	}
}

// isPinned reports whether pkg@version appears in the pinned list.
// "openssl=3.1.4-r0" pins a specific version.
// "openssl" (no version) pins all versions.
func isPinned(pkg, version string, pinned []string) bool {
	for _, p := range pinned {
		parts := strings.SplitN(p, "=", 2)
		if parts[0] != pkg {
			continue
		}
		if len(parts) == 1 {
			return true
		}
		if parts[1] == version {
			return true
		}
	}
	return false
}

// validFailOnValues are the recognised --fail-on / update.pinned threshold values.
var validFailOnValues = map[string]bool{
	"none":     true,
	"low":      true,
	"medium":   true,
	"high":     true,
	"critical": true,
}

// ValidFailOn reports whether failOn is a recognised --fail-on value.
// An unrecognised value (e.g. a typo) must be rejected by the caller rather
// than silently passed to MeetsThreshold, where severityRank's -1 fallback
// would make every finding clear the threshold.
func ValidFailOn(failOn string) bool {
	return validFailOnValues[strings.ToLower(failOn)]
}

// MeetsThreshold reports whether the report has CVEs at or above the failOn severity.
// failOn values: "critical", "high", "medium", "low", "none". Callers must validate
// failOn with ValidFailOn first; an unrecognised value is never passed here.
//
// A pinned package counts like any other. `update.pinned` records that the operator is
// deliberately holding a version; it is not a vulnerability waiver, and treating it as
// one would make this tool a CVE-suppression mechanism of its own — which the standing
// rule forbids (suppression is grype's job, through .grype.yaml and an OpenVEX
// justification). The pin still shows on the finding in every format, so the reader can
// see why the version is held, and the gate still refuses to pass over a critical CVE.
func MeetsThreshold(report *types.UpdateReport, failOn string) bool {
	if strings.ToLower(failOn) == "none" {
		return false
	}
	threshold := severityRank(failOn)
	for _, p := range report.Packages {
		if severityRank(p.Severity) >= threshold {
			return true
		}
	}
	return false
}

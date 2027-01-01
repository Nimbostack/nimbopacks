package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

	// SBOMPaths and ImagePaths, if either is set, skip the build step and are
	// scanned directly.
	SBOMPaths  []string
	ImagePaths []string

	// GrypeConfig overrides the grype policy file path. Here it is relative to
	// the current directory; update.grype_config is relative to SourceDir.
	// Priority: this field > update.grype_config in nimpack.yaml > .grype.yaml in the project root > the user's own grype configuration.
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
// Unless opts names SBOMs or images to scan, the image is built first.
//
// Both the SBOM and the image itself are scanned, because neither covers the
// other (ADR-0007): apko's SBOM lists only APK packages, not the libraries
// inside the application, and grype does not recognize Wolfi's glibc in an
// image, where it lacks the CPE that the SBOM declares.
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

	tmpDir, err := os.MkdirTemp("", "nimbopacks-scan-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	// Before the build, so that a bad policy fails early and a build cannot
	// change it.
	policy, ignored, err := resolvePolicy(opts.SourceDir, opts.GrypeConfig, cfg.Update.GrypeConfig, tmpDir)
	if err != nil {
		return nil, fmt.Errorf("grype policy: %w", err)
	}
	if len(ignored) > 0 {
		fmt.Fprintf(os.Stderr, "warning: ignored in the project's grype policy, which may only choose which findings count: %s\n", strings.Join(ignored, ", "))
	}
	// An empty directory: grype would read a configuration from the project.
	grypeDir := filepath.Join(tmpDir, "cwd")
	if err := os.Mkdir(grypeDir, 0o700); err != nil {
		return nil, err
	}
	grype := GrypeOptions{Dir: grypeDir, Config: policy, DBCachePath: opts.DBCachePath}

	sboms, images := opts.SBOMPaths, opts.ImagePaths
	if len(sboms) == 0 && len(images) == 0 {
		imgResult, err := buildForScan(ctx, opts)
		if err != nil {
			return nil, err
		}
		if sboms, images, err = artifacts(imgResult); err != nil {
			return nil, err
		}
	}

	inputs, err := scanInputs(sboms, images, tmpDir)
	if err != nil {
		return nil, err
	}
	for _, w := range coverageWarnings(inputs) {
		fmt.Fprintln(os.Stderr, "warning: "+w)
	}

	// Any failed scan fails the command: the others must not pass for a whole.
	var labels []string
	matches := map[string][]GrypeMatch{}
	for _, input := range inputs {
		found, err := RunGrype(ctx, input, grype)
		if err != nil {
			return nil, fmt.Errorf("grype scan of %s: %w", input.Path, err)
		}
		if _, seen := matches[input.Arch]; !seen {
			labels = append(labels, input.Arch)
		}
		matches[input.Arch] = append(matches[input.Arch], found...)
	}
	reports := make([]*types.UpdateReport, 0, len(labels))
	for _, l := range labels {
		reports = append(reports, buildReport(matches[l], cfg.Update.Pinned))
	}
	return mergeReports(reports, labels), nil
}

// scanInputs lists what grype scans: the SBOMs, then every architecture of
// every image.
func scanInputs(sboms, images []string, tmpDir string) ([]ScanInput, error) {
	var inputs []ScanInput
	for _, path := range sboms {
		inputs = append(inputs, ScanInput{Type: ScanSBOM, Path: path, Arch: sbomLabel(path)})
	}
	for i, path := range images {
		dir := filepath.Join(tmpDir, strconv.Itoa(i))
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, err
		}
		split, err := splitImage(path, dir)
		if err != nil {
			return nil, fmt.Errorf("reading image %s: %w", path, err)
		}
		inputs = append(inputs, split...)
	}
	return inputs, nil
}

// coverageWarnings says what a partial set of inputs leaves unscanned.
func coverageWarnings(inputs []ScanInput) []string {
	sboms, images := map[string]bool{}, map[string]bool{}
	named := true // whether every SBOM's file name says which arch it is for
	for _, in := range inputs {
		if in.Type == ScanSBOM {
			sboms[in.Arch] = true
			named = named && slices.Contains(types.Archs, in.Arch)
		} else {
			images[in.Arch] = true
		}
	}
	const (
		noImage = "libraries inside the application are not scanned; add --image <image.tar>"
		noSBOM  = "some system packages, such as glibc, are not scanned; add --sbom <sbom-<arch>.spdx.json>"
	)
	switch {
	case len(images) == 0:
		return []string{noImage}
	case len(sboms) == 0:
		return []string{noSBOM}
	case !named:
		return nil
	}
	var warnings []string
	for _, arch := range types.Archs {
		switch {
		case sboms[arch] && !images[arch]:
			warnings = append(warnings, arch+": "+noImage)
		case images[arch] && !sboms[arch]:
			warnings = append(warnings, arch+": "+noSBOM)
		}
	}
	return warnings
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
			for i, c := range cves {
				cves[i] = c + "=" + strings.Join(p.Fixes[c], ",")
			}
			key := strings.Join(append([]string{p.Type, p.Package, p.CurrentVersion, p.Severity}, cves...), "\x00")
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

// artifacts returns the files of a build to scan.
func artifacts(img *backend.ImageResult) (sboms, images []string, err error) {
	for _, s := range img.SBOMs {
		sboms = append(sboms, s.Path)
	}
	if len(sboms) == 0 && img.SBOMPath != "" { // A backend that predates SBOMs.
		sboms = []string{img.SBOMPath}
	}
	if img.TarballPath == "" {
		return nil, nil, errors.New("the build returned no image tarball to scan")
	}
	return sboms, []string{img.TarballPath}, nil
}

// buildReport groups grype matches by package and produces an UpdateReport.
// Matches for the same package+version are merged; the worst severity wins.
func buildReport(matches []GrypeMatch, pinned []string) *types.UpdateReport {
	type key struct{ typ, name, version string }
	grouped := map[key]*types.PackageUpdate{}
	// Track CVE IDs already recorded per package — grype can emit the same
	// match more than once when a package appears multiple times in the SBOM.
	seenCVE := map[key]map[string]bool{}
	var order []key

	for _, m := range matches {
		if isSystemPackage(m.Artifact.Type) {
			// The two scans can disagree on the type of the same package.
			m.Artifact.Type = "apk"
		}
		k := key{m.Artifact.Type, m.Artifact.Name, m.Artifact.Version}
		p, exists := grouped[k]
		if !exists {
			p = &types.PackageUpdate{
				Package:        m.Artifact.Name,
				Type:           m.Artifact.Type,
				CurrentVersion: m.Artifact.Version,
				UpdatedAt:      time.Now(),
				Pinned:         isSystemPackage(m.Artifact.Type) && isPinned(m.Artifact.Name, m.Artifact.Version, pinned),
			}
			grouped[k] = p
			seenCVE[k] = map[string]bool{}
			order = append(order, k)
		}
		if !seenCVE[k][m.Vulnerability.ID] {
			seenCVE[k][m.Vulnerability.ID] = true
			p.CVEs = append(p.CVEs, m.Vulnerability.ID)
		}
		for _, v := range m.Vulnerability.Fix.Versions {
			if p.Fixes == nil {
				p.Fixes = map[string][]string{}
			}
			if !slices.Contains(p.Fixes[m.Vulnerability.ID], v) {
				p.Fixes[m.Vulnerability.ID] = append(p.Fixes[m.Vulnerability.ID], v)
			}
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
		pkg.LatestVersion = commonFix(pkg)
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

// commonFix returns the version that fixes every CVE of p, if there is exactly
// one candidate. Otherwise picking one could name the wrong release line.
func commonFix(p types.PackageUpdate) string {
	versions := fixVersions(p)
	if len(versions) != 1 || len(p.Fixes) != len(p.CVEs) {
		return ""
	}
	return versions[0]
}

// fixVersions lists each version that fixes some CVE of p once, in order.
func fixVersions(p types.PackageUpdate) []string {
	var versions []string
	for _, cve := range p.CVEs {
		for _, v := range p.Fixes[cve] {
			if !slices.Contains(versions, v) {
				versions = append(versions, v)
			}
		}
	}
	return versions
}

// isSystemPackage reports whether a package comes from Wolfi, so that a
// rebuild can fix it. grype gives no type to some of the upstream projects
// that apko's SBOM lists beside its APKs, such as zlib.
func isSystemPackage(grypeType string) bool {
	return grypeType == "apk" || grypeType == ""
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

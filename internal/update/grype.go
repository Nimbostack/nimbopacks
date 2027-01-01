// Package update implements the CVE scanning workflow for nimbopacks.
// It orchestrates grype invocation, report building, and output formatting.
package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Nimbostack/nimbopacks/internal/toolchain"
	"github.com/Nimbostack/nimbopacks/internal/toolenv"
)

// ScanType identifies the kind of input to pass to grype.
type ScanType string

const (
	ScanSBOM          ScanType = "sbom"
	ScanDockerArchive ScanType = "docker-archive"
)

// ScanInput describes what grype should scan.
type ScanInput struct {
	Type ScanType
	Path string
	Arch string // label for reports; not passed to grype
}

// String returns the grype-format target string (e.g. "sbom:/path/to/sbom.json").
func (s ScanInput) String() string {
	return string(s.Type) + ":" + s.Path
}

// GrypeOutput is the top-level structure of grype's JSON output.
type GrypeOutput struct {
	Matches []GrypeMatch `json:"matches"`
}

// GrypeMatch is one vulnerability-package pairing from grype.
type GrypeMatch struct {
	Vulnerability GrypeVulnerability `json:"vulnerability"`
	Artifact      GrypeArtifact      `json:"artifact"`
}

// GrypeVulnerability holds CVE metadata from grype.
type GrypeVulnerability struct {
	ID          string   `json:"id"`
	Severity    string   `json:"severity"`
	Description string   `json:"description"`
	Fix         GrypeFix `json:"fix"`
}

// GrypeFix describes the available fix for a vulnerability.
type GrypeFix struct {
	Versions []string `json:"versions"`
	State    string   `json:"state"` // "fixed", "not-fixed", "wont-fix", "unknown"
}

// GrypeArtifact is the package affected by the vulnerability.
type GrypeArtifact struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Type    string `json:"type"` // "apk", "deb", "rpm", etc.
}

// execGrype runs grype in dir. Overridden in tests.
var execGrype = func(ctx context.Context, dir string, args, env []string) ([]byte, error) {
	grype := grypePath()
	if grype == "" {
		return nil, errors.New("grype not found; run `nimbopacks toolchain install`")
	}
	cmd := exec.CommandContext(ctx, grype, args...) // #nosec G204 -- grype is the managed or PATH grype binary; args go to execve, not a shell
	cmd.Dir = dir
	cmd.Env = toolenv.Scan(env...)
	return cmd.Output()
}

// grypePath resolves the grype binary: managed toolchain first, then PATH.
func grypePath() string {
	managed := filepath.Join(toolchain.BinDir(), "grype")
	if _, err := os.Stat(managed); err == nil {
		return managed
	}
	if path, err := exec.LookPath("grype"); err == nil {
		return path
	}
	return ""
}

// GrypeOptions says how to run grype. Relative paths are relative to the
// current directory.
type GrypeOptions struct {
	// Dir is the directory grype runs in. grype reads a .grype.yaml there, so
	// it must not be the project (see resolvePolicy).
	Dir string
	// Config is a policy file to use instead of the one grype finds.
	Config string
	// DBCachePath overrides GRYPE_DB_CACHE_DIR.
	DBCachePath string
}

// RunGrype invokes grype against the given scan input and returns the parsed matches.
func RunGrype(ctx context.Context, input ScanInput, opts GrypeOptions) ([]GrypeMatch, error) {
	// grype runs in another directory, so every path must be absolute.
	for _, p := range []*string{&input.Path, &opts.Config, &opts.DBCachePath} {
		if *p == "" {
			continue
		}
		abs, err := filepath.Abs(*p)
		if err != nil {
			return nil, err
		}
		*p = abs
	}

	args := []string{input.String(), "--output", "json"}
	if opts.Config != "" {
		args = append(args, "--config", opts.Config)
	}
	var env []string
	if opts.DBCachePath != "" {
		env = append(env, "GRYPE_DB_CACHE_DIR="+opts.DBCachePath)
	}

	out, runErr := execGrype(ctx, opts.Dir, args, env)
	var result GrypeOutput
	parseErr := json.Unmarshal(out, &result)
	complete := parseErr == nil && result.Matches != nil

	if runErr != nil {
		// A policy with fail-on-severity makes grype exit non-zero after
		// writing a complete report. Anything less is a failed scan, and must
		// never be read as "no CVEs".
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return nil, fmt.Errorf("grype: %w", runErr)
		}
		if !complete {
			return nil, fmt.Errorf("grype: %w: %s", runErr, bytes.TrimSpace(exitErr.Stderr))
		}
		return result.Matches, nil
	}
	if parseErr != nil {
		return nil, fmt.Errorf("parsing grype output: %w", parseErr)
	}
	if !complete {
		return nil, errors.New("grype's output has no list of matches")
	}
	return result.Matches, nil
}

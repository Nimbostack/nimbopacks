// Package wolfi implements the melange + apko build backend.
package wolfi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Nimbostack/nimbopacks/internal/cache"
	"github.com/Nimbostack/nimbopacks/internal/types"
	tlsutil "github.com/Nimbostack/nimbopacks/internal/utils"
	"github.com/Nimbostack/nimbopacks/pkg/backend"
)

func init() {
	backend.Register(&Backend{})
}

// Backend implements the wolfi build strategy.
type Backend struct{}

func (b *Backend) Name() string { return "wolfi" }

func (b *Backend) Available(_ context.Context) (bool, string) {
	// Check for melange.
	if _, err := exec.LookPath("melange"); err != nil {
		// Check if toolchain manager has it.
		managed := toolchainPath("melange")
		if _, err := os.Stat(managed); err != nil {
			return false, "melange not found; run `nimbopacks toolchain install` or install manually"
		}
	}

	// Check for apko.
	if _, err := exec.LookPath("apko"); err != nil {
		managed := toolchainPath("apko")
		if _, err := os.Stat(managed); err != nil {
			return false, "apko not found; run `nimbopacks toolchain install` or install manually"
		}
	}

	return true, "melange + apko available"
}

func (b *Backend) BuildPackage(ctx context.Context, plan *types.BuildPlan, opts backend.BuildOpts) (*backend.BuildResult, error) {
	// Settle the sandbox before anything is written, so a host without
	// bubblewrap fails here rather than after keygen.
	runnerArgs, runnerLabel, err := selectMelangeRunner(opts.Runner)
	if err != nil {
		return nil, err
	}

	workDir := opts.WorkDir
	if workDir == "" {
		workDir, err = cache.NewBuildWorkDir()
		if err != nil {
			return nil, err
		}
	}

	// Write melange.yaml.
	melangePath := filepath.Join(workDir, "melange.yaml")
	if err := writeYAML(melangePath, plan.Melange); err != nil {
		return nil, fmt.Errorf("writing melange config: %w", err)
	}

	// Generate signing key.
	keyPath := filepath.Join(workDir, "melange.rsa")
	if err := runTool(ctx, "melange", "keygen", keyPath); err != nil {
		return nil, fmt.Errorf("melange keygen: %w", err)
	}

	// Build APK.
	packagesDir := filepath.Join(workDir, "packages")
	platform := opts.Platform
	if platform == "" {
		platform = "x86_64"
	}

	args := []string{
		"build", melangePath,
		"--source-dir", opts.SourceDir,
		"--out-dir", packagesDir,
		"--signing-key", keyPath,
		"--arch", platform,
	}

	args = append(args, runnerArgs...)
	// Printed for every build, but only to the log: the runner must not reach
	// anything that affects the image digest (threat-model RUN-1, mitigation 4).
	fmt.Printf("  → Runner: %s\n", runnerLabel)

	if opts.TLS.HasCustomCAs() {
		pemData, err := tlsutil.LoadCACerts(opts.SourceDir, opts.TLS)
		if err != nil {
			return nil, fmt.Errorf("preparing CA certs: %w", err)
		}
		if len(pemData) > 0 {
			const bundleName = ".nimbopacks-ca-bundle.pem"
			hostBundle := filepath.Join(opts.SourceDir, bundleName)
			// 0600: other local users must not read it while the build runs
			// (threat-model TLS-3). The image copies are made 0644 by
			// tlsutil.ImageCACertInstallStep.
			if err := os.WriteFile(hostBundle, pemData, 0o600); err != nil {
				return nil, fmt.Errorf("writing CA bundle into workspace: %w", err)
			}
			defer os.Remove(hostBundle)
			guestBundle := "/home/build/" + bundleName

			envFile := filepath.Join(workDir, "melange.env")
			if err := writeEnvFile(envFile, tlsutil.MelangeEnvVars(guestBundle)); err != nil {
				return nil, fmt.Errorf("writing melange env file: %w", err)
			}
			args = append(args, "--env-file", envFile)

			// If injecting into image, add a pipeline step.
			if opts.TLS.ShouldInjectIntoImage() {
				step := tlsutil.ImageCACertInstallStep(guestBundle)
				if step != nil {
					plan.Melange.Pipeline = append(plan.Melange.Pipeline, *step)
					// Re-write melange.yaml with the extra step.
					if err := writeYAML(melangePath, plan.Melange); err != nil {
						return nil, fmt.Errorf("re-writing melange config with CA cert step: %w", err)
					}
				}
			}
		}
	}

	if err := runTool(ctx, "melange", args...); err != nil {
		return nil, fmt.Errorf("melange build: %w", err)
	}

	return &backend.BuildResult{
		PackagesDir:    packagesDir,
		SigningKeyPath: keyPath,
	}, nil
}

func (b *Backend) AssembleImage(ctx context.Context, plan *types.BuildPlan, buildResult *backend.BuildResult, opts backend.ImageOpts) (*backend.ImageResult, error) {
	workDir := filepath.Dir(buildResult.PackagesDir)

	// Patch the local repo path.
	apkoCfg := plan.Apko
	for i, repo := range apkoCfg.Contents.Repositories {
		if repo == "/home/build/packages" {
			apkoCfg.Contents.Repositories[i] = buildResult.PackagesDir
		}
	}

	// Write apko.yaml.
	apkoPath := filepath.Join(workDir, "apko.yaml")
	if err := writeYAML(apkoPath, apkoCfg); err != nil {
		return nil, fmt.Errorf("writing apko config: %w", err)
	}

	// Determine output.
	outputDir := opts.OutputDir
	if outputDir == "" {
		outputDir = filepath.Join(workDir, "output")
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil { // #nosec G301 -- holds the image tarball and SBOM: build output, not secrets
		return nil, fmt.Errorf("creating output dir: %w", err)
	}

	tag := opts.Tag
	if tag == "" {
		tag = plan.Melange.Package.Name + ":latest"
	}

	tarball := filepath.Join(outputDir, "image.tar")

	// Build image with apko.
	// Since apko v0.27.0, adding a "layering" section to the config enables
	// multi-layer images using the "origin" strategy. Without it, apko
	// produces a single layer (legacy behavior).
	//
	// Reference: https://github.com/chainguard-dev/apko/blob/main/docs/layering.md

	// Pass through layering config from nimpack.yaml into the apko config.
	if opts.Layering != nil {
		apkoCfg.Layering = opts.Layering
		// Budget is non-nil for any config that passed config.Validate; the
		// guard keeps a hand-built ImageOpts from printing a pointer address.
		budget := "unset"
		if opts.Layering.Budget != nil {
			budget = strconv.Itoa(*opts.Layering.Budget)
		}
		fmt.Printf("  → Layering: strategy=%s, budget=%s\n", opts.Layering.Strategy, budget)
	}

	// Re-write apko.yaml with layering config included.
	if err := writeYAML(apkoPath, apkoCfg); err != nil {
		return nil, fmt.Errorf("writing apko config: %w", err)
	}

	fmt.Println("  → Building image with apko...")

	args := []string{
		"build", apkoPath,
		tag, tarball,
	}

	// Constrain apko to the architecture melange actually built.
	// Without --arch, apko attempts every architecture Docker knows about,
	// and Wolfi only publishes x86_64 / arm64 — the rest 404.
	if arch := builtArch(buildResult.PackagesDir); arch != "" {
		args = append(args, "--arch", arch)
	}

	if buildResult.SigningKeyPath != "" {
		args = append(args, "--keyring-append", buildResult.SigningKeyPath+".pub")
	}

	// Direct apko to write SBOMs into the output directory so we can find them.
	args = append(args, "--sbom-path", outputDir)

	if err := runTool(ctx, "apko", args...); err != nil {
		return nil, fmt.Errorf("apko build: %w", err)
	}

	// Find the arch-specific SBOM apko writes as sbom-<arch>.spdx.json.
	// This file contains the complete package list and is what grype needs.
	sbomPath := findApkoSBOM(outputDir)

	result := &backend.ImageResult{
		TarballPath: tarball,
		Tag:         tag,
		SBOMPath:    sbomPath,
	}

	// Push if requested.
	if opts.Push {
		if err := runTool(ctx, "docker", "load", "-i", tarball); err != nil {
			return result, fmt.Errorf("docker load: %w", err)
		}
		if err := runTool(ctx, "docker", "push", tag); err != nil {
			return result, fmt.Errorf("docker push: %w", err)
		}
	}

	return result, nil
}

func (b *Backend) CheckUpdates(_ context.Context, packages []string, _ *types.UpdateConfig) ([]types.PackageUpdate, error) {
	// Query Wolfi APKINDEX for each package.
	// In production this parses the actual APKINDEX.tar.gz.
	var updates []types.PackageUpdate
	for _, pkg := range packages {
		// Placeholder: in a real implementation, compare installed vs latest.
		updates = append(updates, types.PackageUpdate{
			Package:   pkg,
			UpdatedAt: time.Now(),
		})
	}
	return updates, nil
}

// --- Helpers ---

// findApkoSBOM returns the path to the arch-specific SBOM written by apko into dir,
// i.e. "sbom-<arch>.spdx.json". Returns "" if not found.
func findApkoSBOM(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		name := e.Name()
		// apko writes sbom-<arch>.spdx.json and sbom-index.spdx.json.
		// The arch-specific file has the full package inventory.
		if len(name) > 5 && name[:5] == "sbom-" && name != "sbom-index.spdx.json" {
			return filepath.Join(dir, name)
		}
	}
	return ""
}

// builtArch returns the architecture subdirectory created by melange inside
// packagesDir (e.g. "x86_64"), or "" if it cannot be determined.
// apko accepts APK arch names (x86_64, aarch64) for --arch and maps them to OCI
// names (x86_64, arm64) internally, so we can pass this value directly.
func builtArch(packagesDir string) string {
	entries, err := os.ReadDir(packagesDir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() {
			return e.Name()
		}
	}
	return ""
}

// lookPath is exec.LookPath; tests replace it to simulate a host without bwrap.
var lookPath = exec.LookPath

// melangeRunners are the --runner values this backend accepts. The set lives
// here, not in cmd/: bubblewrap and docker are melange runners, and another
// backend would have its own set or none (threat-model RUN-1, mitigation 3).
var melangeRunners = []string{"bubblewrap", "docker"}

// errNoBubblewrap is returned when the default runner is unavailable.
var errNoBubblewrap = errors.New("bubblewrap (bwrap) not found. Install it (for example `apt install bubblewrap`), " +
	"or re-run with --runner docker to build inside a Docker container managed by the host's root daemon: " +
	"that is a weaker isolation boundary, and build.command will run with the daemon's privileges")

// selectMelangeRunner turns the operator's --runner choice into melange
// arguments and a line for the build log.
//
// Docker is never chosen automatically. It used to be the silent fallback
// when bwrap was missing, which swapped an unprivileged user-namespace
// sandbox for a root daemon based on nothing but which binary happened to be
// on PATH (threat-model RUN-1). Now a missing bwrap is an error unless the
// operator asks for docker. The choice is a CLI flag only, never a
// nimpack.yaml field, so a repository cannot pick its own sandbox strength.
func selectMelangeRunner(requested string) (args []string, label string, err error) {
	switch requested {
	case "", "bubblewrap":
		if _, err := lookPath("bwrap"); err != nil {
			return nil, "", errNoBubblewrap
		}
		// melange's default runner; pass nothing so the default stays in force.
		return nil, "bubblewrap", nil
	case "docker":
		return []string{"--runner", "docker"}, "docker (chosen with --runner; weaker isolation than bubblewrap)", nil
	default:
		return nil, "", fmt.Errorf("--runner %q is not supported by the wolfi backend; supported: %s",
			requested, strings.Join(melangeRunners, ", "))
	}
}

// toolchainPath returns the managed binary path.
func toolchainPath(tool string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".nimbopacks", "toolchain", "bin", tool)
}

// runTool executes a tool, checking managed path first.
func runTool(ctx context.Context, name string, args ...string) error {
	// Check managed toolchain first.
	managed := toolchainPath(name)
	if _, err := os.Stat(managed); err == nil {
		name = managed
	}

	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- name is a literal tool name from this file or its managed-toolchain path; args go to execve, not a shell
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// writeEnvFile writes env vars as KEY=VALUE lines for melange's --env-file.
// Keys are sorted so the output is deterministic (reproducible builds).
func writeEnvFile(path string, env map[string]string) error {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, env[k])
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

func writeYAML(path string, v any) error {
	f, err := os.Create(path) // #nosec G304 -- path is built by this package under the per-build work dir
	if err != nil {
		return err
	}
	defer f.Close()
	enc := yaml.NewEncoder(f)
	enc.SetIndent(2)
	return enc.Encode(v)
}

// Package wolfi implements the melange + apko build backend.
package wolfi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/Nimbostack/nimbopacks/internal/cache"
	"github.com/Nimbostack/nimbopacks/internal/push"
	"github.com/Nimbostack/nimbopacks/internal/toolenv"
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
	archs := opts.Archs
	if len(archs) == 0 && opts.Platform != "" {
		archs = []string{opts.Platform}
	}
	if len(archs) == 0 {
		return nil, errors.New("no architecture requested")
	}
	for _, arch := range archs {
		if err := checkEmulation(arch); err != nil {
			return nil, err
		}
	}
	projectDir := opts.ProjectDir
	if projectDir == "" {
		projectDir = opts.SourceDir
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

	// Generate the signing key, shared by every arch of this build. The name
	// carries the archs because apko looks keys up by file name, and a staged
	// build gives it several (ADR-0006 C2).
	keyPath := filepath.Join(workDir, "melange-"+strings.Join(archs, "-")+".rsa")
	if err := runTool(ctx, toolenv.Build(), os.Stdout, "melange", "keygen", keyPath); err != nil {
		return nil, fmt.Errorf("melange keygen: %w", err)
	}

	packagesDir := filepath.Join(workDir, "packages")
	env := maps.Clone(opts.Env)
	if env == nil {
		env = map[string]string{}
	}

	args := []string{
		"build", melangePath,
		"--source-dir", opts.SourceDir,
		"--out-dir", packagesDir,
		"--signing-key", keyPath,
	}

	args = append(args, runnerArgs...)
	// Printed for every build, but only to the log: the runner must not reach
	// anything that affects the image digest (threat-model RUN-1, mitigation 4).
	fmt.Printf("  → Runner: %s\n", runnerLabel)

	if opts.TLS.HasCustomCAs() {
		pemData, err := tlsutil.LoadCACerts(projectDir, opts.TLS)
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

			maps.Copy(env, tlsutil.MelangeEnvVars(guestBundle))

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

	if len(env) > 0 {
		envFile := filepath.Join(workDir, "melange.env")
		if err := writeEnvFile(envFile, env); err != nil {
			return nil, fmt.Errorf("writing melange env file: %w", err)
		}
		args = append(args, "--env-file", envFile)
	}

	for _, arch := range archs {
		fmt.Printf("  → Building package for %s\n", arch)
		if err := runTool(ctx, toolenv.Build(), os.Stdout, "melange", append(slices.Clone(args), "--arch", arch)...); err != nil {
			return nil, fmt.Errorf("melange build (%s): %w", arch, err)
		}
	}

	return &backend.BuildResult{
		PackagesDir:    packagesDir,
		SigningKeyPath: keyPath,
		PublicKeyPaths: []string{keyPath + ".pub"},
		Archs:          archs,
	}, nil
}

// useBuiltPackage points contents at the packages in dir and makes the image
// install exactly the package that was just built. apko enforces the version and
// prefers the tagged repository, which it does not use for unrelated packages.
func useBuiltPackage(contents types.ApkoContents, pkg types.MelangePackage, dir string) types.ApkoContents {
	repo, tag := "@local "+dir, "@local"
	if strings.ContainsFunc(dir, unicode.IsSpace) {
		// apko splits a tagged repository line at whitespace.
		repo, tag = dir, ""
	}
	contents.Repositories = slices.Clone(contents.Repositories)
	for i, r := range contents.Repositories {
		if r == "/home/build/packages" {
			contents.Repositories[i] = repo
		}
	}
	contents.Packages = slices.Clone(contents.Packages)
	for i, name := range contents.Packages {
		if name == pkg.Name {
			contents.Packages[i] = fmt.Sprintf("%s=%s-r%d%s", name, pkg.Version, pkg.Epoch, tag)
		}
	}
	return contents
}

func (b *Backend) AssembleImage(ctx context.Context, plan *types.BuildPlan, buildResult *backend.BuildResult, opts backend.ImageOpts) (*backend.ImageResult, error) {
	if len(buildResult.Archs) == 0 {
		return nil, errors.New("the package build reported no architecture")
	}
	if opts.Push && opts.Tag == "" {
		return nil, errors.New("pushing needs an explicit tag")
	}
	workDir := filepath.Dir(buildResult.PackagesDir)

	apkoCfg := plan.Apko
	apkoCfg.Contents = useBuiltPackage(apkoCfg.Contents, plan.Melange.Package, buildResult.PackagesDir)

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

	// apko's own requests must trust the custom CAs too.
	var caEnv []string
	hostBundle := filepath.Join(workDir, "apko-ca.pem")
	ok, err := tlsutil.WriteHostBundle(hostBundle, opts.ProjectDir, opts.TLS)
	if err != nil {
		return nil, fmt.Errorf("preparing CA certs: %w", err)
	}
	if ok {
		caEnv = append(caEnv, "SSL_CERT_FILE="+hostBundle)
	}

	// Name the architectures melange built. Without --arch, apko attempts every
	// architecture it knows, and Wolfi publishes only x86_64 and aarch64.
	common := []string{"--arch", strings.Join(buildResult.Archs, ",")}
	for _, key := range buildResult.PublicKeyPaths {
		common = append(common, "--keyring-append", key)
	}

	// Start without an earlier build's files, so a stale SBOM cannot be scanned
	// for this image, and a failed build leaves nothing for the next one to take
	// for source (stage.WithoutOutput).
	if err := removeOutputs(outputDir); err != nil {
		return nil, fmt.Errorf("removing an earlier build: %w", err)
	}
	sboms := make([]backend.ArchSBOM, 0, len(buildResult.Archs))
	for _, arch := range buildResult.Archs {
		path := filepath.Join(outputDir, "sbom-"+arch+".spdx.json")
		sboms = append(sboms, backend.ArchSBOM{Arch: arch, Path: path})
	}

	args := append([]string{"build", apkoPath, tag, tarball, "--sbom-path", outputDir}, common...)
	if err := runTool(ctx, toolenv.Build(caEnv...), os.Stdout, "apko", args...); err != nil {
		return nil, errors.Join(fmt.Errorf("apko build: %w", err), removeOutputs(outputDir))
	}
	for _, s := range sboms {
		if _, err := os.Stat(s.Path); err != nil {
			return nil, fmt.Errorf("apko wrote no SBOM for %s: %w", s.Arch, err)
		}
	}
	digest, err := tarballDigest(tarball)
	if err != nil {
		return nil, fmt.Errorf("reading the image digest: %w", err)
	}

	result := &backend.ImageResult{
		TarballPath: tarball,
		Digest:      digest,
		Tag:         tag,
		SBOMs:       sboms,
	}
	if len(sboms) == 1 {
		result.SBOMPath = sboms[0].Path
	} else {
		fmt.Println("  → `docker load` or `podman load` imports each architecture separately, with -amd64 or -arm64 added to the tag")
	}

	if opts.Push {
		fmt.Printf("  → Pushing %s\n", tag)
		tlsConfig, err := tlsutil.NewTLSConfig(opts.ProjectDir, opts.TLS)
		if err != nil {
			return result, fmt.Errorf("preparing CA certs: %w", err)
		}
		// The tarball itself is sent. Assembling the image again could give a
		// different one than the SBOMs describe (ADR-0008).
		if _, err := pushArchive(ctx, tarball, tag, digest, tlsConfig); err != nil {
			return result, fmt.Errorf("pushing the image: %w", err)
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

// removeOutputs removes the image and SBOMs that apko writes to outputDir, for
// every architecture. Other files there are not ours.
func removeOutputs(outputDir string) error {
	names := []string{"image.tar", "sbom-index.spdx.json"}
	for _, arch := range types.Archs {
		names = append(names, "sbom-"+arch+".spdx.json")
	}
	var errs []error
	for _, name := range names {
		if err := os.Remove(filepath.Join(outputDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// pushArchive is push.Archive; tests replace it.
var pushArchive = push.Archive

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

// runTool executes a tool, checking managed path first. env is the tool's whole
// environment, from package toolenv. It is a variable so that tests can
// replace it.
var runTool = func(ctx context.Context, env []string, stdout io.Writer, name string, args ...string) error {
	// Check managed toolchain first.
	managed := toolchainPath(name)
	if _, err := os.Stat(managed); err == nil {
		name = managed
	}

	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- name is a literal tool name from this file or its managed-toolchain path; args go to execve, not a shell
	cmd.Env = append([]string{}, env...)           // never nil, which would inherit everything
	cmd.Stdout = stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// writeEnvFile writes env vars as KEY=VALUE lines for melange's --env-file.
// Keys are sorted so the output is deterministic.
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

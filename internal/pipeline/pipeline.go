// Package pipeline wires detect → plan → build using the backend abstraction.
package pipeline

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/Nimbostack/nimbopacks/internal/cache"
	"github.com/Nimbostack/nimbopacks/internal/config"
	"github.com/Nimbostack/nimbopacks/internal/pack/registry"
	"github.com/Nimbostack/nimbopacks/internal/source"
	"github.com/Nimbostack/nimbopacks/internal/stage"
	"github.com/Nimbostack/nimbopacks/internal/types"
	"github.com/Nimbostack/nimbopacks/pkg/backend"
)

type BuildOptions struct {
	SourceDir   string
	ConfigPath  string
	Tag         string
	OutputDir   string
	Push        bool
	BackendName string // "wolfi", or "" for auto-select
	CACertPath  string // CLI/env override for custom CA cert
	Runner      string // --runner: build sandbox, validated by the backend ("" = backend default)

	Archs  []string      // --arch
	Source source.Policy // --fetch-sandbox and NIMBOPACKS_SOURCE_*

	Stage string   // --stage: "", StagePackages or StageImage
	From  []string // --from: stage directories for StageImage
}

// portsWarning returns the once-per-build stderr message for a config that
// declares image.ports against a backend that cannot express exposed-port
// image metadata (ADR-0003 A4), or "" if no warning applies.
func portsWarning(ports []string, backendName string, caps backend.Capabilities) string {
	if len(ports) == 0 || caps.ExposedPorts {
		return ""
	}
	return fmt.Sprintf("warning: image.ports is set but backend %q cannot express exposed-port image metadata; ignoring\n", backendName)
}

// Build runs the whole pipeline, or the half named by opts.Stage. With
// StagePackages there is no image, and the result is nil.
func Build(ctx context.Context, opts BuildOptions) (*backend.ImageResult, error) {
	if err := opts.checkFlags(); err != nil {
		return nil, err
	}

	fmt.Println("🌩️  nimbopacks")
	fmt.Println()

	// 1. Load nimpack.yaml (required for builds).
	fmt.Println("[1/4] Loading config...")
	cfg, err := config.Load(opts.SourceDir, opts.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if cfg == nil {
		return nil, fmt.Errorf("nimpack.yaml not found in %s; run `nimbopacks init` to generate one, or `nimbopacks detect` to auto-detect your project", opts.SourceDir)
	}
	// Validate before anything else runs (threat-model CFG-4). This sees only
	// what nimpack.yaml asked for; the CLI's CA path is merged in after.
	if err := config.ValidateProject(opts.SourceDir, cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	// Add the CLI/env CA cert. It is kept apart from tls.ca_cert_paths so the
	// project-directory rule for nimpack.yaml paths does not apply to it.
	if opts.CACertPath != "" {
		cfg.TLS.OperatorCACertPaths = append(cfg.TLS.OperatorCACertPaths, opts.CACertPath)
	}

	fmt.Printf("  → %s %s (pack: %s)\n", cfg.Project.Name, cfg.Project.Version, cfg.Build.Pack)

	// Which archs an image stage covers is known only once its stages are read.
	var archs []string
	if opts.Stage != StageImage {
		archs, err = resolveArchs(cfg.Image.Archs, opts.Archs, runtime.GOARCH)
		if err != nil {
			return nil, err
		}
		fmt.Printf("  → Architectures: %s\n", strings.Join(archs, ", "))
	}
	if opts.Stage == StagePackages {
		if len(archs) != 1 {
			return nil, fmt.Errorf("--stage packages builds one architecture at a time; pass --arch with one of %s", strings.Join(archs, ", "))
		}
		if err := stage.CheckOutput(opts.OutputDir); err != nil {
			return nil, err
		}
	}

	// 2. Select backend.
	fmt.Println("[2/4] Selecting backend...")
	var b backend.Backend
	if opts.BackendName != "" {
		b, err = backend.Get(opts.BackendName)
		if err != nil {
			return nil, err
		}
		avail, reason := b.Available(ctx)
		if !avail {
			return nil, fmt.Errorf("backend %q not available: %s", opts.BackendName, reason)
		}
	} else {
		b, err = backend.AutoSelect(ctx)
		if err != nil {
			return nil, err
		}
	}
	caps := backend.GetCapabilities(b.Name())
	fmt.Printf("  → Backend: %s", b.Name())
	if caps.Reproducible {
		fmt.Print(" (reproducible, SBOM)")
	}
	fmt.Println()

	if msg := portsWarning(cfg.Image.Ports, b.Name(), caps); msg != "" {
		fmt.Fprint(os.Stderr, msg)
	}

	// 3. Plan.
	fmt.Println("[3/4] Planning build...")
	p := registry.Get(cfg.Build.Pack)
	if p == nil {
		return nil, fmt.Errorf("pack %q not found; available: %v", cfg.Build.Pack, registry.Names())
	}

	workDir, err := cache.NewBuildWorkDir()
	if err != nil {
		return nil, err
	}
	// Packs and the backend only ever see a directory; they cannot tell an
	// upstream checkout from a local project (ADR-0006 A4).
	sourceDir := opts.SourceDir
	if cfg.Source != nil {
		fmt.Printf("  → Fetching %s at %s\n", cfg.Source.Git.URL, cfg.Source.Git.Commit)
		sourceDir, err = source.Prepare(ctx, cfg.Source, source.Options{
			ProjectDir: opts.SourceDir,
			WorkDir:    workDir,
			TLS:        cfg.TLS,
			Policy:     opts.Source,
		})
		if err != nil {
			return nil, fmt.Errorf("source: %w", err)
		}
	}

	plan, err := p.Plan(ctx, sourceDir, cfg)
	if err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}
	annotateSource(plan, cfg.Source)
	fmt.Printf("  → %d build steps, %d runtime packages\n",
		len(plan.Melange.Pipeline), len(plan.Apko.Contents.Packages))

	// 4. Build.
	fmt.Println("[4/4] Building...")

	if cfg.TLS.HasCustomCAs() {
		fmt.Println("  → Custom CA certificates configured")
	}

	var expected stage.Metadata
	if opts.Stage != "" {
		expected, err = stage.Expect(cfg, plan, sourceDir)
		if err != nil {
			return nil, err
		}
	}

	var buildResult *backend.BuildResult
	if opts.Stage == StageImage {
		merged, err := stage.Merge(opts.From, expected, workDir)
		if err != nil {
			return nil, err
		}
		if err := checkStagedArchs(merged.Archs, cfg.Image.Archs, opts.Archs); err != nil {
			return nil, err
		}
		fmt.Printf("  → Using staged packages for %s\n", strings.Join(merged.Archs, ", "))
		buildResult = &backend.BuildResult{
			PackagesDir:    merged.PackagesDir,
			PublicKeyPaths: merged.PublicKeys,
			Archs:          merged.Archs,
		}
	} else {
		tree, skipped, err := stage.WithoutOutput(sourceDir, workDir)
		if err != nil {
			return nil, fmt.Errorf("source: %w", err)
		}
		if len(skipped) > 0 {
			defer os.RemoveAll(tree)
			fmt.Printf("  → Leaving out files of earlier builds: %s\n", strings.Join(skipped, ", "))
		}
		buildResult, err = b.BuildPackage(ctx, plan, backend.BuildOpts{
			SourceDir:  tree,
			ProjectDir: opts.SourceDir,
			WorkDir:    workDir,
			TLS:        cfg.TLS,
			Archs:      archs,
			Env:        sourceEnv(cfg.Source),
			Runner:     opts.Runner,
		})
		if err != nil {
			return nil, fmt.Errorf("build: %w", err)
		}
		if !slices.Equal(buildResult.Archs, archs) {
			return nil, fmt.Errorf("build: backend %q built %v, but %v was requested", b.Name(), buildResult.Archs, archs)
		}
	}

	if opts.Stage == StagePackages {
		if len(buildResult.PublicKeyPaths) != 1 {
			return nil, fmt.Errorf("backend %q does not support --stage packages", b.Name())
		}
		expected.Arch = archs[0]
		if err := stage.Write(opts.OutputDir, expected, buildResult.PackagesDir, buildResult.PublicKeyPaths[0]); err != nil {
			return nil, fmt.Errorf("writing stage: %w", err)
		}
		fmt.Printf("\n  ✓ Stage (%s): %s\n", archs[0], opts.OutputDir)
		return nil, nil
	}

	imgResult, err := b.AssembleImage(ctx, plan, buildResult, backend.ImageOpts{
		Tag:        opts.Tag,
		OutputDir:  opts.OutputDir,
		Push:       opts.Push,
		ProjectDir: opts.SourceDir,
		TLS:        cfg.TLS,
		Layering:   cfg.Image.Layering,
	})
	if err != nil {
		return nil, fmt.Errorf("assemble: %w", err)
	}

	fmt.Println()
	fmt.Printf("  ✓ Image: %s\n", imgResult.TarballPath)
	fmt.Printf("  ✓ Tag:   %s\n", imgResult.Tag)
	for _, s := range imgResult.SBOMs {
		fmt.Printf("  ✓ SBOM:  %s\n", s.Path)
	}
	if imgResult.Digest != "" {
		fmt.Printf("  ✓ Digest: %s\n", imgResult.Digest)
	}

	return imgResult, nil
}

// sourceEnv tells the package build which upstream commit it is building. It is
// the supported replacement for reading .git, which is not in the tree.
func sourceEnv(src *types.SourceConfig) map[string]string {
	if src == nil {
		return nil
	}
	env := map[string]string{
		"NIMBOPACKS_SOURCE_URL":    src.Git.URL,
		"NIMBOPACKS_SOURCE_COMMIT": src.Git.Commit,
	}
	if src.Git.Ref != "" {
		env["NIMBOPACKS_SOURCE_REF"] = src.Git.Ref
	}
	return env
}

// annotateSource records the upstream commit on the image. Keys already set
// from image.labels win.
func annotateSource(plan *types.BuildPlan, src *types.SourceConfig) {
	if src == nil {
		return
	}
	if plan.Apko.Annotations == nil {
		plan.Apko.Annotations = map[string]string{}
	}
	for key, value := range map[string]string{
		"org.opencontainers.image.source":   src.Git.URL,
		"org.opencontainers.image.revision": src.Git.Commit,
	} {
		if _, set := plan.Apko.Annotations[key]; !set {
			plan.Apko.Annotations[key] = value
		}
	}
}

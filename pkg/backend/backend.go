// Package backend defines the interface between nimbopacks and the underlying
// build tools. This abstraction allows nimbopacks to support multiple build
// strategies while keeping the user-facing config (nimpack.yaml) identical —
// additional backends can be added by implementing Backend and registering it.
//
// # Available backends
//
//   - wolfi: melange + apko (SBOM, rebuilds pick up CVE fixes; not byte-for-byte reproducible)
package backend

import (
	"context"
	"errors"
	"fmt"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

// Backend is the build strategy interface.
type Backend interface {
	// Name returns the backend identifier (e.g., "wolfi").
	Name() string

	// Available reports whether this backend can run on the current system.
	// For wolfi: checks if melange + apko are installed (or can be auto-installed).
	Available(ctx context.Context) (bool, string)

	// BuildPackage compiles the source code into a package artifact.
	// For wolfi: runs melange to produce an APK.
	BuildPackage(ctx context.Context, plan *types.BuildPlan, opts BuildOpts) (*BuildResult, error)

	// AssembleImage creates an OCI image from the build output.
	// For wolfi: runs apko to assemble a minimal image.
	AssembleImage(ctx context.Context, plan *types.BuildPlan, buildResult *BuildResult, opts ImageOpts) (*ImageResult, error)

	// CheckUpdates queries the package repository for available updates.
	// Returns packages that have newer versions or known CVEs.
	CheckUpdates(ctx context.Context, packages []string, cfg *types.UpdateConfig) ([]types.PackageUpdate, error)
}

// BuildOpts configures the package build phase.
type BuildOpts struct {
	// SourceDir is the tree to build.
	SourceDir string
	// ProjectDir is where nimpack.yaml lives and TLS paths are resolved. It
	// differs from SourceDir when source.git is set; "" means SourceDir.
	ProjectDir string
	WorkDir    string
	TLS        types.TLSConfig

	// Archs are the architectures to build, in the order of types.Archs. A
	// backend that cannot build one of them must return an error: it never
	// builds fewer than requested.
	Archs []string

	// Platform is the single architecture to build when Archs is empty.
	//
	// Deprecated: use Archs. Removed in the next minor release.
	Platform string

	// Env is added to the environment of the package build.
	Env map[string]string

	// Runner is the operator's choice of build sandbox from the --runner
	// flag, or "" for the backend's default. Its valid values belong to the
	// backend, which must reject one it does not support. It is never read
	// from nimpack.yaml: a repository must not choose its own sandbox.
	Runner string
}

// BuildResult is the output of BuildPackage.
type BuildResult struct {
	// PackagesDir is where built packages are stored (APK directory for wolfi).
	PackagesDir string

	// Artifacts are the individual build outputs.
	Artifacts []string

	// SigningKeyPath is the path to the signing key (wolfi only).
	SigningKeyPath string

	// PublicKeyPaths are the keys that verify the packages (wolfi only). A
	// staged build has one per architecture.
	PublicKeyPaths []string

	// Archs are the architectures in PackagesDir, in the order of types.Archs.
	Archs []string
}

// ImageOpts configures the image assembly phase.
type ImageOpts struct {
	Tag        string
	OutputDir  string
	Push       bool
	ProjectDir string // resolves TLS paths
	TLS        types.TLSConfig
	Layering   *types.LayeringConfig // nil = apko default (single layer, legacy behavior)
}

// ImageResult is the output of AssembleImage.
type ImageResult struct {
	// TarballPath is the path to the OCI image tarball.
	TarballPath string

	// Digest is the image digest (sha256:...). For a multi-arch image it is
	// the digest of the index.
	Digest string

	// Tag is the final image tag.
	Tag string

	// SBOMs has one entry per architecture, in the order of types.Archs.
	SBOMs []ArchSBOM

	// SBOMPath is the SBOM of a single-architecture image, and "" for a
	// multi-architecture one.
	//
	// Deprecated: use SBOMs. Removed in the next minor release.
	SBOMPath string
}

// ArchSBOM is the SBOM of one architecture of an image.
type ArchSBOM struct {
	Arch string
	Path string
}

// --- Backend registry ---

var backends = make(map[string]Backend)

// Register adds a backend.
func Register(b Backend) {
	backends[b.Name()] = b
}

// Get returns a backend by name.
func Get(name string) (Backend, error) {
	b, ok := backends[name]
	if !ok {
		return nil, fmt.Errorf("backend %q not found; available: %v", name, Names())
	}
	return b, nil
}

// Names returns all registered backend names.
func Names() []string {
	var out []string
	for name := range backends {
		out = append(out, name)
	}
	return out
}

// AutoSelect picks the best available backend.
// Prefers wolfi if available, then any other registered backend that reports
// itself available.
func AutoSelect(ctx context.Context) (Backend, error) {
	// Prefer wolfi — it's the full experience.
	if b, ok := backends["wolfi"]; ok {
		if avail, _ := b.Available(ctx); avail {
			return b, nil
		}
	}

	// Fall back to any other available backend.
	for name, b := range backends {
		if name == "wolfi" {
			continue
		}
		if avail, _ := b.Available(ctx); avail {
			return b, nil
		}
	}

	return nil, errors.New("no backends available; install melange + apko, or run `nimbopacks toolchain install`")
}

// Capabilities describes what a backend supports.
type Capabilities struct {
	Reproducible   bool // Byte-for-byte identical rebuilds
	SBOM           bool // Automatic SBOM generation
	AtomicPatching bool // Can update single packages without full rebuild
	Sandboxed      bool // Build runs in a sandbox (bubblewrap/container)
	NoExternalDeps bool // Runs with zero external tool installs
	ExposedPorts   bool // Can express image.ports as exposed-port image metadata
}

// GetCapabilities returns what each backend supports.
// This is used by `nimbopacks status` and docs.
func GetCapabilities(name string) Capabilities {
	switch name {
	case "wolfi":
		return Capabilities{
			Reproducible:   false, // melange signs with a fresh key per build; the digest moves
			SBOM:           true,
			AtomicPatching: true,
			Sandboxed:      true,
			NoExternalDeps: false, // Needs melange + apko (auto-installable)
			ExposedPorts:   false, // apko's ImageConfiguration has no exposed-ports input key
		}
	default:
		return Capabilities{}
	}
}

// Package types defines the shared data structures for nimbopacks.
//
// These types are the contract between packs, templates, the builder, and the updater.
// They should change rarely.
package types

import "time"

// ============================================================================
// nimpack.yaml — the single source of truth for builds
// ============================================================================

// NimpackConfig is the root of nimpack.yaml.
// This is REQUIRED for builds. Detection generates it; templates scaffold it.
type NimpackConfig struct {
	// Version of the nimpack.yaml schema.
	SchemaVersion string `yaml:"schema_version" json:"schema_version"`

	Project ProjectMeta `yaml:"project" json:"project"`
	Build   BuildConfig `yaml:"build" json:"build"`
	Image   ImageConfig `yaml:"image" json:"image"`

	// Source, if set, builds a pinned upstream commit instead of the project
	// directory (ADR-0006 Part A). The project directory still supplies
	// nimpack.yaml, CA files, the grype policy and the overlay.
	Source *SourceConfig `yaml:"source,omitempty" json:"source,omitempty"`

	// Artifacts supports monorepos — multiple build outputs from one source tree.
	// If empty, a single artifact is inferred from Build settings.
	Artifacts []Artifact `yaml:"artifacts,omitempty" json:"artifacts,omitempty"`

	// Update configures the `nimbopacks update` CVE patching workflow.
	Update UpdateConfig `yaml:"update,omitempty" json:"update,omitempty"`

	// TLS configures custom CA certificates for environments behind
	// corporate proxies or private registries with self-signed certs.
	TLS TLSConfig `yaml:"tls,omitempty" json:"tls,omitempty"`
}

// SourceConfig says where the source tree comes from when it is not the
// project directory. Git is a block so that another fetch method can be added
// beside it without a breaking change.
type SourceConfig struct {
	// Git is the upstream repository and commit. Required.
	Git *GitSource `yaml:"git,omitempty" json:"git,omitempty"`

	// Overlay is a directory inside the project whose files are copied over
	// the fetched tree, replacing files with the same path.
	Overlay string `yaml:"overlay,omitempty" json:"overlay,omitempty"`
}

// GitSource pins one commit of one repository.
type GitSource struct {
	// URL must be https, with no credentials, query or fragment.
	URL string `yaml:"url" json:"url"`

	// Commit is the full lowercase commit ID. It alone decides what is built.
	Commit string `yaml:"commit" json:"commit"`

	// Ref is an optional tag or branch name. It is checked against Commit and
	// never used to choose what to build: a tag can be moved.
	Ref string `yaml:"ref,omitempty" json:"ref,omitempty"`
}

// TLSConfig handles custom CA certificates.
// These propagate to every layer: melange builds, apko image assembly,
// the final image's trust store, registry pushes, and toolchain downloads.
type TLSConfig struct {
	// CACertPaths are paths to PEM-encoded CA certificate files, relative to
	// the project root. Each must resolve, symlinks included, to a file
	// inside the project directory: nimpack.yaml may come from an untrusted
	// repository and must not be able to read files elsewhere on the build
	// host (threat-model CFG-1). For a CA bundle outside the project, use
	// the --ca-cert flag or NIMBOPACKS_CA_CERT.
	// Example: ["certs/corporate-ca.pem"]
	CACertPaths []string `yaml:"ca_cert_paths,omitempty" json:"ca_cert_paths,omitempty"`

	// CADirPath is a directory containing PEM CA cert files.
	// All .pem and .crt files in the directory are loaded. Like
	// CACertPaths, the directory and every file loaded from it must be
	// inside the project directory.
	// Example: "certs"
	CADirPath string `yaml:"ca_dir_path,omitempty" json:"ca_dir_path,omitempty"`

	// OperatorCACertPaths are CA files named by whoever runs the build, via
	// --ca-cert or NIMBOPACKS_CA_CERT. They may be anywhere on the host,
	// which is why they cannot be set from nimpack.yaml.
	OperatorCACertPaths []string `yaml:"-" json:"-"`

	// InjectIntoImage controls whether custom CAs are added to the
	// final image's trust store so the running application trusts
	// the same CAs. Default: true.
	InjectIntoImage *bool `yaml:"inject_into_image,omitempty" json:"inject_into_image,omitempty"`

	// Insecure is not implemented. Nothing reads it, and config.Validate
	// rejects insecure: true so that no config relies on a setting that does
	// nothing (threat-model TLS-1). insecure: false is accepted. The field
	// stays until the strict-decoding step can remove it.
	Insecure bool `yaml:"insecure,omitempty" json:"insecure,omitempty"`
}

// ShouldInjectIntoImage returns whether CAs should be added to the final image.
// Defaults to true.
func (t TLSConfig) ShouldInjectIntoImage() bool {
	if t.InjectIntoImage == nil {
		return true
	}
	return *t.InjectIntoImage
}

// HasCustomCAs returns true if any custom CA config is set.
func (t TLSConfig) HasCustomCAs() bool {
	return len(t.CACertPaths) > 0 || t.CADirPath != "" || len(t.OperatorCACertPaths) > 0
}

type ProjectMeta struct {
	Name        string `yaml:"name" json:"name"`
	Version     string `yaml:"version" json:"version"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

type BuildConfig struct {
	// Pack is the pack that handles this build (e.g., "go", "python", "dotnet").
	Pack string `yaml:"pack" json:"pack"`

	// Template is the template this config was generated from (e.g., "go", "dotnet-solution").
	// Informational — used by `nimbopacks update` to pull template updates.
	Template string `yaml:"template,omitempty" json:"template,omitempty"`

	// Command overrides the pack's default build command.
	Command string `yaml:"command,omitempty" json:"command,omitempty"`

	// Dependencies are extra APK packages needed at build time.
	Dependencies []string `yaml:"dependencies,omitempty" json:"dependencies,omitempty"`

	// Options carries per-pack build keywords read by the pack's Plan step —
	// not real environment variables. Keys are pack-specific, e.g. ENTRYPOINT
	// (go), JAR_DIR (java), OUTPUT_DIR / NGINX_CONF_PATH (webserver).
	Options map[string]string `yaml:"options,omitempty" json:"options,omitempty"`

	// Env is a deprecated alias for Options, accepted for v1 backward
	// compatibility. config.Load merges it into Options.
	//
	// Deprecated: use Options instead.
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
}

type ImageConfig struct {
	// Packages are APK packages to include in the final image.
	Packages []string `yaml:"packages" json:"packages"`

	// Entrypoint is the image ENTRYPOINT.
	Entrypoint string `yaml:"entrypoint" json:"entrypoint"`

	// Cmd is the image CMD (optional).
	Cmd []string `yaml:"cmd,omitempty" json:"cmd,omitempty"`

	// Env are environment variables baked into the image.
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`

	// RunAs is the UID the image's main process runs as.
	//
	// Three states, all representable (ADR-0004 A9):
	//   nil — the field is absent and the 65532 default applies.
	//   0   — the container runs as root. Valid, and warned about at load.
	//   N   — the container runs as UID N.
	//
	// It is a pointer because 0 is a meaningful value: a plain uint32 cannot
	// tell "the user asked for root" from "the user said nothing", and the
	// old code resolved that ambiguity by silently substituting 65532 for a
	// UID the user had explicitly requested.
	RunAs *uint32 `yaml:"run_as,omitempty" json:"run_as,omitempty"`

	// Archs are the CPU architectures the image is built for, as APK names
	// (see Archs). Absent means the build host's own. The order written here
	// has no effect: builds always use the order of the Archs enum.
	Archs []string `yaml:"archs,omitempty" json:"archs,omitempty"`

	// Labels are OCI annotations.
	Labels map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"`

	// Ports to expose.
	Ports []string `yaml:"ports,omitempty" json:"ports,omitempty"`

	// Layering controls apko's native multi-layer image assembly.
	//
	// Since apko v0.27.0, images can be split into intelligent layers
	// grouped by package origin. Packages from the same upstream build
	// share a layer, so when one package updates only its layer changes.
	//
	// Without this section, apko produces a single layer (legacy behavior).
	// Add it to opt into multi-layer images.
	//
	// Reference: https://github.com/chainguard-dev/apko/blob/main/docs/layering.md
	Layering *LayeringConfig `yaml:"layering,omitempty" json:"layering,omitempty"`
}

// Architectures defined by schema version "1", under the APK names Wolfi
// publishes. OCI spellings (amd64, arm64) are load errors: one value has one
// spelling (ADR-0006 B1).
const (
	ArchX86_64  = "x86_64"
	ArchAarch64 = "aarch64"
)

// Archs lists every supported architecture in canonical order. Builds and
// generated files always follow this order.
var Archs = []string{ArchX86_64, ArchAarch64}

// LayeringConfig matches apko's native layering configuration exactly.
//
// apko groups packages by "origin" — packages built from the same upstream
// source land in the same layer. The top N groups (by installed size) each
// get their own layer, remaining packages overflow into a shared layer,
// and a final "top" layer captures OS metadata (installed db, apk world, etc.).
//
// Only two fields: strategy and budget. That's it.
// apko deliberately keeps this simple — no per-package pinning, no manual
// layer assignment. The heuristics handle it.
//
// Example:
//
//	layering:
//	  strategy: origin
//	  budget: 10
//
// Reference: https://github.com/chainguard-dev/apko/blob/main/docs/layering.md
type LayeringConfig struct {
	// Strategy is the layering algorithm. It is a closed enum with one member
	// in schema version "1": LayeringStrategyOrigin. Validated at load; an
	// unrecognized value is a load error (ADR-0004 A10).
	Strategy LayeringStrategy `yaml:"strategy" json:"strategy"`

	// Budget is the number of additional layers apko will create.
	// The total layer count will be budget + 1 (the +1 is the "top" layer
	// containing OS metadata like the installed db).
	//
	// apko takes the top N package groups by installed size and gives each
	// its own layer. Remaining groups overflow into a single shared layer.
	//
	// Chainguard found budget=10 to be a good default — it eliminated ~70%
	// of unique layer data across their catalog. Increase for application
	// images that won't be used as bases. Decrease for base images where
	// consumers will add their own layers on top.
	//
	// Container runtimes cap at 127 layers total, so leave headroom.
	//
	// REQUIRED whenever the layering block is present, and MUST be between
	// MinLayeringBudget and MaxLayeringBudget inclusive (ADR-0004 A11). It is
	// a pointer so that an absent budget stays distinguishable from budget: 0
	// — both are load errors, and conflating them would hide one of them.
	// To request a single-layer image, omit the layering block entirely:
	// budget: 0 is not that image, it is the same two-layer image as
	// budget: 1.
	Budget *int `yaml:"budget" json:"budget"`
}

// LayeringStrategy names the algorithm used to group packages into layers.
//
// The enum is nimbopacks', not apko's: a strategy is defined by what it means
// for the resulting image, and a backend that cannot implement a requested
// strategy must reject it rather than silently fall back (ADR-0004 A10).
type LayeringStrategy string

// LayeringStrategyOrigin groups packages by the upstream source that produced
// them, so packages that change together share a layer. It is the only
// strategy defined by schema version "1".
const LayeringStrategyOrigin LayeringStrategy = "origin"

// LayeringStrategies lists every strategy this schema version defines, in the
// order a diagnostic should present them.
var LayeringStrategies = []LayeringStrategy{LayeringStrategyOrigin}

const (
	// MinLayeringBudget is the smallest budget that means anything: a budget
	// of 0 and a budget of 1 produce the same two-layer image, so 1 is the
	// only spelling of that state (ADR-0004 A11).
	MinLayeringBudget = 1

	// MaxLayeringBudget is the largest budget that yields a pullable image.
	// Container runtimes cap at 127 layers total and the total is the budget
	// plus one metadata layer, so a budget above 126 asks for an image no
	// runtime will accept.
	MaxLayeringBudget = 126
)

// Artifact defines one build output in a monorepo.
// Each artifact can target a different subdirectory and produce a different binary.
type Artifact struct {
	// Name of the artifact (used as the APK package name).
	Name string `yaml:"name" json:"name"`

	// Source path relative to the project root (e.g., "src/MyApi" for .NET, "./cmd/worker" for Go).
	Source string `yaml:"source" json:"source"`

	// Dest is where the binary is installed in the image (e.g., "/usr/bin/worker").
	Dest string `yaml:"dest" json:"dest"`

	// Command overrides the build command for this specific artifact.
	Command string `yaml:"command,omitempty" json:"command,omitempty"`
}

// UpdateConfig controls the CVE patching workflow.
type UpdateConfig struct {
	// Pinned records that a package is deliberately held at a known version.
	// Entries are "name" (every version) or "name=version" (that version only).
	//
	// This is a reporting marker, not a waiver: a pinned package is flagged
	// [PINNED] in every output format and still counts toward the --fail-on
	// threshold, so it can still fail `update --check`. Suppressing a CVE is
	// grype's job, through .grype.yaml. See ADR-0005, decision 1.
	Pinned []string `yaml:"pinned,omitempty" json:"pinned,omitempty"`

	// GrypeConfig is the path to a grype policy file (.grype.yaml).
	// Relative to the project root. If empty, grype looks for .grype.yaml
	// in the working directory (project root) automatically.
	GrypeConfig string `yaml:"grype_config,omitempty" json:"grype_config,omitempty"`
}

// ============================================================================
// Detection types — used by packs to report what they found
// ============================================================================

// DetectResult is returned by a pack's Detect() method.
type DetectResult struct {
	// PackName identifies which pack produced this result.
	PackName string `yaml:"pack" json:"pack"`

	// Confidence from 0.0 to 1.0.
	Confidence float64 `yaml:"confidence" json:"confidence"`

	// Summary is a human-readable description (e.g., "Go/gin API with cmd/ layout").
	Summary string `yaml:"summary,omitempty" json:"summary,omitempty"`

	// SuggestedTemplate is the template this detection recommends.
	// The user can accept it or pick a different one.
	SuggestedTemplate string `yaml:"suggested_template,omitempty" json:"suggested_template,omitempty"`

	// Metadata is pack-specific data passed to GenerateConfig().
	Metadata map[string]string `yaml:"metadata,omitempty" json:"metadata,omitempty"`
}

// ============================================================================
// Build plan — intermediate representation between config and melange/apko
// ============================================================================

type BuildPlan struct {
	Melange MelangeConfig `yaml:"melange" json:"melange"`
	Apko    ApkoConfig    `yaml:"apko" json:"apko"`
}

// --- Melange ---

type MelangeConfig struct {
	Package     MelangePackage        `yaml:"package"`
	Environment MelangeEnvironment    `yaml:"environment"`
	Pipeline    []MelangePipelineStep `yaml:"pipeline"`
}

type MelangePackage struct {
	Name         string              `yaml:"name"`
	Version      string              `yaml:"version"`
	Epoch        int                 `yaml:"epoch"`
	Description  string              `yaml:"description,omitempty"`
	Copyright    []MelangeCopyright  `yaml:"copyright,omitempty"`
	Dependencies MelangeDependencies `yaml:"dependencies,omitempty"`
}

type MelangeCopyright struct {
	License string `yaml:"license"`
}

type MelangeDependencies struct {
	Runtime []string `yaml:"runtime,omitempty"`
}

type MelangeEnvironment struct {
	Contents MelangeContents `yaml:"contents"`
	// Environment holds the variables set for every pipeline step.
	Environment map[string]string `yaml:"environment,omitempty"`
}

type MelangeContents struct {
	Keyring      []string `yaml:"keyring,omitempty"`
	Repositories []string `yaml:"repositories"`
	Packages     []string `yaml:"packages"`
}

type MelangePipelineStep struct {
	Uses string            `yaml:"uses,omitempty"`
	With map[string]string `yaml:"with,omitempty"`
	Runs string            `yaml:"runs,omitempty"`
}

// --- Apko ---

type ApkoConfig struct {
	Contents   ApkoContents   `yaml:"contents"`
	Entrypoint ApkoEntrypoint `yaml:"entrypoint"`
	// Cmd is a space-joined string because apko's YAML format takes cmd as a
	// string, not a sequence. Packs convert []string from ImageConfig.Cmd with
	// strings.Join before assigning here.
	Cmd         string            `yaml:"cmd,omitempty"`
	Accounts    ApkoAccounts      `yaml:"accounts"`
	Environment map[string]string `yaml:"environment,omitempty"`
	Layering    *LayeringConfig   `yaml:"layering,omitempty"`

	// Annotations are OCI annotations, sourced from image.labels. apko applies
	// them both at the manifest/index level and as image-config labels.
	Annotations map[string]string `yaml:"annotations,omitempty"`
}

type ApkoContents struct {
	Keyring      []string `yaml:"keyring,omitempty"`
	Repositories []string `yaml:"repositories"`
	Packages     []string `yaml:"packages"`
}

type ApkoEntrypoint struct {
	Command string `yaml:"command"`
}

type ApkoAccounts struct {
	RunAs  string      `yaml:"run-as"`
	Users  []ApkoUser  `yaml:"users"`
	Groups []ApkoGroup `yaml:"groups"`
}

type ApkoUser struct {
	Username string `yaml:"username"`
	UID      uint32 `yaml:"uid"`
	GID      uint32 `yaml:"gid"`
}

type ApkoGroup struct {
	Groupname string `yaml:"groupname"`
	GID       uint32 `yaml:"gid"`
}

// ============================================================================
// Update types — CVE patching
// ============================================================================

type PackageUpdate struct {
	Package string `json:"package"`
	// Type is grype's package type, such as apk, go-module or java-archive.
	Type           string `json:"type,omitempty"`
	CurrentVersion string `json:"current_version"`
	// LatestVersion is set only when every CVE is fixed by the same single
	// version. Fixes has the details.
	LatestVersion string   `json:"latest_version"`
	CVEs          []string `json:"cves,omitempty"`
	// Fixes maps a CVE to the versions that fix it, one per release line. A
	// CVE without a known fix is absent.
	Fixes     map[string][]string `json:"fixes,omitempty"`
	Severity  string              `json:"severity,omitempty"`
	UpdatedAt time.Time           `json:"updated_at"`
	// Pinned is true when this package version appears in update.pinned.
	// A rebuild will NOT fix this CVE unless the pin is removed or bumped.
	Pinned bool `json:"pinned,omitempty"`
	// Archs names the architectures this finding applies to. It is empty when
	// only one architecture was scanned.
	Archs []string `json:"archs,omitempty"`
}

type UpdateReport struct {
	CheckedAt   time.Time       `json:"checked_at"`
	Packages    []PackageUpdate `json:"packages"`
	HasCritical bool            `json:"has_critical"`
	HasHigh     bool            `json:"has_high"`
	Summary     string          `json:"summary"`
}

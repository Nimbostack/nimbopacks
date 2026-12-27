// Package toolchain manages the melange + apko binary lifecycle.
//
// Instead of requiring users to install melange and apko manually,
// nimbopacks can download, verify, and manage them automatically.
// This is similar to how Gradle wraps itself, or rustup manages Rust versions.
//
// Binaries are stored in ~/.nimbopacks/toolchain/bin/. The versions installed
// by default, and the SHA-256 of every release archive, are pinned in
// toolchain.lock, which is embedded in the nimbopacks binary. Every download
// is verified; there is no unverified install path.
//
// Usage:
//
//	nimbopacks toolchain install          # install the pinned melange + apko + grype
//	nimbopacks toolchain install --melange-version v0.65.0 --melange-sha256 <digest>  # an unpinned version needs its digest
//	nimbopacks toolchain status           # show installed versions
//	nimbopacks toolchain upgrade          # move to the pinned versions if they differ
//	nimbopacks toolchain remove           # clean up
package toolchain

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	melangeRepo    = "chainguard-dev/melange"
	apkoRepo       = "chainguard-dev/apko"
	grypeRepo      = "anchore/grype"
	maxBinaryBytes = 500 << 20 // 500 MiB
)

// githubAPI is the GitHub REST API base URL. It's a var, not a const, so
// tests can point it at an httptest server instead of the real network.
var githubAPI = "https://api.github.com/repos"

// ToolVersions pins each managed tool to an explicit release tag (e.g.
// "v0.64.1"). An empty field means the version toolchain.lock pins.
type ToolVersions struct {
	Melange string
	Apko    string
	Grype   string
}

// ToolChecksums gives the expected sha256 digest of each tool's release
// archive. An empty field means the digest toolchain.lock pins; a version
// the lock does not pin for this platform must have one here or the install
// fails. A digest given for a locked version must agree with the lock.
type ToolChecksums struct {
	Melange string
	Apko    string
	Grype   string
}

// ToolInfo describes an installed tool.
type ToolInfo struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Path      string `json:"path"`
	Available bool   `json:"available"`
}

// Status returns information about the current toolchain state.
type Status struct {
	Melange    ToolInfo `json:"melange"`
	Apko       ToolInfo `json:"apko"`
	Grype      ToolInfo `json:"grype"`
	InstallDir string   `json:"install_dir"`
}

// BaseDir returns the nimbopacks home directory.
func BaseDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".nimbopacks")
}

// BinDir returns the managed binary directory.
func BinDir() string {
	return filepath.Join(BaseDir(), "toolchain", "bin")
}

// VersionFile returns the path to the version tracking file.
func VersionFile() string {
	return filepath.Join(BaseDir(), "toolchain", "versions.json")
}

// GetStatus checks what's currently installed.
func GetStatus() (*Status, error) {
	status := &Status{
		InstallDir: BinDir(),
	}

	status.Melange = checkTool("melange")
	status.Apko = checkTool("apko")
	status.Grype = checkTool("grype")

	return status, nil
}

func checkTool(name string) ToolInfo {
	info := ToolInfo{Name: name}

	// Check managed path first.
	managed := filepath.Join(BinDir(), name)
	if _, err := os.Stat(managed); err == nil {
		info.Path = managed
		info.Available = true
		info.Version = getVersion(managed)
		return info
	}

	// Check system PATH.
	if path, err := exec.LookPath(name); err == nil {
		info.Path = path
		info.Available = true
		info.Version = getVersion(path)
		return info
	}

	info.Available = false
	return info
}

func getVersion(path string) string {
	name := filepath.Base(path)
	flag := "version"
	if name == "grype" {
		flag = "--version"
	}
	out, err := exec.CommandContext(context.Background(), path, flag).CombinedOutput()
	if err != nil {
		return "unknown"
	}
	return normalizeVersion(strings.TrimSpace(string(out)))
}

// normalizeVersion extracts and normalizes a semver tag from a tool's version
// output. Tools print things like "melange version v0.20.1" or "grype 0.80.0";
// this returns a consistent "vX.Y.Z" string so Upgrade() can compare with
// GitHub release tags, which always use the "v" prefix.
func normalizeVersion(raw string) string {
	// Find first token that looks like a version (optional v + digits.digits.digits).
	for token := range strings.FieldsSeq(raw) {
		t := strings.TrimPrefix(token, "v")
		parts := strings.SplitN(t, ".", 3)
		if len(parts) >= 2 {
			// Looks like a semver — check digits.
			valid := true
			for _, p := range parts {
				for _, c := range strings.TrimRight(p, "-+abcdefghijklmnopqrstuvwxyz") {
					if c < '0' || c > '9' {
						valid = false
						break
					}
				}
			}
			if valid && len(parts[0]) > 0 && len(parts[1]) > 0 {
				return "v" + t
			}
		}
	}
	return raw
}

// Install downloads, verifies and installs melange, apko and grype.
//
// A tool with no version set installs the version pinned in toolchain.lock.
// Every download is checked against a SHA-256 digest before anything reaches
// the install directory, and there is no way to skip that check: a version
// the lock does not pin for this platform needs its digest in checksums
// (threat-model TCH-1). All three tools are resolved before the first
// download, so a missing digest fails the command up front.
func Install(ctx context.Context, versions ToolVersions, checksums ToolChecksums) error {
	lock, err := loadLock()
	if err != nil {
		return err
	}
	specs := make([]toolSpec, 0, 3)
	for _, t := range []struct{ tool, repo, version, digest string }{
		{"melange", melangeRepo, versions.Melange, checksums.Melange},
		{"apko", apkoRepo, versions.Apko, checksums.Apko},
		{"grype", grypeRepo, versions.Grype, checksums.Grype},
	} {
		spec, err := resolveSpec(lock, t.tool, t.repo, t.version, t.digest, runtime.GOOS, runtime.GOARCH)
		if err != nil {
			return err
		}
		specs = append(specs, spec)
	}

	binDir := BinDir()
	if err := os.MkdirAll(binDir, 0o755); err != nil { // #nosec G301 -- holds public release binaries that must be executable
		return fmt.Errorf("creating toolchain dir: %w", err)
	}

	fmt.Println("Installing nimbopacks toolchain...")
	fmt.Printf("  Directory: %s\n\n", binDir)

	installed := map[string]string{}
	for i, spec := range specs {
		fmt.Printf("  [%d/%d] %s\n", i+1, len(specs), spec.Tool)
		if err := fetchVerified(ctx, spec, binDir); err != nil {
			return fmt.Errorf("installing %s: %w", spec.Tool, err)
		}
		fmt.Printf("  ✓ %s %s (sha256 verified)\n\n", spec.Tool, spec.Version)
		installed[spec.Tool] = spec.Version
	}

	// Save version info.
	installed["installed_at"] = time.Now().Format(time.RFC3339)
	versData, _ := json.MarshalIndent(installed, "", "  ")
	if err := os.WriteFile(VersionFile(), versData, 0o644); err != nil { // #nosec G306 -- version metadata, not a secret
		fmt.Printf("  warning: failed to save version info: %v\n", err)
	}

	fmt.Println("  ✓ Toolchain installed successfully.")
	fmt.Printf("\n  Add to PATH: export PATH=\"%s:$PATH\"\n", binDir)
	fmt.Println("  Or nimbopacks will use it automatically.")

	return nil
}

// Upgrade installs the versions this release of nimbopacks pins, if the
// installed ones differ. It does not follow upstream's latest release: a
// version nobody has reviewed and pinned has no digest to verify against
// (threat-model TCH-1). Moving to newer tools means a nimbopacks release with
// a new toolchain.lock, or `toolchain install` with an explicit version and
// digest.
func Upgrade(ctx context.Context) error {
	fmt.Println("Checking the toolchain against the versions this nimbopacks release pins...")

	lock, err := loadLock()
	if err != nil {
		return err
	}
	status, _ := GetStatus()

	needsUpdate := false
	for _, t := range []ToolInfo{status.Melange, status.Apko, status.Grype} {
		want := lock.Tools[t.Name].Version
		if t.Version != want {
			fmt.Printf("  %s: %s → %s\n", t.Name, t.Version, want)
			needsUpdate = true
		}
	}

	if !needsUpdate {
		fmt.Println("  ✓ Everything matches the pinned versions.")
		return nil
	}

	return Install(ctx, ToolVersions{}, ToolChecksums{})
}

// Remove deletes the managed toolchain.
func Remove() error {
	dir := filepath.Join(BaseDir(), "toolchain")
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	fmt.Printf("  ✓ Removed %s\n", dir)
	return nil
}

// FormatStatus produces a human-readable status report.
func FormatStatus(s *Status) string {
	var buf strings.Builder
	buf.WriteString("Nimbopacks Toolchain Status\n\n")
	fmt.Fprintf(&buf, "  Install dir: %s\n\n", s.InstallDir)

	formatTool := func(t ToolInfo) {
		if t.Available {
			fmt.Fprintf(&buf, "  ✓ %-10s %s\n", t.Name, t.Version)
			fmt.Fprintf(&buf, "    Path: %s\n", t.Path)
		} else {
			fmt.Fprintf(&buf, "  ✗ %-10s not installed\n", t.Name)
		}
	}

	formatTool(s.Melange)
	formatTool(s.Apko)
	formatTool(s.Grype)

	if !s.Melange.Available || !s.Apko.Available || !s.Grype.Available {
		buf.WriteString("\n  Run `nimbopacks toolchain install` to install missing tools.\n")
	}

	return buf.String()
}

// --- GitHub release helpers ---

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// setGitHubAuth attaches a token to GitHub API requests when one is
// available (GITHUB_TOKEN, e.g. from GitHub Actions, or GH_TOKEN as used by
// gh/gh-cli). Unauthenticated requests are capped at 60/hour per IP, which
// CI matrix jobs blow through in minutes and get 401/403s back; an
// authenticated request raises that to 5000/hour.
func setGitHubAuth(req *http.Request) {
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		token = os.Getenv("GH_TOKEN")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

//go:embed toolchain.lock
var lockData []byte

// lockFile is the parsed toolchain.lock: per tool, the version installed by
// default and the exact release asset and digest for each GOOS/GOARCH.
type lockFile struct {
	Comment string              `json:"comment"`
	Tools   map[string]lockTool `json:"tools"`
}

type lockTool struct {
	Version string               `json:"version"`
	Assets  map[string]lockAsset `json:"assets"` // keyed "goos/goarch"
}

type lockAsset struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// loadLock parses the embedded lock. It is never resolved from the project
// or the working directory: a lock a repository could ship would let that
// repository pin its own digests (threat-model TCH-1, mitigation 1).
func loadLock() (lockFile, error) {
	var lock lockFile
	dec := json.NewDecoder(bytes.NewReader(lockData))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&lock); err != nil {
		return lockFile{}, fmt.Errorf("parsing embedded toolchain.lock: %w", err)
	}
	return lock, nil
}

// toolSpec names exactly one release asset and the digest it must have.
type toolSpec struct {
	Tool    string
	Repo    string
	Version string
	Asset   string
	SHA256  string
}

// assetName is the release archive name melange, apko and grype all use:
// <tool>_<version without v>_<goos>_<goarch>.tar.gz.
func assetName(tool, version, goos, goarch string) string {
	return fmt.Sprintf("%s_%s_%s_%s.tar.gz", tool, strings.TrimPrefix(version, "v"), goos, goarch)
}

// resolveSpec decides which asset to fetch for one tool and which digest it
// must match. An empty version means the locked one. The lock's digest wins
// for a locked version and platform, and an operator-supplied digest must
// agree with it. Anything else needs an operator-supplied digest; there is
// no unverified path.
func resolveSpec(lock lockFile, tool, repo, version, digest, goos, goarch string) (toolSpec, error) {
	locked, ok := lock.Tools[tool]
	if !ok {
		return toolSpec{}, fmt.Errorf("toolchain.lock has no entry for %s", tool)
	}
	if version == "" {
		version = locked.Version
	}
	digest = strings.ToLower(strings.TrimSpace(digest))
	platform := goos + "/" + goarch

	if version == locked.Version {
		if a, ok := locked.Assets[platform]; ok {
			if digest != "" && digest != a.SHA256 {
				return toolSpec{}, fmt.Errorf("--%s-sha256 %s does not match the digest toolchain.lock pins for %s %s on %s (%s)",
					tool, digest, tool, version, platform, a.SHA256)
			}
			return toolSpec{Tool: tool, Repo: repo, Version: version, Asset: a.Name, SHA256: a.SHA256}, nil
		}
	}

	if digest == "" {
		return toolSpec{}, fmt.Errorf("%s %s for %s is not pinned in this release's toolchain.lock, so there is no digest to verify it against; "+
			"pass --%s-sha256 with the digest of %s from the upstream release checksums",
			tool, version, platform, tool, assetName(tool, version, goos, goarch))
	}
	if b, err := hex.DecodeString(digest); err != nil || len(b) != sha256.Size {
		return toolSpec{}, fmt.Errorf("--%s-sha256 must be 64 hex characters", tool)
	}
	return toolSpec{Tool: tool, Repo: repo, Version: version, Asset: assetName(tool, version, goos, goarch), SHA256: digest}, nil
}

// fetchVerified downloads spec.Asset, checks it against spec.SHA256, and
// only then installs the binary into destDir.
//
// The asset is chosen by exact name. The earlier matcher took the first
// asset whose name contained a platform pattern and was not on a suffix
// denylist, so a decoy such as <asset>.sha256.txt or evil-<asset> could be
// installed (threat-model TCH-2).
//
// Only the release metadata request carries the GitHub token. The asset
// download is a separate request with no Authorization header, so the token
// never reaches the CDN or a redirect target (threat-model TCH-3).
func fetchVerified(ctx context.Context, spec toolSpec, destDir string) error {
	url := fmt.Sprintf("%s/%s/releases/tags/%s", githubAPI, spec.Repo, spec.Version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	setGitHubAuth(req)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub API returned %d for %s %s", resp.StatusCode, spec.Repo, spec.Version)
	}

	var release ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return err
	}

	var downloadURL string
	for _, asset := range release.Assets {
		if asset.Name == spec.Asset {
			downloadURL = asset.BrowserDownloadURL
			break
		}
	}
	if downloadURL == "" {
		return fmt.Errorf("release %s %s has no asset named %s", spec.Repo, spec.Version, spec.Asset)
	}

	fmt.Printf("    Downloading %s...\n", spec.Asset)
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return err
	}
	dlResp, err := http.DefaultClient.Do(dlReq)
	if err != nil {
		return err
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: HTTP %d", spec.Asset, dlResp.StatusCode)
	}

	// Read one byte past the cap so an oversized asset is refused instead of
	// being truncated into something that then fails the digest for a
	// confusing reason.
	data, err := io.ReadAll(io.LimitReader(dlResp.Body, maxBinaryBytes+1))
	if err != nil {
		return fmt.Errorf("downloading %s: %w", spec.Asset, err)
	}
	if len(data) > maxBinaryBytes {
		return fmt.Errorf("downloading %s: larger than the %d-byte limit", spec.Asset, maxBinaryBytes)
	}

	// Verify before anything touches the install directory.
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != spec.SHA256 {
		return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", spec.Asset, spec.SHA256, got)
	}

	if err := extractFromTarGz(bytes.NewReader(data), spec.Tool, filepath.Join(destDir, spec.Tool)); err != nil {
		return fmt.Errorf("extracting %s: %w", spec.Tool, err)
	}
	return nil
}

// extractFromTarGz extracts a named binary from a .tar.gz archive body. The
// binary is written to a 0600 temp file beside destPath and only renamed into
// place, executable, once it is complete, so a failed extraction never leaves
// something at destPath that looks installed.
func extractFromTarGz(r io.Reader, binaryName, destPath string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("gzip reader: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		// Match the binary by name (handles paths like "grype" or "./grype").
		if filepath.Base(hdr.Name) == binaryName && hdr.Typeflag == tar.TypeReg {
			// Refuse rather than truncate: LimitReader stops silently at the
			// cap, which would install a cut-off binary.
			if hdr.Size > maxBinaryBytes {
				return fmt.Errorf("%s in archive is %d bytes, over the %d-byte limit", binaryName, hdr.Size, maxBinaryBytes)
			}
			return installAtomically(io.LimitReader(tr, maxBinaryBytes), destPath)
		}
	}
	return fmt.Errorf("binary %q not found in archive", binaryName)
}

// installAtomically writes r to a temp file in destPath's directory, makes it
// executable, and renames it over destPath. On any error the temp file is
// removed and destPath is left as it was.
func installAtomically(r io.Reader, destPath string) (err error) {
	f, err := os.CreateTemp(filepath.Dir(destPath), "."+filepath.Base(destPath)+"-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	_, err = io.Copy(f, r)
	// A failed close can mean the data never reached disk.
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Chmod(tmp, 0o755); err != nil { // #nosec G302 -- an installed tool binary must be executable
		return err
	}
	return os.Rename(tmp, destPath)
}

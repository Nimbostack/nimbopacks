// Package stage reads and writes the directory that carries built packages from
// a per-architecture runner to the job that assembles the image (ADR-0006
// Part C).
//
// The checks here prove that a stage matches the config and plan being
// assembled. They do not prove who built it: the signing key travels in the
// same directory, so integrity rests on whatever moved the directory between
// runners (threat-model SRC-6).
package stage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

const (
	metadataFile = "stage.json"
	packagesDir  = "packages"
	schema       = "1"

	maxMetadataBytes = 64 << 10
)

// Metadata is stage.json. Fields are in key order, so the encoding is canonical.
type Metadata struct {
	Arch       string `json:"arch"`
	Commit     string `json:"commit"` // "" when the config has no source.git
	KeyFile    string `json:"key_file"`
	Name       string `json:"name"`
	PlanSHA256 string `json:"plan_sha256"`
	Schema     string `json:"schema"`
	// SourceSHA256 identifies the files that were built, overlay included.
	SourceSHA256 string `json:"source_sha256"`
	Version      string `json:"version"`
}

// Expect builds the metadata every stage of this config, plan and source tree
// must carry, leaving Arch and KeyFile to the stage. Call it before
// BuildPackage, which may add host-specific steps to the plan and files to the
// tree.
func Expect(cfg *types.NimpackConfig, plan *types.BuildPlan, sourceDir string) (Metadata, error) {
	encoded, err := yaml.Marshal(plan.Melange)
	if err != nil {
		return Metadata{}, fmt.Errorf("encoding the build plan: %w", err)
	}
	sum := sha256.Sum256(encoded)
	source, err := sourceDigest(sourceDir)
	if err != nil {
		return Metadata{}, err
	}
	m := Metadata{
		Name:         cfg.Project.Name,
		PlanSHA256:   hex.EncodeToString(sum[:]),
		Schema:       schema,
		SourceSHA256: source,
		Version:      cfg.Project.Version,
	}
	if cfg.Source != nil && cfg.Source.Git != nil {
		m.Commit = cfg.Source.Git.Commit
	}
	return m, nil
}

// CheckOutput reports whether dir can receive a stage. An existing stage is
// refused, not overwritten, so that packages of two builds never mix.
func CheckOutput(dir string) error {
	for _, name := range []string{metadataFile, packagesDir} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return fmt.Errorf("%s already contains %s; use a new directory or remove the old stage", dir, name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Write creates a stage in dir from the packages and public key of one build.
func Write(dir string, m Metadata, packages, publicKey string) error {
	if err := CheckOutput(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- build output, not secrets
		return fmt.Errorf("creating stage dir: %w", err)
	}
	m.KeyFile = filepath.Base(publicKey)
	if err := copyPackages(packages, filepath.Join(dir, packagesDir), m.Arch); err != nil {
		return err
	}
	if err := copyFile(publicKey, filepath.Join(dir, m.KeyFile)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	// Last, so an interrupted write leaves no directory that looks complete.
	return os.WriteFile(filepath.Join(dir, metadataFile), append(data, '\n'), 0o644) // #nosec G306 -- build output, not secrets
}

// Merged is the result of combining stages.
type Merged struct {
	PackagesDir string
	PublicKeys  []string // one per arch, in the order of Archs
	Archs       []string // canonical order
}

// Merge checks every stage in dirs against want and copies them into workDir.
func Merge(dirs []string, want Metadata, workDir string) (*Merged, error) {
	byArch := map[string]string{}
	keyNames := map[string]string{}
	metas := map[string]Metadata{}
	for _, dir := range dirs {
		m, err := read(dir)
		if err != nil {
			return nil, fmt.Errorf("stage %s: %w", dir, err)
		}
		if err := m.matches(want); err != nil {
			return nil, fmt.Errorf("stage %s: %w", dir, err)
		}
		if other, dup := byArch[m.Arch]; dup {
			return nil, fmt.Errorf("stages %s and %s are both for %s", other, dir, m.Arch)
		}
		// apko looks a signing key up by its file name, so two keys with one
		// name would leave one stage's packages unverifiable.
		if other, dup := keyNames[m.KeyFile]; dup {
			return nil, fmt.Errorf("stages %s and %s both use the key name %s", other, dir, m.KeyFile)
		}
		byArch[m.Arch], keyNames[m.KeyFile], metas[m.Arch] = dir, dir, m
	}

	merged := &Merged{PackagesDir: filepath.Join(workDir, packagesDir)}
	for _, arch := range types.Archs {
		dir, ok := byArch[arch]
		if !ok {
			continue
		}
		if err := copyPackages(filepath.Join(dir, packagesDir), merged.PackagesDir, arch); err != nil {
			return nil, fmt.Errorf("stage %s: %w", dir, err)
		}
		key := filepath.Join(workDir, metas[arch].KeyFile)
		if err := copyFile(filepath.Join(dir, metas[arch].KeyFile), key); err != nil {
			return nil, fmt.Errorf("stage %s: %w", dir, err)
		}
		merged.PublicKeys = append(merged.PublicKeys, key)
		merged.Archs = append(merged.Archs, arch)
	}
	return merged, nil
}

func read(dir string) (Metadata, error) {
	var m Metadata
	f, err := os.Open(filepath.Join(dir, metadataFile)) // #nosec G304 -- dir is the operator's own --from flag
	if err != nil {
		return m, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxMetadataBytes+1))
	if err != nil {
		return m, err
	}
	if len(data) > maxMetadataBytes {
		return m, fmt.Errorf("%s is larger than %d bytes", metadataFile, maxMetadataBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("%s: %w", metadataFile, err)
	}
	if m.Schema != schema {
		return m, fmt.Errorf("%s has schema %q; this release reads %q", metadataFile, m.Schema, schema)
	}
	if !slices.Contains(types.Archs, m.Arch) {
		return m, fmt.Errorf("%s names unsupported arch %q", metadataFile, m.Arch)
	}
	// The name is joined to a path here and in the work dir.
	if m.KeyFile != filepath.Base(m.KeyFile) || !strings.HasSuffix(m.KeyFile, ".rsa.pub") {
		return m, fmt.Errorf("%s names invalid key file %q", metadataFile, m.KeyFile)
	}
	return m, nil
}

func (m Metadata) matches(want Metadata) error {
	for _, f := range []struct{ what, got, want string }{
		{"project.name", m.Name, want.Name},
		{"project.version", m.Version, want.Version},
		{"source.git.commit", m.Commit, want.Commit},
	} {
		if f.got != f.want {
			return fmt.Errorf("built for %s %q, but nimpack.yaml says %q", f.what, f.got, f.want)
		}
	}
	if m.PlanSHA256 != want.PlanSHA256 {
		return fmt.Errorf("built from a different build plan (%s, expected %s); build every stage with the same nimpack.yaml, source and nimbopacks version", m.PlanSHA256, want.PlanSHA256)
	}
	if m.SourceSHA256 != want.SourceSHA256 {
		return fmt.Errorf("built from different source files (%q, expected %q); build every stage from the same files, and keep generated files out of the project directory", m.SourceSHA256, want.SourceSHA256)
	}
	return nil
}

// copyPackages copies the regular files of from/<arch> to to/<arch>.
func copyPackages(from, to, arch string) error {
	src, dst := filepath.Join(from, arch), filepath.Join(to, arch)
	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("reading packages: %w", err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil { // #nosec G301 -- build output, not secrets
		return err
	}
	index := false
	for _, e := range entries {
		if err := copyFile(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
		index = index || e.Name() == "APKINDEX.tar.gz"
	}
	if !index {
		return fmt.Errorf("%s has no APKINDEX.tar.gz", src)
	}
	return nil
}

// copyFile copies one regular file. Anything else, symlinks included, is
// refused: a stage arrives from another machine.
func copyFile(from, to string) (err error) {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", from)
	}
	in, err := os.Open(from) // #nosec G304 -- a build output or a file of the operator's --from directory, checked above
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G302 G304 -- packages and public keys, not secrets
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	_, err = io.Copy(out, in)
	return err
}

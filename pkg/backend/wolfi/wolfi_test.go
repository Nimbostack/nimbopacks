package wolfi

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nimbostack/nimbopacks/internal/types"
	"github.com/Nimbostack/nimbopacks/pkg/backend"
)

func TestBackend_Name(t *testing.T) {
	b := &Backend{}
	if b.Name() != "wolfi" {
		t.Errorf("Name() = %q, want %q", b.Name(), "wolfi")
	}
}

func TestBackend_Available_ReturnsBool(t *testing.T) {
	b := &Backend{}
	ok, reason := b.Available(t.Context())
	// We can't assert a specific value since the test environment may or may not
	// have melange/apko. Verify the contract: if unavailable, reason must be set.
	if !ok && reason == "" {
		t.Error("Available() = false with empty reason; reason must explain why")
	}
}

func TestFindApkoSBOM_Found(t *testing.T) {
	dir := t.TempDir()
	// apko writes sbom-<arch>.spdx.json for the arch-specific SBOM.
	if err := os.WriteFile(filepath.Join(dir, "sbom-x86_64.spdx.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Also write the index file, which should be skipped.
	if err := os.WriteFile(filepath.Join(dir, "sbom-index.spdx.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := findApkoSBOM(dir)
	if got == "" {
		t.Fatal("findApkoSBOM returned empty, expected path to sbom-x86_64.spdx.json")
	}
	if strings.Contains(got, "sbom-index.spdx.json") {
		t.Errorf("findApkoSBOM returned index file %q; should return arch-specific SBOM", got)
	}
	if !strings.HasSuffix(got, "sbom-x86_64.spdx.json") {
		t.Errorf("findApkoSBOM = %q, want path ending in sbom-x86_64.spdx.json", got)
	}
}

func TestFindApkoSBOM_Empty(t *testing.T) {
	dir := t.TempDir()
	got := findApkoSBOM(dir)
	if got != "" {
		t.Errorf("findApkoSBOM on empty dir = %q, want empty string", got)
	}
}

func TestFindApkoSBOM_IndexOnly(t *testing.T) {
	dir := t.TempDir()
	// Only the index file — no arch-specific SBOM.
	if err := os.WriteFile(filepath.Join(dir, "sbom-index.spdx.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := findApkoSBOM(dir)
	if got != "" {
		t.Errorf("findApkoSBOM with index-only = %q, want empty string", got)
	}
}

func TestBuiltArch_Found(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "x86_64"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := builtArch(dir)
	if got != "x86_64" {
		t.Errorf("builtArch = %q, want %q", got, "x86_64")
	}
}

func TestBuiltArch_Empty(t *testing.T) {
	dir := t.TempDir()
	got := builtArch(dir)
	if got != "" {
		t.Errorf("builtArch on empty dir = %q, want empty string", got)
	}
}

func TestToolchainPath(t *testing.T) {
	home, _ := os.UserHomeDir()
	got := toolchainPath("melange")
	if !strings.HasPrefix(got, home) {
		t.Errorf("toolchainPath(%q) = %q, expected path under home dir %q", "melange", got, home)
	}
	if !strings.HasSuffix(got, "melange") {
		t.Errorf("toolchainPath(%q) = %q, expected path to end with binary name", "melange", got)
	}
}

// stubLookPath makes lookPath find only the named binaries.
func stubLookPath(t *testing.T, present ...string) {
	t.Helper()
	orig := lookPath
	t.Cleanup(func() { lookPath = orig })
	lookPath = func(file string) (string, error) {
		if slices.Contains(present, file) {
			return "/usr/bin/" + file, nil
		}
		return "", exec.ErrNotFound
	}
}

func TestSelectMelangeRunner(t *testing.T) {
	cases := []struct {
		name      string
		present   []string
		requested string
		wantArgs  []string
		wantErr   string
	}{
		{name: "default uses bubblewrap", present: []string{"bwrap", "docker"}},
		{name: "explicit bubblewrap", present: []string{"bwrap"}, requested: "bubblewrap"},
		// RUN-1: docker on PATH must not be picked when bwrap is missing.
		{name: "no bwrap, docker present, not requested", present: []string{"docker"}, wantErr: "--runner docker"},
		{name: "no bwrap, bubblewrap requested", present: []string{"docker"}, requested: "bubblewrap", wantErr: "bubblewrap (bwrap) not found"},
		{name: "docker on request", requested: "docker", wantArgs: []string{"--runner", "docker"}},
		{name: "unknown runner", present: []string{"bwrap"}, requested: "lima", wantErr: "not supported by the wolfi backend"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubLookPath(t, tc.present...)
			args, label, err := selectMelangeRunner(tc.requested)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v (args %v)", tc.wantErr, err, args)
				}
				if args != nil {
					t.Errorf("args %v returned alongside an error", args)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(args, tc.wantArgs) {
				t.Errorf("args = %v, want %v", args, tc.wantArgs)
			}
			if label == "" {
				t.Error("empty runner label: the runner must always be printed")
			}
		})
	}
}

// TestBuildPackageRefusesDockerFallback is RUN-1's regression test at the
// backend boundary: with no bwrap and docker present, BuildPackage fails
// before it writes or runs anything.
func TestBuildPackageRefusesDockerFallback(t *testing.T) {
	stubLookPath(t, "docker")
	workDir := t.TempDir()
	_, err := (&Backend{}).BuildPackage(t.Context(), &types.BuildPlan{}, backend.BuildOpts{WorkDir: workDir, SourceDir: t.TempDir()})
	if !errors.Is(err, errNoBubblewrap) {
		t.Fatalf("want errNoBubblewrap, got %v", err)
	}
	if entries, _ := os.ReadDir(workDir); len(entries) != 0 {
		t.Errorf("BuildPackage wrote %d entries before failing", len(entries))
	}
}

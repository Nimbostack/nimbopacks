package wolfi

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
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

// toolCall is one command recorded by fakeTools.
type toolCall struct {
	env  []string
	args []string // args[0] is the tool
}

const fakeIndex = `{"schemaVersion":2}`

// fakeTools replaces melange and apko. Its apko writes the tarball and SBOMs a
// real one would, and publish reports pushed ("" = the matching digest).
func fakeTools(t *testing.T, pushed string) *[]toolCall {
	t.Helper()
	orig := runTool
	t.Cleanup(func() { runTool = orig })
	calls := &[]toolCall{}
	runTool = func(_ context.Context, env []string, stdout io.Writer, name string, args ...string) error {
		*calls = append(*calls, toolCall{env, append([]string{name}, args...)})
		if name != "apko" {
			return nil
		}
		flag := func(name string) string { return args[slices.Index(args, name)+1] }
		if args[0] == "publish" {
			digest := pushed
			if digest == "" {
				digest = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(fakeIndex)))
			}
			fmt.Fprintln(stdout, args[2]+"@"+digest)
			return nil
		}
		f, err := os.Create(args[3])
		if err != nil {
			return err
		}
		defer f.Close()
		tw := tar.NewWriter(f)
		if err := tw.WriteHeader(&tar.Header{Name: "index.json", Size: int64(len(fakeIndex)), Mode: 0o644}); err != nil {
			return err
		}
		if _, err := tw.Write([]byte(fakeIndex)); err != nil {
			return err
		}
		for arch := range strings.SplitSeq(flag("--arch"), ",") {
			if err := os.WriteFile(filepath.Join(flag("--sbom-path"), "sbom-"+arch+".spdx.json"), []byte("{}"), 0o644); err != nil {
				return err
			}
		}
		return tw.Close()
	}
	return calls
}

func assemble(t *testing.T, opts backend.ImageOpts, archs ...string) (*backend.ImageResult, error) {
	t.Helper()
	opts.OutputDir = t.TempDir()
	return (&Backend{}).AssembleImage(t.Context(), &types.BuildPlan{}, &backend.BuildResult{
		PackagesDir:    filepath.Join(t.TempDir(), "packages"),
		PublicKeyPaths: []string{"/k/a.rsa.pub", "/k/b.rsa.pub"},
		Archs:          archs,
	}, opts)
}

// An image without SBOMs looks like a file of the project to the next build.
func TestAssembleImage_FailureLeavesNoImage(t *testing.T) {
	old := runTool
	t.Cleanup(func() { runTool = old })
	out := t.TempDir()
	tarball := filepath.Join(out, "image.tar")
	for _, name := range []string{"image.tar", "sbom-x86_64.spdx.json", "sbom-aarch64.spdx.json", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(out, name), []byte("earlier"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runTool = func(context.Context, []string, io.Writer, string, ...string) error {
		if _, err := os.Stat(tarball); !os.IsNotExist(err) {
			t.Errorf("the earlier image was still there: %v", err)
		}
		return errors.Join(os.WriteFile(tarball, nil, 0o600), os.WriteFile(filepath.Join(out, "sbom-x86_64.spdx.json"), nil, 0o600), errors.New("apko failed"))
	}
	_, err := (&Backend{}).AssembleImage(t.Context(), &types.BuildPlan{}, &backend.BuildResult{
		PackagesDir: filepath.Join(t.TempDir(), "packages"), Archs: []string{"x86_64"},
	}, backend.ImageOpts{OutputDir: out})
	if err == nil {
		t.Fatal("expected an error")
	}
	if left, err := filepath.Glob(filepath.Join(out, "*")); err != nil || !slices.Equal(left, []string{filepath.Join(out, "notes.txt")}) {
		t.Errorf("left %q, %v; want only notes.txt", left, err)
	}
}

func TestBuildPackage_OneRunPerArch(t *testing.T) {
	stubLookPath(t, "bwrap")
	setHost(t, "darwin", "arm64", nil) // no emulation check
	calls := fakeTools(t, "")
	work := t.TempDir()
	res, err := (&Backend{}).BuildPackage(t.Context(), &types.BuildPlan{}, backend.BuildOpts{
		WorkDir: work, SourceDir: t.TempDir(), Archs: []string{"x86_64", "aarch64"},
		Env: map[string]string{"B": "2", "A": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range *calls {
		got = append(got, c.args[1]+" "+c.args[len(c.args)-1])
	}
	key := filepath.Join(work, "melange-x86_64-aarch64.rsa")
	if want := []string{"keygen " + key, "build x86_64", "build aarch64"}; !slices.Equal(got, want) {
		t.Errorf("commands = %v, want %v", got, want)
	}
	if !slices.Equal(res.Archs, []string{"x86_64", "aarch64"}) || !slices.Equal(res.PublicKeyPaths, []string{key + ".pub"}) {
		t.Errorf("result = %+v", res)
	}
	if env, _ := os.ReadFile(filepath.Join(work, "melange.env")); string(env) != "A=1\nB=2\n" {
		t.Errorf("env file = %q, want sorted keys", env)
	}
}

func TestBuildPackage_Archs(t *testing.T) {
	stubLookPath(t, "bwrap")
	setHost(t, "darwin", "arm64", nil)
	fakeTools(t, "")
	res, err := (&Backend{}).BuildPackage(t.Context(), &types.BuildPlan{}, backend.BuildOpts{WorkDir: t.TempDir(), SourceDir: t.TempDir(), Platform: "x86_64"})
	if err != nil || !slices.Equal(res.Archs, []string{"x86_64"}) {
		t.Errorf("the deprecated Platform must still work: %+v, %v", res, err)
	}
	if _, err := (&Backend{}).BuildPackage(t.Context(), &types.BuildPlan{}, backend.BuildOpts{WorkDir: t.TempDir(), SourceDir: t.TempDir()}); err == nil {
		t.Error("want an error when no architecture is requested")
	}
}

func TestAssembleImage(t *testing.T) {
	calls := fakeTools(t, "")
	res, err := assemble(t, backend.ImageOpts{Tag: "r.example/app:1"}, "x86_64", "aarch64")
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("without --push only apko build may run, got %v", *calls)
	}
	line := strings.Join((*calls)[0].args, " ")
	for _, want := range []string{"--arch x86_64,aarch64", "--keyring-append /k/a.rsa.pub", "--keyring-append /k/b.rsa.pub"} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in %s", want, line)
		}
	}
	if len(res.SBOMs) != 2 || res.SBOMs[0].Arch != "x86_64" || res.SBOMs[1].Arch != "aarch64" || res.SBOMPath != "" {
		t.Errorf("SBOMs = %+v, SBOMPath = %q", res.SBOMs, res.SBOMPath)
	}
	if res, err = assemble(t, backend.ImageOpts{}, "x86_64"); err != nil || res.SBOMPath != res.SBOMs[0].Path {
		t.Errorf("single arch must still set SBOMPath: %+v, %v", res, err)
	}
}

func TestAssembleImage_Push(t *testing.T) {
	calls := fakeTools(t, "")
	res, err := assemble(t, backend.ImageOpts{Tag: "r.example/app:1", Push: true}, "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || (*calls)[1].args[1] != "publish" {
		t.Fatalf("calls = %v", *calls)
	}
	if !strings.HasPrefix(res.Digest, "sha256:") {
		t.Errorf("Digest = %q", res.Digest)
	}

	other := "sha256:" + strings.Repeat("0", 64)
	fakeTools(t, other)
	if _, err := assemble(t, backend.ImageOpts{Tag: "r.example/app:1", Push: true}, "x86_64"); err == nil || !strings.Contains(err.Error(), other) {
		t.Errorf("a different pushed digest must fail the build, got %v", err)
	}
	if _, err := assemble(t, backend.ImageOpts{Push: true}, "x86_64"); err == nil {
		t.Error("a push without a tag must fail")
	}
}

func TestPublishedDigest(t *testing.T) {
	good := "sha256:" + strings.Repeat("a", 64)
	if got, err := publishedDigest("r.example/app@" + good + "\n"); err != nil || got != good {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []string{"", "r.example/app:1", "a@" + good + "\nb@" + good} {
		if _, err := publishedDigest(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

// setHost simulates a host. handlers maps binfmt_misc file names to content;
// nil means binfmt_misc is not mounted.
func setHost(t *testing.T, goos, goarch string, handlers map[string]string) {
	t.Helper()
	origOS, origArch, origDir := hostOS, hostArch, binfmtDir
	t.Cleanup(func() { hostOS, hostArch, binfmtDir = origOS, origArch, origDir })
	hostOS, hostArch, binfmtDir = goos, goarch, t.TempDir()
	if handlers == nil {
		return
	}
	handlers["status"] = "enabled\n"
	for name, content := range handlers {
		if err := os.WriteFile(filepath.Join(binfmtDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckEmulation(t *testing.T) {
	const ok = "enabled\ninterpreter /usr/bin/qemu-aarch64-static\nflags: F\noffset 0\n"
	cases := []struct {
		name, goos, goarch, arch string
		handlers                 map[string]string
		wantErr                  string
	}{
		{name: "native", goos: "linux", goarch: "amd64", arch: "x86_64", handlers: map[string]string{}},
		{name: "registered", goos: "linux", goarch: "amd64", arch: "aarch64", handlers: map[string]string{"qemu-aarch64": ok}},
		{name: "rosetta", goos: "linux", goarch: "arm64", arch: "x86_64", handlers: map[string]string{"rosetta": ok}},
		{name: "not registered", goos: "linux", goarch: "amd64", arch: "aarch64", handlers: map[string]string{}, wantErr: "--stage packages"},
		{name: "no F flag", goos: "linux", goarch: "amd64", arch: "aarch64", handlers: map[string]string{"qemu-aarch64": strings.Replace(ok, "F", "OC", 1)}, wantErr: "F (fix-binary)"},
		{name: "disabled", goos: "linux", goarch: "amd64", arch: "aarch64", handlers: map[string]string{"qemu-aarch64": strings.Replace(ok, "enabled", "disabled", 1)}, wantErr: "disabled"},
		{name: "binfmt not visible", goos: "linux", goarch: "amd64", arch: "aarch64"},
		{name: "macOS", goos: "darwin", goarch: "arm64", arch: "x86_64"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setHost(t, tc.goos, tc.goarch, tc.handlers)
			err := checkEmulation(tc.arch)
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("want %q, got %v", tc.wantErr, err)
			}
		})
	}
}

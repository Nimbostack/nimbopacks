package pipeline

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nimbostack/nimbopacks/internal/cache"
	"github.com/Nimbostack/nimbopacks/internal/types"
	"github.com/Nimbostack/nimbopacks/pkg/backend"
	_ "github.com/Nimbostack/nimbopacks/pkg/packs/golang" // registers the go pack
)

func TestResolveArchs(t *testing.T) {
	x, a := "x86_64", "aarch64"
	cases := []struct {
		name                  string
		configured, requested []string
		goarch                string
		want                  []string
		wantErr               string
	}{
		{name: "native amd64", goarch: "amd64", want: []string{x}},
		{name: "native arm64", goarch: "arm64", want: []string{a}},
		{name: "unsupported host", goarch: "riscv64", wantErr: "pass --arch"},
		{name: "unsupported host with --arch", goarch: "riscv64", requested: []string{a}, want: []string{a}},
		{name: "flag only", goarch: "amd64", requested: []string{a, x}, want: []string{x, a}},
		{name: "config only", goarch: "amd64", configured: []string{a, x}, want: []string{x, a}},
		{name: "subset", goarch: "amd64", configured: []string{x, a}, requested: []string{a}, want: []string{a}},
		{name: "not a subset", goarch: "amd64", configured: []string{x}, requested: []string{a}, wantErr: "not in image.archs"},
		{name: "bad flag", goarch: "amd64", requested: []string{"arm64"}, wantErr: "use aarch64"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveArchs(tc.configured, tc.requested, tc.goarch)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestCheckFlags(t *testing.T) {
	cases := []struct {
		name    string
		opts    BuildOptions
		wantErr string
	}{
		{name: "plain"},
		{name: "push with tag", opts: BuildOptions{Push: true, Tag: "r/a:1"}},
		{name: "push without tag", opts: BuildOptions{Push: true}, wantErr: "--push needs --tag"},
		{name: "image push without tag", opts: BuildOptions{Stage: StageImage, From: []string{"a"}, Push: true}, wantErr: "--push needs --tag"},
		{name: "from without stage", opts: BuildOptions{From: []string{"a"}}, wantErr: "--from needs"},
		{name: "packages without output", opts: BuildOptions{Stage: StagePackages}, wantErr: "needs --output"},
		{name: "packages with push", opts: BuildOptions{Stage: StagePackages, OutputDir: "o", Push: true, Tag: "t"}, wantErr: "builds no image"},
		{name: "image without from", opts: BuildOptions{Stage: StageImage}, wantErr: "at least one --from"},
		{name: "unknown", opts: BuildOptions{Stage: "x"}, wantErr: "not supported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.opts.checkFlags()
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("want %q, got %v", tc.wantErr, err)
			}
		})
	}
}

// fakeBackend writes one package per arch and records its inputs.
type fakeBackend struct {
	builds []backend.BuildOpts
	files  []string // in the source directory of the last build
	images []*backend.BuildResult
}

func (*fakeBackend) Name() string                             { return "fake" }
func (*fakeBackend) Available(context.Context) (bool, string) { return true, "" }
func (*fakeBackend) CheckUpdates(context.Context, []string, *types.UpdateConfig) ([]types.PackageUpdate, error) {
	return nil, nil
}

func (f *fakeBackend) BuildPackage(_ context.Context, _ *types.BuildPlan, o backend.BuildOpts) (*backend.BuildResult, error) {
	f.builds = append(f.builds, o)
	f.files = nil
	if err := fs.WalkDir(os.DirFS(o.SourceDir), ".", func(name string, _ fs.DirEntry, err error) error {
		f.files = append(f.files, name)
		return err
	}); err != nil {
		return nil, err
	}
	packages := filepath.Join(o.WorkDir, "packages")
	for _, arch := range o.Archs {
		if err := os.MkdirAll(filepath.Join(packages, arch), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(packages, arch, "APKINDEX.tar.gz"), nil, 0o644); err != nil {
			return nil, err
		}
	}
	key := filepath.Join(o.WorkDir, "melange-"+strings.Join(o.Archs, "-")+".rsa.pub")
	return &backend.BuildResult{PackagesDir: packages, PublicKeyPaths: []string{key}, Archs: o.Archs}, os.WriteFile(key, nil, 0o644)
}

func (f *fakeBackend) AssembleImage(_ context.Context, _ *types.BuildPlan, r *backend.BuildResult, _ backend.ImageOpts) (*backend.ImageResult, error) {
	f.images = append(f.images, r)
	return &backend.ImageResult{}, nil
}

func setup(t *testing.T, yaml string) (*fakeBackend, string) {
	t.Helper()
	cache.SetBaseDirForTesting(t.TempDir())
	t.Cleanup(func() { cache.SetBaseDirForTesting("") })
	b := &fakeBackend{}
	backend.Register(b)
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.26\n")
	writeFile(t, dir, "main.go", "package main\n\nfunc main() {}\n")
	writeFile(t, dir, "nimpack.yaml", "schema_version: \"1\"\nproject: {name: app, version: 1.0.0}\nbuild: {pack: golang}\n"+yaml)
	return b, dir
}

func TestBuild_StagedMatchesRequest(t *testing.T) {
	b, dir := setup(t, "image: {entrypoint: /usr/bin/app, archs: [aarch64, x86_64]}\n")
	var stages []string
	for _, arch := range []string{"aarch64", "x86_64"} {
		out := filepath.Join(t.TempDir(), arch)
		stages = append(stages, out)
		if _, err := Build(t.Context(), BuildOptions{SourceDir: dir, BackendName: "fake", Stage: StagePackages, Archs: []string{arch}, OutputDir: out}); err != nil {
			t.Fatal(err)
		}
	}
	if len(b.images) != 0 {
		t.Fatal("--stage packages must not assemble an image")
	}
	image := func(archs []string, from ...string) error {
		_, err := Build(t.Context(), BuildOptions{SourceDir: dir, BackendName: "fake", Stage: StageImage, From: from, Archs: archs})
		return err
	}
	if err := image(nil, stages...); err != nil {
		t.Fatal(err)
	}
	if len(b.builds) != 2 || len(b.images) != 1 || !slices.Equal(b.images[0].Archs, []string{"x86_64", "aarch64"}) || len(b.images[0].PublicKeyPaths) != 2 {
		t.Errorf("%d builds, images %+v", len(b.builds), b.images)
	}
	if err := image(nil, stages[0]); err == nil || !strings.Contains(err.Error(), "this image needs x86_64, aarch64") {
		t.Errorf("a missing stage must fail, got %v", err)
	}
	if err := image([]string{"aarch64"}, stages[0]); err != nil {
		t.Errorf("--arch may narrow the image: %v", err)
	}

	writeFile(t, dir, "nimpack.yaml", "project: {name: app, version: 1.0.0}\nbuild: {pack: golang, dependencies: [git]}\n")
	if err := image(nil, stages...); err == nil || !strings.Contains(err.Error(), "different build plan") {
		t.Errorf("a changed plan must fail, got %v", err)
	}
}

// The stages are written into the project directory, as the README shows.
func TestBuild_StagedRejectsChangedSource(t *testing.T) {
	b, dir := setup(t, "image: {entrypoint: /usr/bin/app, archs: [x86_64, aarch64]}\n")
	build := func(arch, name string) string {
		t.Helper()
		out := filepath.Join(dir, name)
		if _, err := Build(t.Context(), BuildOptions{SourceDir: dir, BackendName: "fake", Stage: StagePackages, Archs: []string{arch}, OutputDir: out}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	image := func(from ...string) error {
		_, err := Build(t.Context(), BuildOptions{SourceDir: dir, BackendName: "fake", Stage: StageImage, From: from})
		return err
	}
	amd, arm := build("x86_64", "stage-x86_64"), build("aarch64", "stage-aarch64")
	if err := image(amd, arm); err != nil {
		t.Fatalf("stages of the same source must merge: %v", err)
	}

	writeFile(t, dir, "main.go", "package main\n\nfunc main() { println(2) }\n")
	newArm := build("aarch64", "stage-aarch64-2")
	if err := image(amd, newArm); err == nil || !strings.Contains(err.Error(), "stage-x86_64") || !strings.Contains(err.Error(), "different source files") {
		t.Errorf("a stage of older source must fail, got %v", err)
	}
	if len(b.images) != 1 {
		t.Errorf("%d images assembled, want 1", len(b.images))
	}
}

// An image left in the project by an earlier build must not reach the next one.
func TestBuild_LeavesOutEarlierOutput(t *testing.T) {
	b, dir := setup(t, "image: {entrypoint: /usr/bin/app}\n")
	build := func() backend.BuildOpts {
		t.Helper()
		if _, err := Build(t.Context(), BuildOptions{SourceDir: dir, BackendName: "fake"}); err != nil {
			t.Fatal(err)
		}
		return b.builds[len(b.builds)-1]
	}
	if got := build(); got.SourceDir != dir {
		t.Errorf("a clean project was built from %s", got.SourceDir)
	}

	if err := os.Mkdir(filepath.Join(dir, "output"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "output/image.tar", "image")
	writeFile(t, dir, "output/sbom-x86_64.spdx.json", "{}")
	got := build()
	if slices.Contains(b.files, "output/image.tar") || !slices.Contains(b.files, "main.go") {
		t.Errorf("the backend was given %q", b.files)
	}
	if got.ProjectDir != dir {
		t.Errorf("project directory is %s, want %s", got.ProjectDir, dir)
	}
	if _, err := os.Stat(got.SourceDir); !os.IsNotExist(err) {
		t.Errorf("the copy of the source was left behind: %v", err)
	}
}

func TestBuild_StagePackagesNeedsOneArch(t *testing.T) {
	_, dir := setup(t, "image: {archs: [x86_64, aarch64]}\n")
	_, err := Build(t.Context(), BuildOptions{SourceDir: dir, BackendName: "fake", Stage: StagePackages, OutputDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "one architecture at a time") {
		t.Fatalf("got %v", err)
	}
}

func TestBuild_SourceHostRefusedBeforeBuild(t *testing.T) {
	b, dir := setup(t, "source:\n  git: {url: \"https://evil.example/a\", commit: 1a81040fedf764d63b75361fb1858e730e17074a}\n")
	opts := BuildOptions{SourceDir: dir, BackendName: "fake"}
	opts.Source.AllowedHosts = []string{"github.com"}
	if _, err := Build(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "NIMBOPACKS_SOURCE_HOSTS") {
		t.Fatalf("got %v", err)
	}
	if len(b.builds) != 0 {
		t.Error("the build must not start")
	}
}

func TestSourceMetadata(t *testing.T) {
	src := &types.SourceConfig{Git: &types.GitSource{URL: "u", Commit: "c"}}
	if env := sourceEnv(src); len(env) != 2 || env["NIMBOPACKS_SOURCE_COMMIT"] != "c" {
		t.Errorf("env = %v", env)
	}
	plan := &types.BuildPlan{}
	plan.Apko.Annotations = map[string]string{"org.opencontainers.image.source": "from image.labels"}
	annotateSource(plan, src)
	if got := plan.Apko.Annotations; got["org.opencontainers.image.source"] != "from image.labels" || got["org.opencontainers.image.revision"] != "c" {
		t.Errorf("annotations = %v", got)
	}
}

package golangpack

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetect_NoGoMod(t *testing.T) {
	p := &Pack{}
	res, err := p.Detect(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if res != nil {
		t.Fatal("expected nil")
	}
}

func TestDetect_BasicProject(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module github.com/example/myapp\n\ngo 1.22\n")
	writeFile(t, dir, "main.go", "package main\nfunc main() {}\n")

	p := &Pack{}
	res, err := p.Detect(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if res == nil {
		t.Fatal("expected result")
	}
	if res.Confidence < 0.8 {
		t.Errorf("low confidence: %f", res.Confidence)
	}
	if res.Metadata["module_path"] != "github.com/example/myapp" {
		t.Errorf("wrong module: %s", res.Metadata["module_path"])
	}
	if res.SuggestedTemplate != "go" {
		t.Errorf("expected go template, got %s", res.SuggestedTemplate)
	}
}

func TestDetect_CmdLayout(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module github.com/example/multi\ngo 1.22\n")
	writeFile(t, dir, "cmd/server/main.go", "package main\nfunc main() {}\n")

	p := &Pack{}
	res, _ := p.Detect(t.Context(), dir)
	if res.Metadata["entrypoint"] != "./cmd/server" {
		t.Errorf("expected ./cmd/server, got %s", res.Metadata["entrypoint"])
	}
	if res.Confidence < 0.9 {
		t.Errorf("expected >= 0.9, got %f", res.Confidence)
	}
}

func TestDetect_GRPCSuggestsTemplate(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/svc\ngo 1.22\nrequire google.golang.org/grpc v1.60.0\n")

	p := &Pack{}
	res, _ := p.Detect(t.Context(), dir)
	if res.SuggestedTemplate != "go-grpc" {
		t.Errorf("expected go-grpc, got %s", res.SuggestedTemplate)
	}
}

func TestGenerateConfig(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module github.com/example/myapp\ngo 1.22\n")

	p := &Pack{}
	det, _ := p.Detect(t.Context(), dir)
	cfg, err := p.GenerateConfig(t.Context(), dir, det, "go")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Project.Name != "myapp" {
		t.Errorf("expected myapp, got %s", cfg.Project.Name)
	}
	if cfg.Build.Pack != "golang" {
		t.Errorf("expected go pack, got %s", cfg.Build.Pack)
	}
}

func TestPlan(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module github.com/example/myapp\ngo 1.22\n")

	p := &Pack{}
	det, _ := p.Detect(t.Context(), dir)
	cfg, _ := p.GenerateConfig(t.Context(), dir, det, "go")
	plan, err := p.Plan(t.Context(), dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Melange.Package.Name != "myapp" {
		t.Errorf("expected myapp, got %s", plan.Melange.Package.Name)
	}
	if len(plan.Melange.Pipeline) == 0 {
		t.Error("expected pipeline steps")
	}
	if plan.Apko.Entrypoint.Command != "/usr/bin/myapp" {
		t.Errorf("expected /usr/bin/myapp, got %s", plan.Apko.Entrypoint.Command)
	}
}

func TestPlan_GoOptions(t *testing.T) {
	tests := []struct {
		name    string
		options map[string]string
		want    map[string]string
	}{
		{"both", map[string]string{"CGO_ENABLED": "0", "GOFLAGS": "-trimpath", "ENTRYPOINT": "./cmd/a"}, map[string]string{"CGO_ENABLED": "0", "GOFLAGS": "-trimpath"}},
		{"cgo on", map[string]string{"CGO_ENABLED": "1"}, map[string]string{"CGO_ENABLED": "1"}},
		{"neither", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &types.NimpackConfig{Project: types.ProjectMeta{Name: "a", Version: "1"}, Build: types.BuildConfig{Options: tt.options}}
			plan, err := (&Pack{}).Plan(t.Context(), t.TempDir(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if got := plan.Melange.Environment.Environment; !maps.Equal(got, tt.want) {
				t.Errorf("environment = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPlan_GoflagsTags(t *testing.T) {
	for goflags, want := range map[string]string{
		"":                                "",
		"-trimpath":                       "",
		"-trimpath -tags=feature":         "feature",
		"--tags=a,b -mod=mod":             "a,b",
		"-tags=first -tags=second":        "second",
		"-ldflags=-X=main.tags=x -a=tags": "",
	} {
		cfg := &types.NimpackConfig{
			Project: types.ProjectMeta{Name: "a", Version: "1"},
			Build:   types.BuildConfig{Options: map[string]string{"GOFLAGS": goflags}},
		}
		for _, artifacts := range [][]types.Artifact{nil, {{Name: "b", Source: "./cmd/b"}}} {
			cfg.Artifacts = artifacts
			plan, err := (&Pack{}).Plan(t.Context(), t.TempDir(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if got := plan.Melange.Pipeline[0].With["tags"]; got != want {
				t.Errorf("GOFLAGS %q, %d artifacts: tags = %q, want %q", goflags, len(artifacts), got, want)
			}
		}
	}
}

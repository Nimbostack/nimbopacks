package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nimbostack/nimbopacks/internal/config"
)

// otherStart holds the templates that deliberately start the application in
// another way than the sample does.
var otherStart = map[string][]string{
	"python-django":  {"python3", "-m", "gunicorn", "config.wsgi", "--bind=0.0.0.0:8000", "--workers=4"},
	"python-fastapi": {"python3", "-m", "uvicorn", "app.main:app", "--host=0.0.0.0", "--port=8000"},
}

// A new user's first command is `nimbopacks init --detect`, run inside the
// project. For every sample it must find the template and start command of the
// sample's own nimpack.yaml, although the directory has another name.
func TestInitDetect_EverySample(t *testing.T) {
	samples, err := filepath.Abs("../../samples")
	if err != nil {
		t.Fatal(err)
	}
	var found int
	err = filepath.WalkDir(samples, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != config.DefaultFilename {
			return err
		}
		found++
		dir := filepath.Dir(path)
		name, err := filepath.Rel(samples, dir)
		if err != nil {
			return err
		}
		t.Run(filepath.ToSlash(name), func(t *testing.T) {
			want, err := config.Load(dir, "")
			if err != nil {
				t.Fatal(err)
			}
			project := filepath.Join(t.TempDir(), "renamed")
			if err := os.CopyFS(project, os.DirFS(dir)); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(project, config.DefaultFilename)); err != nil {
				t.Fatal(err)
			}
			t.Chdir(project)
			if err := runDetectAndGenerate(".", false); err != nil {
				t.Fatal(err)
			}
			got, err := config.Load(".", "")
			if err != nil {
				t.Fatal(err)
			}
			if got == nil {
				t.Fatal("the project was not detected")
			}
			if err := config.ValidateProject(project, got); err != nil {
				t.Errorf("the generated config is invalid: %v", err)
			}
			if want.Build.Template != "" && got.Build.Template != want.Build.Template {
				t.Errorf("template = %q, want %q", got.Build.Template, want.Build.Template)
			}
			// The sample has no Gradle wrapper, which the template uses.
			if name == filepath.Join("java", "gradle") {
				want.Build.Dependencies = []string{"openjdk-21", "build-base"}
			}
			if !slices.Equal(got.Build.Dependencies, want.Build.Dependencies) {
				t.Errorf("build dependencies = %q, want %q", got.Build.Dependencies, want.Build.Dependencies)
			}
			// The showcases add packages to have something to show.
			if !strings.HasPrefix(name, "showcase") && !slices.Equal(got.Image.Packages, want.Image.Packages) {
				t.Errorf("image packages = %q, want %q", got.Image.Packages, want.Image.Packages)
			}
			// A Go binary is named after the module, not the sample.
			if want.Build.Pack == "golang" {
				return
			}
			gotStart := append([]string{got.Image.Entrypoint}, got.Image.Cmd...)
			wantStart := append([]string{want.Image.Entrypoint}, want.Image.Cmd...)
			if start, ok := otherStart[got.Build.Template]; ok {
				wantStart = start
			}
			if !slices.Equal(gotStart, wantStart) {
				t.Errorf("starts %q, want %q", gotStart, wantStart)
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 27 {
		t.Errorf("tested %d samples, want all of them", found)
	}
}

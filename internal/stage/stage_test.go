package stage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func expected(t *testing.T) Metadata {
	t.Helper()
	cfg := &types.NimpackConfig{
		Project: types.ProjectMeta{Name: "app", Version: "1.0.0"},
		Source:  &types.SourceConfig{Git: &types.GitSource{Commit: "abc"}},
	}
	plan := &types.BuildPlan{Melange: types.MelangeConfig{Package: types.MelangePackage{Name: "app"}}}
	src := t.TempDir()
	write(t, filepath.Join(src, "main.go"), "package main\n")
	m, err := Expect(cfg, plan, src)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func makeStage(t *testing.T, arch string) string {
	t.Helper()
	build := t.TempDir()
	write(t, filepath.Join(build, "packages", arch, "app-1.0.0-r0.apk"), "apk "+arch)
	write(t, filepath.Join(build, "packages", arch, "APKINDEX.tar.gz"), "index "+arch)
	key := filepath.Join(build, "melange-"+arch+".rsa.pub")
	write(t, key, "key "+arch)
	m := expected(t)
	m.Arch = arch
	dir := filepath.Join(t.TempDir(), "stage")
	if err := Write(dir, m, filepath.Join(build, "packages"), key); err != nil {
		t.Fatal(err)
	}
	return dir
}

func editMetadata(t *testing.T, dir string, edit func(m map[string]any)) {
	t.Helper()
	path := filepath.Join(dir, "stage.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	if data, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	write(t, path, string(data))
}

func TestMerge_RoundTrip(t *testing.T) {
	arm, amd := makeStage(t, "aarch64"), makeStage(t, "x86_64")
	work := t.TempDir()
	got, err := Merge([]string{arm, amd}, expected(t), work)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Archs, []string{"x86_64", "aarch64"}) {
		t.Errorf("Archs = %v, want canonical order whatever the --from order", got.Archs)
	}
	for i, arch := range got.Archs {
		apk, _ := os.ReadFile(filepath.Join(got.PackagesDir, arch, "app-1.0.0-r0.apk"))
		key, _ := os.ReadFile(got.PublicKeys[i])
		if string(apk) != "apk "+arch || string(key) != "key "+arch {
			t.Errorf("%s: apk %q, key %q", arch, apk, key)
		}
	}
}

func TestMerge_Rejects(t *testing.T) {
	set := func(key string, value any) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			editMetadata(t, dir, func(m map[string]any) { m[key] = value })
		}
	}
	cases := map[string]struct {
		tamper  func(t *testing.T, dir string)
		wantErr string
	}{
		"name":         {set("name", "other"), "project.name"},
		"version":      {set("version", "2"), "project.version"},
		"commit":       {set("commit", "def"), "source.git.commit"},
		"plan":         {set("plan_sha256", "00"), "different build plan"},
		"source":       {set("source_sha256", "00"), "different source files"},
		"no source":    {set("source_sha256", ""), "different source files"},
		"schema":       {set("schema", "2"), "schema"},
		"arch":         {set("arch", "../../etc"), "unsupported arch"},
		"key path":     {set("key_file", "../key.rsa.pub"), "invalid key file"},
		"key is stage": {set("key_file", "stage.json"), "invalid key file"},
		"unknown key":  {set("extra", 1), "unknown field"},
		"arch swapped": {set("arch", "aarch64"), "reading packages"},
		"no metadata": {func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, "stage.json")); err != nil {
				t.Fatal(err)
			}
		}, "stage.json"},
		"symlinked package": {func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Symlink("/etc/passwd", filepath.Join(dir, "packages/x86_64/evil.apk")); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
		"no index": {func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, "packages/x86_64/APKINDEX.tar.gz")); err != nil {
				t.Fatal(err)
			}
		}, "no APKINDEX"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := makeStage(t, "x86_64")
			tc.tamper(t, dir)
			if _, err := Merge([]string{dir}, expected(t), t.TempDir()); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want %q, got %v", tc.wantErr, err)
			}
		})
	}
	t.Run("duplicate arch", func(t *testing.T) {
		if _, err := Merge([]string{makeStage(t, "x86_64"), makeStage(t, "x86_64")}, expected(t), t.TempDir()); err == nil || !strings.Contains(err.Error(), "both for x86_64") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("duplicate key name", func(t *testing.T) {
		a, b := makeStage(t, "x86_64"), makeStage(t, "aarch64")
		editMetadata(t, b, func(m map[string]any) { m["key_file"] = "melange-x86_64.rsa.pub" })
		if _, err := Merge([]string{a, b}, expected(t), t.TempDir()); err == nil || !strings.Contains(err.Error(), "key name") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestWrite_RefusesExistingStage(t *testing.T) {
	dir := makeStage(t, "x86_64")
	if err := Write(dir, expected(t), t.TempDir(), "k.rsa.pub"); err == nil || !strings.Contains(err.Error(), "already contains") {
		t.Fatalf("got %v", err)
	}
}

package stage

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func digest(t *testing.T, dir string) string {
	t.Helper()
	d, err := sourceDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func sourceTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "main.go"), "package main\n")
	write(t, filepath.Join(dir, "sub", "a.txt"), "a")
	if err := os.Symlink("main.go", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSourceDigest_Changes(t *testing.T) {
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]func(t *testing.T, dir string){
		"content": func(t *testing.T, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "main.go"), "package main // v2\n")
		},
		"added": func(t *testing.T, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "new.go"), "")
		},
		"removed": func(t *testing.T, dir string) {
			t.Helper()
			must(t, os.Remove(filepath.Join(dir, "sub", "a.txt")))
		},
		"renamed": func(t *testing.T, dir string) {
			t.Helper()
			must(t, os.Rename(filepath.Join(dir, "sub", "a.txt"), filepath.Join(dir, "sub", "b.txt")))
		},
		"executable": func(t *testing.T, dir string) {
			t.Helper()
			must(t, os.Chmod(filepath.Join(dir, "main.go"), 0o755))
		},
		"link target": func(t *testing.T, dir string) {
			t.Helper()
			must(t, os.Remove(filepath.Join(dir, "link")))
			must(t, os.Symlink("sub/a.txt", filepath.Join(dir, "link")))
		},
		"link becomes file": func(t *testing.T, dir string) {
			t.Helper()
			must(t, os.Remove(filepath.Join(dir, "link")))
			write(t, filepath.Join(dir, "link"), "main.go")
		},
		// Names nimbopacks also uses for its output are still source on their own.
		"own packages dir": func(t *testing.T, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "packages", "x86_64", "a"), "")
		},
		"own stage.json": func(t *testing.T, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "stage.json"), "{}")
		},
		"own image.tar": func(t *testing.T, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "image.tar"), "")
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			dir := sourceTree(t)
			before := digest(t, dir)
			change(t, dir)
			if digest(t, dir) == before {
				t.Error("the digest did not change")
			}
		})
	}
}

func TestSourceDigest_SameAcrossMachines(t *testing.T) {
	want := digest(t, sourceTree(t))

	dir := sourceTree(t) // another path
	write(t, filepath.Join(dir, ".git", "HEAD"), "differs per checkout")
	write(t, filepath.Join(dir, "sub", ".git"), "gitdir: /elsewhere")
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "main.go"), 0o600); err != nil { // another umask
		t.Fatal(err)
	}
	if got := digest(t, dir); got != want {
		t.Errorf("got %s, want %s", got, want)
	}

	// The project may be named through a symlink.
	link := filepath.Join(t.TempDir(), "project")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if got := digest(t, link); got != want {
		t.Errorf("through a symlink: got %s, want %s", got, want)
	}
}

// The documented commands write stages and images into the project directory.
func TestSourceDigest_SkipsOwnOutput(t *testing.T) {
	dir := sourceTree(t)
	want := digest(t, dir)

	if err := os.CopyFS(filepath.Join(dir, "artifacts", "stage-x86_64"), os.DirFS(makeStage(t, "x86_64"))); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "out", "image.tar"), "image")
	write(t, filepath.Join(dir, "out", "sbom-x86_64.spdx.json"), "{}")
	write(t, filepath.Join(dir, "out", "sbom-index.spdx.json"), "{}")
	if got := digest(t, dir); got != want {
		t.Errorf("got %s, want %s", got, want)
	}

	// Only the files nimbopacks wrote are skipped, not what lies beside them.
	for _, beside := range []string{"out/main.go", "artifacts/stage-x86_64/main.go", "artifacts/stage-x86_64/packages/main.go"} {
		path := filepath.Join(dir, beside)
		write(t, path, "source")
		if digest(t, dir) == want {
			t.Errorf("%s was skipped", beside)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSourceDigest_MissingDir(t *testing.T) {
	if _, err := sourceDigest(filepath.Join(t.TempDir(), "none")); err == nil || !strings.Contains(err.Error(), "none") {
		t.Fatalf("got %v", err)
	}
}

func TestWithoutOutput_NothingToLeaveOut(t *testing.T) {
	dir, work := sourceTree(t), t.TempDir()
	// A file with the name alone is the project's own.
	write(t, filepath.Join(dir, "output", "image.tar"), "a fixture")
	got, skipped, err := WithoutOutput(dir, work)
	if err != nil {
		t.Fatal(err)
	}
	if got != dir || len(skipped) != 0 {
		t.Errorf("got %s without %q, want the project itself", got, skipped)
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Errorf("work directory has %v, %v", entries, err)
	}
}

func TestWithoutOutput_LeavesOutEarlierBuilds(t *testing.T) {
	dir := sourceTree(t)
	write(t, filepath.Join(dir, ".git", "HEAD"), "ref") // Go stamps the commit from it
	write(t, filepath.Join(dir, "output", "notes.txt"), "mine")
	if err := os.Chmod(filepath.Join(dir, "main.go"), 0o755); err != nil {
		t.Fatal(err)
	}
	then := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(filepath.Join(dir, "main.go"), then, then); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "output", "image.tar"), "image")
	write(t, filepath.Join(dir, "output", "sbom-x86_64.spdx.json"), "{}")
	if err := os.CopyFS(filepath.Join(dir, "stage"), os.DirFS(makeStage(t, "x86_64"))); err != nil {
		t.Fatal(err)
	}

	got, skipped, err := WithoutOutput(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"main.go", "sub/a.txt", "link", ".git/HEAD", "output/notes.txt"} {
		want, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if have, err := os.ReadFile(filepath.Join(got, name)); err != nil || string(have) != string(want) {
			t.Errorf("%s: got %q, %v", name, have, err)
		}
	}
	if info, err := os.Stat(filepath.Join(got, "main.go")); err != nil || info.Mode().Perm() != 0o755 || !info.ModTime().Equal(then) {
		t.Errorf("main.go: %v, %v; want mode 0755 and time %v", info, err, then)
	}
	for _, name := range []string{"output/image.tar", "output/sbom-x86_64.spdx.json", "stage/stage.json", "stage/packages/x86_64"} {
		if _, err := os.Lstat(filepath.Join(got, name)); !os.IsNotExist(err) {
			t.Errorf("%s was copied (%v)", name, err)
		}
		if !slices.Contains(skipped, name) {
			t.Errorf("%s is not reported in %q", name, skipped)
		}
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("the project lost %s: %v", name, err)
		}
	}
	// A staged build accepts the copy and the project as the same source.
	if digest(t, got) != digest(t, dir) {
		t.Error("the copy has another source digest than the project")
	}
}

// The build cache is inside the project when the project is the home directory.
func TestWithoutOutput_WorkDirInsideSource(t *testing.T) {
	dir := sourceTree(t)
	write(t, filepath.Join(dir, "output", "image.tar"), "image")
	write(t, filepath.Join(dir, "output", "sbom-x86_64.spdx.json"), "{}")
	work := filepath.Join(dir, "cache")
	write(t, filepath.Join(work, "kept.txt"), "")
	got, _, err := WithoutOutput(dir, work)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(got, "cache", "kept.txt")); err != nil {
		t.Error(err)
	}
	if nested, err := filepath.Glob(filepath.Join(got, "cache", "source-*")); err != nil || len(nested) != 0 {
		t.Errorf("the copy contains itself: %q, %v", nested, err)
	}
}

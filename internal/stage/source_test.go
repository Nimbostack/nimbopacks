package stage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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

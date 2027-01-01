package wolfi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nimbostack/nimbopacks/internal/types"
	"github.com/Nimbostack/nimbopacks/pkg/backend"
)

// Runs real processes in place of melange and apko and records the environment
// each receives. A build command can read melange's environment from
// /proc/1/environ, so a secret there is a secret published.
func TestTools_DoNotReceiveSecrets(t *testing.T) {
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "log")
	script := "#!/bin/sh\n{ echo \"== $(basename \"$0\") $1\"; env; } >> '" + log + "'\n" +
		"[ \"$1\" != publish ] || exit 1\n" + // the push is as far as this test goes
		"[ \"$(basename \"$0\") $1\" != 'apko build' ] || { echo '{}' > index.json; tar cf \"$4\" index.json; echo '{}' > \"$6/sbom-x86_64.spdx.json\"; }\n"
	for _, name := range []string{"melange", "apko", "bwrap"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("NIMBOPACKS_SOURCE_TOKEN", "source-secret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "registry-secret")

	origHost := hostArch
	t.Cleanup(func() { hostArch = origHost })
	hostArch = "amd64" // so that no emulation is needed

	b, plan := &Backend{}, &types.BuildPlan{}
	built, err := b.BuildPackage(t.Context(), plan, backend.BuildOpts{SourceDir: t.TempDir(), WorkDir: t.TempDir(), Archs: []string{types.ArchX86_64}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.AssembleImage(t.Context(), plan, built, backend.ImageOpts{Tag: "r.example/a:1", Push: true, OutputDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "apko publish") {
		t.Fatalf("want the scripted publish failure, got %v", err)
	}

	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for call := range strings.SplitSeq(strings.TrimPrefix(string(data), "== "), "\n== ") {
		name, env, _ := strings.Cut(call, "\n")
		seen[name] = true
		if strings.Contains(env, "source-secret") {
			t.Errorf("%s received the source token", name)
		}
		if got, want := strings.Contains(env, "registry-secret"), name == "apko publish"; got != want {
			t.Errorf("%s: received the registry secret = %v, want %v", name, got, want)
		}
	}
	for _, name := range []string{"melange keygen", "melange build", "apko build", "apko publish"} {
		if !seen[name] {
			t.Errorf("%s did not run; saw %v", name, seen)
		}
	}
}

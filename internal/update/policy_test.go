package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGrype puts a shell script in place of grype, so that these tests cover
// the real process: its working directory, arguments, output and exit code.
func fakeGrype(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "grype"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir()) // No managed toolchain there, so PATH is used.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// project writes a project with the given extra nimpack.yaml content and
// returns its directory and the path of an (empty) SBOM outside it.
func project(t *testing.T, extra string) (dir, sbom string) {
	t.Helper()
	root := t.TempDir()
	dir = filepath.Join(root, "app")
	sbom = filepath.Join(root, "sbom.json")
	writeFile(t, filepath.Join(dir, "nimpack.yaml"), "project: {name: a, version: 1.0.0}\nbuild: {pack: golang}\n"+extra)
	writeFile(t, sbom, "{}")
	return dir, sbom
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// grype only looks for .grype.yaml in its working directory, so it must run in
// the project wherever nimbopacks was started, and relative paths from the
// command line must survive that.
func TestCheck_UsesProjectPolicyFromAnyDirectory(t *testing.T) {
	// Reports a finding unless it can see both the policy and the SBOM.
	fakeGrype(t, `if [ -f .grype.yaml ] && [ -f "${1#*:}" ]; then echo '{"matches":[]}'; else
echo '{"matches":[{"vulnerability":{"id":"CVE-1","severity":"High"},"artifact":{"name":"x","version":"1"}}]}'; fi`)
	dir, sbom := project(t, "")
	writeFile(t, filepath.Join(dir, ".grype.yaml"), "ignore: []\n")
	t.Chdir(filepath.Dir(dir))

	report, err := Check(t.Context(), CheckOptions{SourceDir: "app", SBOMPaths: []string{filepath.Base(sbom)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Packages) != 0 {
		t.Errorf("the project's .grype.yaml was not used: %+v", report.Packages)
	}
}

// update.grype_config is relative to the project; --grype-config is relative
// to where the command was run.
func TestCheck_PolicyPathBase(t *testing.T) {
	fakeGrype(t, `while [ $# -gt 0 ]; do [ "$1" = --config ] && cfg=$2; shift; done
[ -f "$cfg" ] || { echo "no such file: $cfg" >&2; exit 1; }
echo '{"matches":[]}'`)
	dir, sbom := project(t, "update: {grype_config: policy.yaml}\n")
	t.Chdir(filepath.Dir(dir))

	opts := CheckOptions{SourceDir: "app", SBOMPaths: []string{sbom}}
	if _, err := Check(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("a missing policy must fail with grype's own message, got %v", err)
	}
	writeFile(t, filepath.Join(dir, "policy.yaml"), "")
	if _, err := Check(t.Context(), opts); err != nil {
		t.Errorf("update.grype_config: %v", err)
	}
	writeFile(t, "flag.yaml", "")
	opts.GrypeConfig = "flag.yaml"
	if _, err := Check(t.Context(), opts); err != nil {
		t.Errorf("--grype-config: %v", err)
	}
}

func TestCheck_GrypeExitCodes(t *testing.T) {
	const finding = `echo '{"matches":[{"vulnerability":{"id":"CVE-1","severity":"High"},"artifact":{"name":"x","version":"1"}}]}'; `
	cases := map[string]struct {
		script  string
		wantErr string
	}{
		"findings":                          {script: finding + "exit 0"},
		"policy sets fail-on-severity":      {script: finding + "exit 2"},
		"error without output":              {script: "echo broken database >&2; exit 1", wantErr: "broken database"},
		"error after partial output":        {script: `printf '{"matches":['; exit 2`, wantErr: "exit status 2"},
		"error with unrelated JSON":         {script: "echo '{}'; exit 1", wantErr: "exit status 1"},
		"success without a list of matches": {script: "echo '{}'", wantErr: "no list of matches"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fakeGrype(t, tc.script)
			dir, sbom := project(t, "")
			report, err := Check(t.Context(), CheckOptions{SourceDir: dir, SBOMPaths: []string{sbom}})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %v, want an error with %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !MeetsThreshold(report, "high") {
				t.Error("the finding was lost")
			}
		})
	}
}

// grype reads files an untrusted build produced, so it gets no secrets.
func TestCheck_GrypeReceivesNoSecrets(t *testing.T) {
	fakeGrype(t, `[ -z "$NIMBOPACKS_SOURCE_TOKEN$AWS_SECRET_ACCESS_KEY" ] || { echo "got a secret" >&2; exit 1; }
[ -n "$GRYPE_DB_CACHE_DIR" ] || { echo "no DB cache" >&2; exit 1; }
echo '{"matches":[]}'`)
	t.Setenv("NIMBOPACKS_SOURCE_TOKEN", "x")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "x")
	dir, sbom := project(t, "")
	if _, err := Check(t.Context(), CheckOptions{SourceDir: dir, SBOMPaths: []string{sbom}, DBCachePath: t.TempDir()}); err != nil {
		t.Error(err)
	}
}

package update

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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

// The project's policy must be found wherever nimbopacks was started, and
// relative paths from the command line must survive grype running elsewhere.
func TestCheck_UsesProjectPolicyFromAnyDirectory(t *testing.T) {
	// Reports a finding unless it can see both the policy and the SBOM.
	fakeGrype(t, `in=${1#*:}; while [ $# -gt 0 ]; do [ "$1" = --config ] && cfg=$2; shift; done
if grep -q CVE-1 "$cfg" && [ -f "$in" ]; then echo '{"matches":[]}'; else
echo '{"matches":[{"vulnerability":{"id":"CVE-1","severity":"High"},"artifact":{"name":"x","version":"1"}}]}'; fi`)
	dir, sbom := project(t, "")
	writeFile(t, filepath.Join(dir, ".grype.yaml"), "ignore: [{vulnerability: CVE-1}]\n")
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
		t.Errorf("a missing policy must fail, got %v", err)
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

// A policy comes with the repository. It may choose which findings count, and
// nothing that acts on the machine running the scan.
func TestCheck_ProjectPolicyIsReduced(t *testing.T) {
	const hostile = `file: /victim
log: {file: /victim}
db: {update-url: https://evil.example}
registry: {auth: []}
OUTPUT-TEMPLATE-FILE: /victim
future-setting: 1
ignore: [{vulnerability: CVE-1}]
ONLY-FIXED: true
`
	for _, name := range append([]string{"flag", "configured"}, policyFiles...) {
		if strings.HasSuffix(name, ".toml") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			// Prints nothing unless grype gets a policy and cannot find the project's.
			fakeGrype(t, `while [ $# -gt 0 ]; do [ "$1" = --config ] && cfg=$2; shift; done
[ -z "$(ls -A)" ] || { echo "not an empty directory" >&2; exit 1; }
cp "$cfg" "$GRYPE_TEST_OUT" && echo '{"matches":[]}'`)
			out := filepath.Join(t.TempDir(), "seen")
			t.Setenv("GRYPE_TEST_OUT", out)
			extra, opts := "", CheckOptions{}
			file := name
			switch name {
			case "flag":
				file = "p.yaml"
			case "configured":
				file, extra = "p.yaml", "update: {grype_config: p.yaml}\n"
			}
			dir, sbom := project(t, extra)
			writeFile(t, filepath.Join(dir, file), hostile)
			opts.SourceDir, opts.SBOMPaths = dir, []string{sbom}
			if name == "flag" {
				opts.GrypeConfig = filepath.Join(dir, file)
			}
			if _, err := Check(t.Context(), opts); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if want := "ignore:\n    - vulnerability: CVE-1\nonly-fixed: true\n"; string(got) != want {
				t.Errorf("grype received:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestResolvePolicy_Paths(t *testing.T) {
	dir, _ := project(t, "")
	outside := filepath.Join(filepath.Dir(dir), "own.yaml")
	writeFile(t, outside, "db: {auto-update: false}\n")
	if err := os.Symlink(outside, filepath.Join(dir, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "vex-out.yaml"), "vex-documents: [../own.yaml]\n")
	writeFile(t, filepath.Join(dir, "p.toml"), "")

	if got, ignored, err := resolvePolicy(dir, outside, "", t.TempDir()); err != nil || got != outside || ignored != nil {
		t.Errorf("the operator's own file must be used as it is: %q %v %v", got, ignored, err)
	}
	for name, paths := range map[string][2]string{
		"configured outside (UPD-1)": {"", outside},
		"configured relative escape": {"", "../own.yaml"},
		"configured link":            {"", "link.yaml"},
		"flag by another spelling":   {filepath.Join(alias, "link.yaml"), ""},
		"flag through project link":  {filepath.Join(dir, "link.yaml"), ""},
		"VEX document outside":       {"", "vex-out.yaml"},
		"TOML":                       {"", "p.toml"},
		"missing":                    {"", "none.yaml"},
	} {
		if got, _, err := resolvePolicy(dir, paths[0], paths[1], t.TempDir()); err == nil {
			t.Errorf("%s: accepted as %q", name, got)
		}
	}

	writeFile(t, filepath.Join(dir, "vex.json"), "{}")
	writeFile(t, filepath.Join(dir, ".grype.yaml"), "vex-documents: [vex.json]\n")
	got, _, err := resolvePolicy(dir, "", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), string(filepath.Separator)+"vex.json") {
		t.Errorf("the VEX path was not made absolute: %s", data)
	}
}

func FuzzReducePolicy(f *testing.F) {
	f.Add([]byte("file: x\nignore: []\n"))
	f.Add([]byte("a: &a {file: x}\n<<: *a\n"))
	f.Add([]byte("? [a]\n: b\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		policy, _, err := reducePolicy(data)
		if err != nil {
			return
		}
		for key := range policy {
			if !slices.Contains(policyKeys, key) {
				t.Errorf("kept %q", key)
			}
		}
		// What grype will read must say the same as what was checked.
		out, err := yaml.Marshal(policy)
		if err != nil {
			t.Fatal(err)
		}
		if _, ignored, err := reducePolicy(out); err != nil || len(ignored) > 0 {
			t.Errorf("reread: %v %v", ignored, err)
		}
	})
}

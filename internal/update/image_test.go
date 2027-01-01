package update

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nimbostack/nimbopacks/internal/types"
	"github.com/Nimbostack/nimbopacks/pkg/backend"
)

type file struct{ name, content string }

const (
	manifest1 = `[{"Config":"c1","RepoTags":["a:1-amd64"],"Layers":["l1"]}]`
	manifest2 = `[{"Config":"c1","RepoTags":["a:1-amd64"],"Layers":["l1","shared"]},{"Config":"c2","RepoTags":["a:1-arm64"],"Layers":["l2","shared"]}]`
)

var (
	oneArch = []file{{"c1", `{"architecture":"amd64"}`}, {"l1", "one"}, {"manifest.json", manifest1}}
	twoArch = []file{
		{"c1", `{"architecture":"amd64"}`},
		{"l1", "one"},
		{"c2", `{"architecture":"arm64"}`},
		{"l2", "two"},
		{"shared", "both"},
		{"index.json", "{}"},
		{"manifest.json", manifest2},
	}
)

func writeTar(t *testing.T, files []file) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.name, Size: int64(len(f.content)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.tar")
	writeFile(t, path, buf.String())
	return path
}

func tarNames(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var names []string
	for tr := tar.NewReader(f); ; {
		hdr, err := tr.Next()
		if err != nil {
			return names
		}
		names = append(names, hdr.Name)
	}
}

func TestSplitImage(t *testing.T) {
	path, tmp := writeTar(t, oneArch), t.TempDir()
	got, err := splitImage(path, tmp)
	if err != nil {
		t.Fatal(err)
	}
	if want := []ScanInput{{Type: ScanDockerArchive, Path: path, Arch: types.ArchX86_64}}; !slices.Equal(got, want) {
		t.Errorf("one image must be scanned in place: got %v", got)
	}

	got, err = splitImage(writeTar(t, twoArch), tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Arch != types.ArchX86_64 || got[1].Arch != types.ArchAarch64 {
		t.Fatalf("got %v", got)
	}
	if names := tarNames(t, got[0].Path); !slices.Equal(names, []string{"c1", "l1", "shared", "manifest.json"}) {
		t.Errorf("x86_64 tarball has %v", names)
	}
	if names := tarNames(t, got[1].Path); !slices.Equal(names, []string{"c2", "l2", "shared", "manifest.json"}) {
		t.Errorf("aarch64 tarball has %v", names)
	}
	// Each result must itself be a readable single image.
	again, err := splitImage(got[1].Path, tmp)
	if err != nil || len(again) != 1 || again[0].Arch != types.ArchAarch64 {
		t.Errorf("re-reading a split image: %v, %v", again, err)
	}
}

func TestSplitImage_Refuses(t *testing.T) {
	big := strings.Repeat(" ", maxImageJSON+1)
	cases := map[string]struct {
		files   []file
		wantErr string
	}{
		"no manifest":          {[]file{{"index.json", "{}"}}, "nimbopacks build"},
		"empty manifest":       {[]file{{"manifest.json", "[]"}}, "lists no image"},
		"malformed manifest":   {[]file{{"manifest.json", "{"}}, "parsing manifest.json"},
		"oversized manifest":   {[]file{{"manifest.json", big}}, "the limit is"},
		"missing config":       {[]file{{"manifest.json", manifest1}}, `no "c1"`},
		"oversized config":     {[]file{{"c1", big}, {"manifest.json", manifest1}}, "the limit is"},
		"no architecture":      {[]file{{"c1", "{}"}, {"manifest.json", manifest1}}, "no architecture"},
		"missing layer":        {slices.DeleteFunc(slices.Clone(twoArch), func(f file) bool { return f.name == "l2" }), `["l2"] is listed`},
		"not a tarball at all": {nil, "no \"manifest.json\""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := splitImage(writeTar(t, tc.files), t.TempDir()); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("got %v, want an error with %q", err, tc.wantErr)
			}
		})
	}
}

// A name that climbs out of the archive is copied as a name, never used as a path.
func TestSplitImage_NamesAreNotPaths(t *testing.T) {
	const evil = "../../evil"
	files := slices.Clone(twoArch)
	files[1].name = evil
	files[6].content = strings.Replace(manifest2, `"l1"`, `"`+evil+`"`, 1)
	root := t.TempDir()
	tmp := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := splitImage(writeTar(t, files), tmp); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "evil")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file was written outside the temp dir: %v", err)
	}
}

// stubGrype answers each scan by its type and, for images, by the layer that
// identifies the architecture. A nil answer is a failed scan.
func stubGrype(t *testing.T, answer func(kind, arch string) []byte) *[]string {
	t.Helper()
	orig := execGrype
	t.Cleanup(func() { execGrype = orig })
	var scanned []string
	execGrype = func(_ context.Context, _ string, args, _ []string) ([]byte, error) {
		kind, path, _ := strings.Cut(args[0], ":")
		arch := sbomLabel(path)
		if kind == "docker-archive" {
			arch = types.ArchX86_64
			if slices.Contains(tarNames(t, path), "l2") {
				arch = types.ArchAarch64
			}
		}
		scanned = append(scanned, kind+" "+arch)
		if out := answer(kind, arch); out != nil {
			return out, nil
		}
		return nil, errors.New("scan failed")
	}
	return &scanned
}

// One scan must not hide what another found, or that another failed.
func TestCheck_EveryScanCounts(t *testing.T) {
	const clean = `{"matches":[]}`
	scans := []string{"sbom x86_64", "sbom aarch64", "docker-archive x86_64", "docker-archive aarch64"}
	dir, _ := project(t, "")
	t.Setenv("TMPDIR", t.TempDir())
	opts := CheckOptions{SourceDir: dir, SBOMPaths: []string{"sbom-x86_64.spdx.json", "sbom-aarch64.spdx.json"}, ImagePaths: []string{writeTar(t, twoArch)}}

	for _, target := range scans {
		scanned := stubGrype(t, func(kind, arch string) []byte {
			if kind+" "+arch == target {
				return []byte(grypeJSON("CVE-1", "Critical", "1"))
			}
			return []byte(clean)
		})
		report, err := Check(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(*scanned, scans) {
			t.Errorf("scanned %v, want %v", *scanned, scans)
		}
		_, arch, _ := strings.Cut(target, " ")
		if !MeetsThreshold(report, "critical") || !slices.Equal(report.Packages[0].Archs, []string{arch}) {
			t.Errorf("critical CVE only in %s: got %+v", target, report.Packages)
		}

		stubGrype(t, func(kind, arch string) []byte {
			if kind+" "+arch == target {
				return nil
			}
			return []byte(clean)
		})
		if _, err := Check(t.Context(), opts); err == nil {
			t.Errorf("a failed scan of %s must fail the command", target)
		}
	}
	if left, err := os.ReadDir(os.Getenv("TMPDIR")); err != nil || len(left) != 0 {
		t.Errorf("temporary files left behind: %v, %v", left, err)
	}
}

func TestCoverageWarnings(t *testing.T) {
	sbom := func(a string) ScanInput { return ScanInput{Type: ScanSBOM, Arch: a} }
	image := func(a string) ScanInput { return ScanInput{Type: ScanDockerArchive, Arch: a} }
	x, a := types.ArchX86_64, types.ArchAarch64
	cases := map[string]struct {
		inputs []ScanInput
		want   []string // a fragment of each warning
	}{
		"both":                    {[]ScanInput{sbom(x), image(x)}, nil},
		"SBOM only":               {[]ScanInput{sbom(x)}, []string{"add --image"}},
		"image only":              {[]ScanInput{image(x)}, []string{"add --sbom"}},
		"one arch lacks an SBOM":  {[]ScanInput{sbom(x), image(x), image(a)}, []string{"aarch64: some system packages"}},
		"one arch lacks an image": {[]ScanInput{sbom(x), sbom(a), image(x)}, []string{"aarch64: libraries"}},
		"SBOM with another name":  {[]ScanInput{sbom("custom.json"), image(x)}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := coverageWarnings(tc.inputs)
			if len(got) != len(tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			for i := range got {
				if !strings.Contains(got[i], tc.want[i]) {
					t.Errorf("got %q, want %q", got[i], tc.want[i])
				}
			}
		})
	}
}

func TestArtifacts(t *testing.T) {
	sboms, images, err := artifacts(&backend.ImageResult{TarballPath: "i.tar", SBOMs: []backend.ArchSBOM{{Arch: "x86_64", Path: "s"}}})
	if err != nil || !slices.Equal(sboms, []string{"s"}) || !slices.Equal(images, []string{"i.tar"}) {
		t.Errorf("got %v, %v, %v", sboms, images, err)
	}
	if _, _, err := artifacts(&backend.ImageResult{SBOMPath: "s"}); err == nil {
		t.Error("a build without an image must not be reported on from its SBOM alone")
	}
}

func match(typ, name, version, id string, fixes ...string) GrypeMatch {
	return GrypeMatch{
		Vulnerability: GrypeVulnerability{ID: id, Severity: "High", Fix: GrypeFix{Versions: fixes}},
		Artifact:      GrypeArtifact{Type: typ, Name: name, Version: version},
	}
}

func TestBuildReport_TypesAndFixes(t *testing.T) {
	report := buildReport([]GrypeMatch{
		match("apk", "zlib", "1", "CVE-1", "2"),
		match("go-module", "zlib", "1", "CVE-1", "3"),
		match("java-archive", "tomcat", "11.0.27", "CVE-2", "9.0.125", "11.0.30"),
		match("go-module", "net", "0.57.0", "GO-1", "0.60.0"),
		match("go-module", "net", "0.57.0", "GO-2", "0.64.0"),
		match("go-module", "partly", "1", "GO-3", "2"),
		match("go-module", "partly", "1", "GO-4"),
	}, []string{"zlib"})

	type row struct {
		typ, name, latest string
		pinned            bool
	}
	var got []row
	for _, p := range report.Packages {
		got = append(got, row{p.Type, p.Package, p.LatestVersion, p.Pinned})
	}
	want := []row{
		{"apk", "zlib", "2", true},
		{"go-module", "zlib", "3", false}, // update.pinned names Wolfi packages
		{"java-archive", "tomcat", "", false},
		{"go-module", "net", "", false},
		{"go-module", "partly", "", false},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if f := report.Packages[3].Fixes; !slices.Equal(f["GO-1"], []string{"0.60.0"}) || !slices.Equal(f["GO-2"], []string{"0.64.0"}) {
		t.Errorf("each CVE must keep its own fix: %v", f)
	}
}

// grype gives zlib no type in the SBOM scan, and apk in the image scan.
func TestBuildReport_UntypedSystemPackageIsNotCountedTwice(t *testing.T) {
	report := buildReport([]GrypeMatch{match("", "zlib", "1", "CVE-1"), match("apk", "zlib", "1", "CVE-1")}, nil)
	if len(report.Packages) != 1 || report.Packages[0].Type != "apk" || len(report.Packages[0].CVEs) != 1 {
		t.Errorf("got %+v", report.Packages)
	}
}

func TestFormat_AdviceFitsPackageType(t *testing.T) {
	const rebuild, update = "latest Wolfi packages", "update them in its dependencies"
	apk, lib := match("apk", "openssl", "1", "CVE-1"), match("java-archive", "tomcat", "11.0.27", "GHSA-1", "9.0.125", "11.0.30")
	cases := map[string]struct {
		matches []GrypeMatch
		want    []string
		absent  []string
	}{
		"apk":     {[]GrypeMatch{apk}, []string{rebuild}, []string{update}},
		"library": {[]GrypeMatch{lib}, []string{update, "GHSA-1  (fixed in 9.0.125, 11.0.30)", "java-archive"}, []string{rebuild, "Fix available"}},
		"both":    {[]GrypeMatch{apk, lib}, []string{rebuild, update}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := Format(buildReport(tc.matches, nil), "text", &buf); err != nil {
				t.Fatal(err)
			}
			for _, s := range tc.want {
				if !strings.Contains(buf.String(), s) {
					t.Errorf("missing %q in:\n%s", s, buf.String())
				}
			}
			for _, s := range tc.absent {
				if strings.Contains(buf.String(), s) {
					t.Errorf("unexpected %q in:\n%s", s, buf.String())
				}
			}
		})
	}
	for id, want := range map[string]string{"CVE-1": "nvd.nist.gov", "GHSA-1": "github.com/advisories", "GO-1": "pkg.go.dev/vuln"} {
		if got := advisoryURL(id); !strings.Contains(got, want) {
			t.Errorf("advisoryURL(%q) = %q", id, got)
		}
	}
}

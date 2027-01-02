package main

import (
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/Nimbostack/nimbopacks/internal/config"
)

const repoRoot = ".."

var (
	linkRE = regexp.MustCompile(`(?:href|src)="([^"]+)"`)
	idRE   = regexp.MustCompile(`\sid="([^"]+)"`)
	tagRE  = regexp.MustCompile(`<[^>]+>`)
)

func buildSite(t *testing.T) string {
	t.Helper()
	out := t.TempDir()
	if err := Build(repoRoot, out); err != nil {
		t.Fatal(err)
	}
	return out
}

func readPage(t *testing.T, out, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(out, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLinksResolve(t *testing.T) {
	out := buildSite(t)
	ids := map[string]map[string]bool{}
	for _, p := range pages {
		ids[p.file()] = map[string]bool{}
		for _, m := range idRE.FindAllStringSubmatch(readPage(t, out, p.file()), -1) {
			if ids[p.file()][m[1]] {
				t.Errorf("%s: id %q is used twice", p.file(), m[1])
			}
			ids[p.file()][m[1]] = true
		}
	}
	for _, p := range pages {
		for _, m := range linkRE.FindAllStringSubmatch(readPage(t, out, p.file()), -1) {
			link := html.UnescapeString(m[1])
			if strings.HasPrefix(link, "https://") {
				continue
			}
			if p.Name == "404" && !strings.HasPrefix(link, "/nimbopacks/") && !strings.HasPrefix(link, "#") {
				t.Errorf("404.html: %q must be absolute", link)
			}
			link = strings.TrimPrefix(link, "/nimbopacks/")
			file, anchor, _ := strings.Cut(link, "#")
			if file == "" {
				file = p.file()
			}
			if _, err := os.Stat(filepath.Join(out, file)); err != nil {
				t.Errorf("%s: broken link %q", p.file(), m[1])
			}
			if anchor != "" && !ids[file][anchor] {
				t.Errorf("%s: no target for %q", p.file(), m[1])
			}
		}
	}
}

func TestFilesAreWorldReadable(t *testing.T) {
	info, err := os.Stat(filepath.Join(buildSite(t), "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o044 != 0o044 {
		t.Errorf("index.html has mode %v; GitHub Pages needs it readable by all", info.Mode())
	}
}

func TestPagesAreComplete(t *testing.T) {
	out := buildSite(t)
	for _, p := range pages {
		body := readPage(t, out, p.file())
		if n := strings.Count(body, "<h1"); n != 1 {
			t.Errorf("%s has %d h1 elements, want 1", p.file(), n)
		}
		for _, bad := range []string{"TODO", "ZgotmplZ", "@@"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %q", p.file(), bad)
			}
		}
	}
}

// The examples must be configurations nimbopacks accepts.
func TestNimpackExamplesAreValid(t *testing.T) {
	files, err := filepath.Glob("examples/nimpack/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples found: %v", err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "overlay"), 0o750); err != nil {
				t.Fatal(err)
			}
			abs, err := filepath.Abs(f)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(dir, abs)
			if err != nil {
				t.Fatal(err)
			}
			if err := config.ValidateProject(dir, cfg); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPipelineExamplesPinTheRelease(t *testing.T) {
	for _, f := range []string{"github-actions.yml", "gitlab-ci.yml", "tekton.yaml", "tekton-run.yaml"} {
		data, err := os.ReadFile(filepath.Join("examples", f))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Errorf("%s: %v", f, err)
		}
		if f != "tekton-run.yaml" && !strings.Contains(string(data), release) {
			t.Errorf("%s does not use %s", f, release)
		}
	}
}

func TestHighlightKeepsText(t *testing.T) {
	tests := []struct{ name, lang, in, want string }{
		{"yaml key", "yaml", "  name: api", `  <span class="k">name</span>: api`},
		{"yaml comment", "yaml", "a: b # why", `<span class="k">a</span>: b<span class="c"> # why</span>`},
		{"hash in quotes", "yaml", `a: "b # c"`, `<span class="k">a</span>: &#34;b # c&#34;`},
		{"flag", "bash", "x --tag a", `x <span class="f">--tag</span> a`},
		{"escapes", "bash", "a <b> && c", "a &lt;b&gt; &amp;&amp; c"},
		{"plain text", "text", "a: b --c # d", "a: b --c # d"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := highlight(tt.lang, tt.in)
			if got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
			if text := html.UnescapeString(tagRE.ReplaceAllString(got, "")); text != tt.in {
				t.Errorf("text changed: %q, want %q", text, tt.in)
			}
		})
	}
}

func TestBuildReportsMissingFiles(t *testing.T) {
	if err := Build(t.TempDir(), t.TempDir()); err == nil {
		t.Error("Build succeeded without a site directory")
	}
	if _, err := fileBlock(repoRoot, "samples/nope.yaml"); err == nil {
		t.Error("fileBlock accepted a missing file")
	}
	if _, err := repoLink(repoRoot, "docs/nope.md"); err == nil {
		t.Error("repoLink accepted a missing path")
	}
	if _, err := diagram(repoRoot, "trust", ""); err == nil {
		t.Error("diagram accepted an empty text alternative")
	}
	if _, err := diagram(repoRoot, "nope", "x"); err == nil {
		t.Error("diagram accepted a missing drawing")
	}
}

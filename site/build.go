package main

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/Nimbostack/nimbopacks/pkg/templates"
)

const (
	repoURL = "https://github.com/Nimbostack/nimbopacks"
	siteURL = "https://nimbostack.github.io/nimbopacks/"

	// release is the version the pages and examples are written for.
	release = "v0.3.0"

	// GitHub Pages rejects an artifact whose files are not readable by all.
	fileMode = 0o644
	dirMode  = 0o755
)

// page is one HTML file of the site. Its body is site/pages/<Name>.html.
type page struct {
	Name        string
	Nav         string // label in the navigation; empty leaves the page out
	Title       string
	Description string
}

func (p page) file() string { return p.Name + ".html" }

var pages = []page{
	{"index", "", "nimbopacks", "Build minimal OCI images from source without a Dockerfile: sandboxed builds, an SPDX SBOM and a CVE gate in one CLI."},
	{"quick-start", "Quick start", "Quick start", "Install nimbopacks, build an image from your project, run it and scan it."},
	{"examples", "Examples", "Examples", "Working nimpack.yaml files for .NET, Go, Java, Node.js, Python and static sites."},
	{"ci", "CI", "Nimbopacks in CI", "Build, scan and push container images from GitHub Actions, GitLab CI/CD and Tekton."},
	{"scanning", "CVE scanning", "CVE scanning", "Scan images for known vulnerabilities and stop a pipeline on the ones that matter."},
	{"security", "Security", "Security", "The security boundary of a nimbopacks build: what it enforces, and what stays your responsibility."},
	{"configuration", "nimpack.yaml", "nimpack.yaml reference", "Every key in nimpack.yaml, with its default and its limits."},
	{"cli", "CLI", "Command reference", "Every nimbopacks command, flag, environment variable and exit code."},
	{"404", "", "Page not found", "This page does not exist."},
}

// heading is a section title, used for the table of contents.
type heading struct{ ID, Text string }

// view is the data the layout template reads.
type view struct {
	Page     page
	Pages    []page
	Body     template.HTML
	Headings []heading
	Base     string // prefix for links; only 404.html needs an absolute one
	RepoURL  string
	SiteURL  string
	Release  string
}

// Canonical is the public address of the page.
func (v view) Canonical() string {
	if v.Page.Name == "index" {
		return v.SiteURL
	}
	return v.SiteURL + v.Page.file()
}

var headingRE = regexp.MustCompile(`<h2 id="([^"]+)">(.*?)</h2>`)

// Build renders every page and copies the static files from root to out.
func Build(root, out string) error {
	site := filepath.Join(root, "site")
	layout, err := template.ParseFiles(filepath.Join(site, "layout.html"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, dirMode); err != nil { // #nosec G301 -- see dirMode
		return err
	}
	for _, p := range pages {
		if err := renderPage(layout, root, out, p); err != nil {
			return fmt.Errorf("%s: %w", p.file(), err)
		}
	}
	for _, dir := range []string{"static", "diagrams", "examples"} {
		if err := copyTree(filepath.Join(site, dir), filepath.Join(out, dir)); err != nil {
			return err
		}
	}
	return nil
}

func renderPage(layout *template.Template, root, out string, p page) error {
	tmpl, err := template.New(p.file()).Funcs(funcs(root)).
		ParseFiles(filepath.Join(root, "site", "pages", p.file()))
	if err != nil {
		return err
	}
	v := view{Page: p, Pages: pages, RepoURL: repoURL, SiteURL: siteURL, Release: release}
	if p.Name == "404" {
		v.Base = "/nimbopacks/" // served for any missing path, at any depth
	}
	var body bytes.Buffer
	if err := tmpl.Execute(&body, v); err != nil {
		return err
	}
	for _, m := range headingRE.FindAllStringSubmatch(body.String(), -1) {
		v.Headings = append(v.Headings, heading{ID: m[1], Text: m[2]})
	}
	v.Body = template.HTML(body.String()) // #nosec G203 -- rendered from this repository's own templates
	var full bytes.Buffer
	if err := layout.Execute(&full, v); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, p.file()), full.Bytes(), fileMode) // #nosec G306 -- see fileMode
}

func funcs(root string) template.FuncMap {
	return template.FuncMap{
		"code": func(lang, text string) template.HTML { return codeBlock("", "", lang, text) },
		"file": func(path string) (template.HTML, error) { return fileBlock(root, path) },
		"repo": func(path string) (string, error) { return repoLink(root, path) },
		"diagram": func(name, alt string) (template.HTML, error) {
			return diagram(root, name, alt)
		},
		"templates": templates.List,
	}
}

// fileBlock shows a file of the repository with a link to it.
func fileBlock(root, path string) (template.HTML, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path))) // #nosec G304 -- path is written in a page template
	if err != nil {
		return "", err
	}
	link, err := repoLink(root, path)
	if err != nil {
		return "", err
	}
	return codeBlock(path, link, "yaml", string(data)), nil
}

// repoLink returns the GitHub address of a path and fails if it is missing.
func repoLink(root, path string) (string, error) {
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		return "", err
	}
	kind := "blob"
	if info.IsDir() {
		kind = "tree"
	}
	return fmt.Sprintf("%s/%s/main/%s", repoURL, kind, path), nil
}

var viewBoxRE = regexp.MustCompile(`viewBox="0 0 (\d+) (\d+)"`)

// diagram shows a drawing from site/diagrams.
func diagram(root, name, alt string) (template.HTML, error) {
	if alt == "" {
		return "", errors.New("diagram " + name + " has no text alternative")
	}
	file := name + ".svg"
	data, err := os.ReadFile(filepath.Join(root, "site", "diagrams", file)) // #nosec G304 -- name is written in a page template
	if err != nil {
		return "", err
	}
	size := viewBoxRE.FindSubmatch(data)
	if size == nil {
		return "", fmt.Errorf("%s has no viewBox", file)
	}
	return template.HTML(fmt.Sprintf( // #nosec G203 -- alt is escaped, the rest is fixed
		`<div class="diagram" tabindex="0" role="group" aria-label="Diagram, scrolls sideways on small screens">`+
			`<img src="diagrams/%s" width="%s" height="%s" loading="lazy" alt="%s"></div>`,
		file, size[1], size[2], template.HTMLEscapeString(alt))), nil
}

func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, dirMode) // #nosec G301 G703 -- see dirMode
		}
		data, err := os.ReadFile(path) // #nosec G304 G122 -- walks this repository's own site directory
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, fileMode) // #nosec G306 G703 -- see fileMode; target is inside the output directory
	})
}

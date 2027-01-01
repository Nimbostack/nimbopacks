package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

const testCommit = "1a81040fedf764d63b75361fb1858e730e17074a"

func TestValidate_Source(t *testing.T) {
	const okURL = "https://github.com/hyperledger/fabric"
	cases := []struct {
		name, url, commit, ref string
		wantErr                string // "" = valid
	}{
		{name: "minimal", url: okURL, commit: testCommit},
		{name: "ref with slash and dots", url: okURL + ".git", commit: testCommit, ref: "release/v2.5.10"},
		{name: "sha256 commit", url: okURL, commit: strings.Repeat("a", 64)},
		{name: "port", url: "https://git.example.com:8443/a/b", commit: testCommit},

		{name: "no url", commit: testCommit, wantErr: "url is required"},
		{name: "http", url: "http://github.com/a/b", commit: testCommit, wantErr: "https"},
		{name: "ssh", url: "ssh://github.com/a/b", commit: testCommit, wantErr: "https"},
		{name: "git", url: "git://github.com/a/b", commit: testCommit, wantErr: "https"},
		{name: "file", url: "file:///etc", commit: testCommit, wantErr: "https"},
		{name: "ext", url: "ext::sh -c id", commit: testCommit, wantErr: "https"},
		{name: "https inside ext", url: "ext::https://github.com/a/b", commit: testCommit, wantErr: "https"},
		{name: "scp style", url: "github.com:a/b", commit: testCommit, wantErr: "https"},
		{name: "local path", url: "../other", commit: testCommit, wantErr: "https"},
		{name: "leading dash", url: "--upload-pack=id", commit: testCommit, wantErr: "https"},
		{name: "upper-case scheme", url: "HTTPS://github.com/a/b", commit: testCommit, wantErr: "https"},
		{name: "query", url: okURL + "?x=1", commit: testCommit, wantErr: "query"},
		{name: "empty fragment", url: okURL + "#", commit: testCommit, wantErr: "query or fragment"},
		{name: "no host", url: "https:///a/b", commit: testCommit, wantErr: "https://<host>/<path>"},
		{name: "no path", url: "https://github.com", commit: testCommit, wantErr: "https://<host>/<path>"},
		{name: "space", url: "https://github.com/a b", commit: testCommit, wantErr: "https://<host>/<path>"},
		{name: "melange substitution", url: "https://github.com/${{x}}", commit: testCommit, wantErr: "source.git.url"},

		{name: "no commit", url: okURL, wantErr: "commit is required"},
		{name: "short commit", url: okURL, commit: "1a81040", wantErr: "full commit ID"},
		{name: "upper-case commit", url: okURL, commit: strings.ToUpper(testCommit), wantErr: "full commit ID"},
		{name: "tag as commit", url: okURL, commit: "v2.5.10", wantErr: "full commit ID"},
		{name: "trailing newline", url: okURL, commit: testCommit + "\n", wantErr: "full commit ID"},

		{name: "ref leading dash", url: okURL, commit: testCommit, ref: "-x", wantErr: "source.git.ref"},
		{name: "ref dotdot", url: okURL, commit: testCommit, ref: "a..b", wantErr: "source.git.ref"},
		{name: "ref double slash", url: okURL, commit: testCommit, ref: "a//b", wantErr: "source.git.ref"},
		{name: "ref reflog", url: okURL, commit: testCommit, ref: "a@{1}", wantErr: "source.git.ref"},
		{name: "ref glob", url: okURL, commit: testCommit, ref: "v*", wantErr: "source.git.ref"},
		{name: "ref .lock", url: okURL, commit: testCommit, ref: "a.lock", wantErr: "source.git.ref"},
		{name: "full ref", url: okURL, commit: testCommit, ref: "refs/tags/v1", wantErr: "short name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Source = &types.SourceConfig{Git: &types.GitSource{URL: tc.url, Commit: tc.commit, Ref: tc.ref}}
			err := Validate(cfg)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("want valid, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestValidate_SourceURLCredentialIsNotEchoed(t *testing.T) {
	for _, url := range []string{"https://user:hunter2@github.com/a/b", "https://user:hunter2@github.com/%zz"} {
		cfg := validConfig()
		cfg.Source = &types.SourceConfig{Git: &types.GitSource{URL: url, Commit: testCommit}}
		err := Validate(cfg)
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: want an error without the password, got %v", url, err)
		}
	}
}

func TestValidate_SourceNeedsGit(t *testing.T) {
	cfg := validConfig()
	cfg.Source = &types.SourceConfig{Overlay: "overlay"}
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "source.git is required") {
		t.Fatalf("got %v", err)
	}
}

func TestValidate_Archs(t *testing.T) {
	cases := map[string]struct {
		archs   []string
		wantErr string
	}{
		"absent":    {},
		"both":      {archs: []string{"aarch64", "x86_64"}},
		"empty":     {archs: []string{}, wantErr: "image.archs is empty"},
		"amd64":     {archs: []string{"amd64"}, wantErr: "use x86_64"},
		"arm64":     {archs: []string{"arm64"}, wantErr: "use aarch64"},
		"unknown":   {archs: []string{"riscv64"}, wantErr: "not supported"},
		"duplicate": {archs: []string{"x86_64", "x86_64"}, wantErr: "listed twice"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Image.Archs = tc.archs
			err := Validate(cfg)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("want valid, got %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestValidateProject_Overlay(t *testing.T) {
	outside := t.TempDir()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "overlay"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "file", "x")

	for overlay, wantErr := range map[string]string{
		"overlay":  "",
		"overlay/": "",
		"link":     "outside the project",
		"..":       "outside the project",
		outside:    "must be relative",
		"file":     "not a directory",
		".":        "project directory itself",
		"missing":  "source.overlay",
	} {
		t.Run(overlay, func(t *testing.T) {
			cfg := validConfig()
			cfg.Source = &types.SourceConfig{Git: &types.GitSource{URL: "https://example.com/a", Commit: testCommit}, Overlay: overlay}
			err := ValidateProject(dir, cfg)
			if wantErr == "" && err != nil {
				t.Fatalf("want valid, got %v", err)
			}
			if wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
				t.Fatalf("want error containing %q, got %v", wantErr, err)
			}
		})
	}
}

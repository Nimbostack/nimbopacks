package toolchain

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeToolArchive builds a .tar.gz containing a single executable named
// "mytool" with the given content, mirroring the shape of a real
// melange/apko/grype release asset.
func fakeToolArchive(t *testing.T, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "mytool", Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeRelease serves a GitHub release for acme/mytool v1.0.0 whose assets are
// the given name → content pairs, in order, and records the Authorization
// header of every request it sees by path.
type fakeRelease struct {
	srv  *httptest.Server
	auth map[string]string
	mu   sync.Mutex
}

func newFakeRelease(t *testing.T, assets [][2]string) *fakeRelease {
	t.Helper()
	fr := &fakeRelease{auth: map[string]string{}}
	mux := http.NewServeMux()
	record := func(r *http.Request) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		fr.auth[r.URL.Path] = r.Header.Get("Authorization")
	}
	var list []ghAsset
	fr.srv = httptest.NewServer(mux)
	t.Cleanup(fr.srv.Close)
	for _, a := range assets {
		name, content := a[0], a[1]
		// Every asset is reached through a redirect hop, as GitHub's are.
		list = append(list, ghAsset{Name: name, BrowserDownloadURL: fr.srv.URL + "/download/" + name})
		mux.HandleFunc("/download/"+name, func(w http.ResponseWriter, r *http.Request) {
			record(r)
			http.Redirect(w, r, "/cdn/"+name, http.StatusFound)
		})
		mux.HandleFunc("/cdn/"+name, func(w http.ResponseWriter, r *http.Request) {
			record(r)
			_, _ = w.Write([]byte(content))
		})
	}
	mux.HandleFunc("/repos/acme/mytool/releases/tags/v1.0.0", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v1.0.0", Assets: list})
	})

	origAPI := githubAPI
	githubAPI = fr.srv.URL + "/repos"
	t.Cleanup(func() { githubAPI = origAPI })
	return fr
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func spec(asset, sha string) toolSpec {
	return toolSpec{Tool: "mytool", Repo: "acme/mytool", Version: "v1.0.0", Asset: asset, SHA256: sha}
}

// assertOnly fails unless dir holds exactly the named entries: a failed
// install must leave neither the binary nor a temp file behind.
func assertOnly(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if fmt.Sprint(got) != fmt.Sprint(names) {
		t.Errorf("%s holds %v, want %v", dir, got, names)
	}
}

func TestFetchVerifiedChecksum(t *testing.T) {
	asset := "mytool_1.0.0_linux_amd64.tar.gz"
	archive := fakeToolArchive(t, []byte("#!/bin/sh\necho hi\n"))
	newFakeRelease(t, [][2]string{{asset, string(archive)}})

	t.Run("matching checksum installs an executable", func(t *testing.T) {
		destDir := t.TempDir()
		if err := fetchVerified(t.Context(), spec(asset, digest(archive)), destDir); err != nil {
			t.Fatalf("fetchVerified: %v", err)
		}
		fi, err := os.Stat(filepath.Join(destDir, "mytool"))
		if err != nil {
			t.Fatalf("expected binary to be installed: %v", err)
		}
		if fi.Mode().Perm() != 0o755 {
			t.Errorf("installed mode %v, want 0755", fi.Mode().Perm())
		}
		assertOnly(t, destDir, "mytool")
	})

	t.Run("mismatched checksum installs nothing", func(t *testing.T) {
		destDir := t.TempDir()
		err := fetchVerified(t.Context(), spec(asset, strings.Repeat("0", 64)), destDir)
		if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("want a checksum mismatch, got %v", err)
		}
		assertOnly(t, destDir)
	})
}

// TestFetchVerifiedIgnoresDecoyAssets is the TCH-2 regression test: each
// decoy below matched the old substring matcher and came before the real
// asset in the listing, so the old code would have installed it.
func TestFetchVerifiedIgnoresDecoyAssets(t *testing.T) {
	asset := "mytool_1.0.0_linux_amd64.tar.gz"
	genuine := fakeToolArchive(t, []byte("real"))
	decoy := fakeToolArchive(t, []byte("decoy"))
	newFakeRelease(t, [][2]string{
		{asset + ".sha256.txt", string(decoy)},
		{"mytool_1.0.0_linux_amd64_PATCHED.tar.gz", string(decoy)},
		{"evil-" + asset, string(decoy)},
		{asset + ".sbom.json", string(decoy)},
		{asset, string(genuine)},
	})

	destDir := t.TempDir()
	if err := fetchVerified(t.Context(), spec(asset, digest(genuine)), destDir); err != nil {
		t.Fatalf("fetchVerified: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(destDir, "mytool"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "real" {
		t.Errorf("installed %q, want the exactly named asset", got)
	}
}

func TestFetchVerifiedMissingAsset(t *testing.T) {
	newFakeRelease(t, [][2]string{{"mytool_1.0.0_linux_amd64.tar.gz.sha256", "x"}})
	err := fetchVerified(t.Context(), spec("mytool_1.0.0_linux_amd64.tar.gz", strings.Repeat("0", 64)), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no asset named") {
		t.Fatalf("want a missing-asset error, got %v", err)
	}
}

// TestFetchVerifiedKeepsTokenOffDownloads pins TCH-3's split: the GitHub
// token goes to the API request only, never to the asset download or the
// redirect target it lands on.
func TestFetchVerifiedKeepsTokenOffDownloads(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "test-token")
	asset := "mytool_1.0.0_linux_amd64.tar.gz"
	archive := fakeToolArchive(t, []byte("x"))
	fr := newFakeRelease(t, [][2]string{{asset, string(archive)}})

	if err := fetchVerified(t.Context(), spec(asset, digest(archive)), t.TempDir()); err != nil {
		t.Fatalf("fetchVerified: %v", err)
	}
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if got := fr.auth["/repos/acme/mytool/releases/tags/v1.0.0"]; got != "Bearer test-token" {
		t.Errorf("API request Authorization = %q, want the token", got)
	}
	for _, path := range []string{"/download/" + asset, "/cdn/" + asset} {
		if got, seen := fr.auth[path]; !seen || got != "" {
			t.Errorf("%s: seen=%v Authorization=%q, want a request with no token", path, seen, got)
		}
	}
}

func TestResolveSpec(t *testing.T) {
	lock := lockFile{Tools: map[string]lockTool{
		"mytool": {Version: "v1.0.0", Assets: map[string]lockAsset{
			"linux/amd64": {Name: "mytool_1.0.0_linux_amd64.tar.gz", SHA256: strings.Repeat("a", 64)},
		}},
	}}
	other := strings.Repeat("b", 64)

	cases := []struct {
		name, version, digest, goos string
		wantSHA, wantErr            string
	}{
		{name: "default is the locked version", goos: "linux", wantSHA: strings.Repeat("a", 64)},
		{name: "locked version, digest agrees", version: "v1.0.0", digest: strings.ToUpper(strings.Repeat("a", 64)), goos: "linux", wantSHA: strings.Repeat("a", 64)},
		{name: "locked version, digest disagrees", version: "v1.0.0", digest: other, goos: "linux", wantErr: "does not match"},
		{name: "unlocked version needs a digest", version: "v2.0.0", goos: "linux", wantErr: "not pinned"},
		{name: "unlocked version with digest", version: "v2.0.0", digest: other, goos: "linux", wantSHA: other},
		{name: "unlocked platform needs a digest", goos: "freebsd", wantErr: "not pinned"},
		{name: "malformed digest", version: "v2.0.0", digest: "abc", goos: "linux", wantErr: "64 hex"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveSpec(lock, "mytool", "acme/mytool", tc.version, tc.digest, tc.goos, "amd64")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.SHA256 != tc.wantSHA {
				t.Errorf("sha256 = %s, want %s", got.SHA256, tc.wantSHA)
			}
			if want := assetName("mytool", got.Version, tc.goos, "amd64"); got.Asset != want {
				t.Errorf("asset = %s, want %s", got.Asset, want)
			}
		})
	}
	if _, err := resolveSpec(lock, "nosuch", "", "", "", "linux", "amd64"); err == nil {
		t.Error("a tool missing from the lock resolved")
	}
}

// TestEmbeddedLock checks the shipped toolchain.lock: every managed tool is
// pinned for the platforms the CLI is released for, every asset name follows
// the upstream naming, and every digest is well formed.
func TestEmbeddedLock(t *testing.T) {
	lock, err := loadLock()
	if err != nil {
		t.Fatal(err)
	}
	platforms := []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64"}
	for _, tool := range []string{"melange", "apko", "grype"} {
		entry, ok := lock.Tools[tool]
		if !ok || entry.Version == "" {
			t.Errorf("%s: no pinned version", tool)
			continue
		}
		for _, p := range platforms {
			a, ok := entry.Assets[p]
			if !ok {
				t.Errorf("%s: %s is not pinned", tool, p)
				continue
			}
			goos, goarch, _ := strings.Cut(p, "/")
			if want := assetName(tool, entry.Version, goos, goarch); a.Name != want {
				t.Errorf("%s %s: asset %s, want %s", tool, p, a.Name, want)
			}
			if b, err := hex.DecodeString(a.SHA256); err != nil || len(b) != sha256.Size || a.SHA256 != strings.ToLower(a.SHA256) {
				t.Errorf("%s %s: malformed digest %q", tool, p, a.SHA256)
			}
		}
	}
}

func TestNormalizeVersion(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		// melange prints "melange version v0.20.1" or "melange v0.20.1 ..."
		{"melange version v0.20.1", "v0.20.1"},
		{"melange v0.20.1 (commit abc123)", "v0.20.1"},
		// apko prints "apko version v0.27.0"
		{"apko version v0.27.0", "v0.27.0"},
		// grype --version prints "grype 0.80.0"
		{"grype 0.80.0", "v0.80.0"},
		// already normalized
		{"v0.20.1", "v0.20.1"},
		// no match → return as-is
		{"unknown", "unknown"},
	}
	for _, tc := range cases {
		got := normalizeVersion(tc.input)
		if got != tc.want {
			t.Errorf("normalizeVersion(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

// TestExtractFromTarGzRefusesOversizedBinary checks that an entry over
// maxBinaryBytes fails the install instead of being silently truncated by
// the LimitReader into a cut-off binary that still looks installed.
func TestExtractFromTarGzRefusesOversizedBinary(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	// Only the header is needed: the size check runs before any data is read.
	if err := tw.WriteHeader(&tar.Header{Name: "melange", Mode: 0o755, Size: maxBinaryBytes + 1, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "melange")
	if err := extractFromTarGz(&buf, "melange", dest); err == nil {
		t.Fatal("an oversized binary was extracted")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("a partial binary was left at %s", dest)
	}
}

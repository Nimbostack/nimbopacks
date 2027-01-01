package source

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

const commit = "1a81040fedf764d63b75361fb1858e730e17074a"

func write(t *testing.T, path, content string, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// --- A real git server over HTTPS, reached from inside the real sandbox ---

type gitServer struct {
	url    string // https://127.0.0.1:port/repo.git
	host   string
	commit string
	caPath string

	mu   sync.Mutex
	auth []string // Authorization headers received
}

func (s *gitServer) headers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.auth)
}

// newGitServer serves a repository with one commit, a lightweight tag v1, an
// annotated tag v2, and a second commit tagged v3.
func newGitServer(t *testing.T, populate func(dir string)) *gitServer {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		skipOrFail(t, "git not installed")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		skipOrFail(t, "git-http-backend not installed")
	}

	root := t.TempDir()
	work := filepath.Join(root, "work")
	write(t, filepath.Join(work, "main.go"), "package main\n", 0o644)
	if populate != nil {
		populate(work)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("add", "-A")
	git("commit", "-q", "-m", "one")
	s := &gitServer{commit: git("rev-parse", "HEAD")}
	git("tag", "v1")
	git("tag", "-a", "v2", "-m", "annotated")
	git("commit", "-q", "--allow-empty", "-m", "two")
	git("tag", "v3")
	git("clone", "-q", "--bare", work, filepath.Join(root, "repo.git"))

	handler := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}, Stderr: &bytes.Buffer{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/moved.git/") {
			http.Redirect(w, r, strings.Replace(r.URL.String(), "/moved.git/", "/repo.git/", 1), http.StatusMovedPermanently)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s.host = strings.TrimPrefix(srv.URL, "https://")
	s.url = srv.URL + "/repo.git"
	s.caPath = filepath.Join(root, "ca.pem")
	write(t, s.caPath, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})), 0o644)
	return s
}

// skipOrFail skips a test whose tools are missing. CI sets
// NIMBOPACKS_TEST_REQUIRE_SANDBOX so that a broken setup there fails instead of
// silently dropping the sandbox tests.
func skipOrFail(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("NIMBOPACKS_TEST_REQUIRE_SANDBOX") != "" {
		t.Fatalf("%s, and NIMBOPACKS_TEST_REQUIRE_SANDBOX is set", reason)
	}
	t.Skip(reason)
}

func requireBwrap(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("bwrap", "--ro-bind", "/", "/", "--unshare-all", "true").CombinedOutput(); err != nil {
		skipOrFail(t, fmt.Sprintf("bubblewrap cannot create a sandbox here (%v: %s)", err, bytes.TrimSpace(out)))
	}
}

func (s *gitServer) options(t *testing.T) Options {
	t.Helper()
	return Options{ProjectDir: t.TempDir(), WorkDir: t.TempDir(), TLS: types.TLSConfig{OperatorCACertPaths: []string{s.caPath}}}
}

func (s *gitServer) source(ref string) *types.SourceConfig {
	return &types.SourceConfig{Git: &types.GitSource{URL: s.url, Commit: s.commit, Ref: ref}}
}

func TestPrepare_RealFetch(t *testing.T) {
	requireBwrap(t)
	s := newGitServer(t, nil)

	for _, ref := range []string{"", "v1", "v2"} {
		t.Run("ref="+ref, func(t *testing.T) {
			dir, err := Prepare(t.Context(), s.source(ref), s.options(t))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(filepath.Join(dir, "main.go")); err != nil || string(got) != "package main\n" {
				t.Errorf("main.go = %q, %v", got, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf(".git must be removed, got %v", err)
			}
		})
	}
	for ref, want := range map[string]string{
		"v3":      "but source.git.commit is " + s.commit,
		"main":    "but source.git.commit is " + s.commit,
		"missing": "does not exist",
	} {
		t.Run("ref="+ref, func(t *testing.T) {
			if _, err := Prepare(t.Context(), s.source(ref), s.options(t)); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("want error containing %q, got %v", want, err)
			}
		})
	}
	t.Run("unknown commit", func(t *testing.T) {
		src := s.source("v1") // the tag fallback must not turn into building the tag
		src.Git.Commit = commit
		if _, err := Prepare(t.Context(), src, s.options(t)); err == nil {
			t.Fatal("want an error for a commit the repository does not have")
		}
	})
	t.Run("redirect refused", func(t *testing.T) {
		src := s.source("")
		src.Git.URL = strings.Replace(s.url, "/repo.git", "/moved.git", 1)
		if _, err := Prepare(t.Context(), src, s.options(t)); err == nil {
			t.Fatal("want an error: redirects are off")
		}
	})
	t.Run("server CA not trusted", func(t *testing.T) {
		opts := s.options(t)
		opts.TLS = types.TLSConfig{}
		if _, err := Prepare(t.Context(), s.source(""), opts); err == nil {
			t.Fatal("want a certificate error")
		}
	})
}

func TestPrepare_RealFetchWithToken(t *testing.T) {
	requireBwrap(t)
	s := newGitServer(t, nil)
	opts := s.options(t)
	opts.Policy = Policy{AllowedHosts: []string{s.host}, Token: "s3cret"}
	if _, err := Prepare(t.Context(), s.source("v1"), opts); err != nil {
		t.Fatal(err)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:s3cret"))
	got := s.headers()
	if len(got) == 0 {
		t.Fatal("no requests recorded")
	}
	for _, h := range got {
		if h != want {
			t.Errorf("Authorization = %q, want %q", h, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(opts.WorkDir, "source-credential")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the credential file must be deleted after the fetch")
	}
}

func TestPrepare_RealFetchRefusesEscapingSymlink(t *testing.T) {
	requireBwrap(t)
	s := newGitServer(t, func(dir string) { symlink(t, "../../../../etc/passwd", filepath.Join(dir, "x")) })
	if _, err := Prepare(t.Context(), s.source(""), s.options(t)); err == nil || !strings.Contains(err.Error(), "does not resolve inside") {
		t.Fatalf("got %v", err)
	}
}

// TestSandbox_HidesHome runs a shell in git's sandbox and tries to read a file
// in the real home directory (threat-model SRC-1).
func TestSandbox_HidesHome(t *testing.T) {
	requireBwrap(t)
	home, err := os.UserHomeDir()
	if err != nil {
		skipOrFail(t, "no home directory")
	}
	f := &fetcher{dir: t.TempDir(), sandboxed: true}
	run := func(script string) string {
		t.Helper()
		out, stderr, err := execCommand(t.Context(), f.env(""), append(f.bwrapArgs(), "/bin/sh", "-c", script))
		if err != nil {
			t.Fatalf("%v: %s", err, stderr)
		}
		return strings.TrimSpace(string(out))
	}
	if got := run("test -e '" + home + "' && echo visible || echo hidden"); got != "hidden" {
		t.Errorf("home directory is %s inside the sandbox", got)
	}
	if got := run("touch /src/ok && (touch /usr/x 2>/dev/null && echo writable || echo read-only)"); got != "read-only" {
		t.Errorf("/usr is %s inside the sandbox", got)
	}
}

// --- Command construction, with git and bwrap replaced ---

type call struct {
	env, argv []string
	credMode  fs.FileMode
}

// fakeGit records every command and answers like a server at commit.
func fakeGit(t *testing.T, workDir string, present ...string) *[]call {
	t.Helper()
	origLook, origExec := lookPath, execCommand
	t.Cleanup(func() { lookPath, execCommand = origLook, origExec })
	lookPath = func(name string) (string, error) {
		if slices.Contains(present, name) {
			return "/usr/bin/" + name, nil
		}
		return "", exec.ErrNotFound
	}
	calls := &[]call{}
	execCommand = func(_ context.Context, env, argv []string) ([]byte, []byte, error) {
		c := call{env: env, argv: argv}
		if info, err := os.Stat(filepath.Join(workDir, "source-credential")); err == nil {
			c.credMode = info.Mode().Perm()
		}
		*calls = append(*calls, c)
		if slices.Contains(argv, "rev-parse") {
			return []byte(commit + "\n"), nil, nil
		}
		if slices.Contains(argv, "ls-remote") {
			return []byte(commit + "\trefs/tags/v1\n"), nil, nil
		}
		return nil, nil, nil
	}
	return calls
}

func fakeSource() *types.SourceConfig {
	return &types.SourceConfig{Git: &types.GitSource{URL: "https://github.com/a/b", Commit: commit, Ref: "v1"}}
}

func TestPrepare_CommandsAreSandboxedAndHardened(t *testing.T) {
	t.Setenv("SECRET_FROM_CI", "leak")
	t.Setenv("HTTPS_PROXY", "http://user:proxypass@proxy:3128")
	opts := Options{ProjectDir: t.TempDir(), WorkDir: t.TempDir(), Policy: Policy{AllowedHosts: []string{"github.com"}, Token: "s3cret"}}
	calls := fakeGit(t, opts.WorkDir, "bwrap", "git")
	if _, err := Prepare(t.Context(), fakeSource(), opts); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 5 { // init, fetch, checkout, rev-parse, ls-remote
		t.Fatalf("got %d commands", len(*calls))
	}
	for _, c := range *calls {
		line := strings.Join(c.argv, " ")
		if c.argv[0] != "bwrap" {
			t.Errorf("not sandboxed: %s", line)
		}
		for _, want := range append([]string{"--unshare-all", "--cap-drop ALL", "--bind " + filepath.Join(opts.WorkDir, "source") + " /src"}, strings.Join(hardening, " ")) {
			if !strings.Contains(line, want) {
				t.Errorf("missing %q in: %s", want, line)
			}
		}
		if n := strings.Count(line, "--bind "); n != 1 {
			t.Errorf("%d writable binds, want 1: %s", n, line)
		}
		all := line + " " + strings.Join(c.env, " ")
		for _, secret := range []string{"s3cret", base64.StdEncoding.EncodeToString([]byte("x-access-token:s3cret")), "leak"} {
			if strings.Contains(all, secret) {
				t.Errorf("%q reached argv or env: %s", secret, all)
			}
		}
		if strings.Contains(line, "proxypass") {
			t.Error("the proxy password must not be on the command line")
		}
		if !slices.Contains(c.env, "HTTPS_PROXY=http://user:proxypass@proxy:3128") {
			t.Error("the proxy setting must reach git")
		}
		if c.credMode != 0o600 {
			t.Errorf("credential file mode = %o, want 600", c.credMode)
		}
		if strings.Contains(line, "https://github.com/a/b") && !strings.Contains(line, "-- https://github.com/a/b") {
			t.Errorf("the URL must follow --: %s", line)
		}
	}
}

func TestPrepare_NoSilentFallback(t *testing.T) {
	opts := func(sandbox string) Options {
		return Options{ProjectDir: t.TempDir(), WorkDir: t.TempDir(), Policy: Policy{Sandbox: sandbox}}
	}
	o := opts("")
	calls := fakeGit(t, o.WorkDir, "git")
	if _, err := Prepare(t.Context(), fakeSource(), o); !errors.Is(err, errNoBubblewrap) || len(*calls) != 0 {
		t.Fatalf("want errNoBubblewrap before any command, got %v after %d", err, len(*calls))
	}
	if _, err := Prepare(t.Context(), fakeSource(), opts(SandboxNone)); err != nil {
		t.Fatal(err)
	}
	for _, c := range *calls {
		if c.argv[0] != "git" || !strings.Contains(strings.Join(c.argv, " "), strings.Join(hardening, " ")) {
			t.Errorf("unsandboxed git must still be hardened: %v", c.argv)
		}
	}
	if _, err := Prepare(t.Context(), fakeSource(), opts("docker")); err == nil {
		t.Error("want an error for an unknown sandbox")
	}
}

func TestPrepare_CommitMismatch(t *testing.T) {
	opts := Options{ProjectDir: t.TempDir(), WorkDir: t.TempDir()}
	fakeGit(t, opts.WorkDir, "bwrap", "git")
	src := fakeSource()
	src.Git.Commit = strings.Repeat("b", 40)
	if _, err := Prepare(t.Context(), src, opts); err == nil || !strings.Contains(err.Error(), "pins") {
		t.Fatalf("got %v", err)
	}
}

func TestCheckPolicy(t *testing.T) {
	cases := []struct {
		name, url string
		policy    Policy
		wantErr   string
	}{
		{name: "open by default", url: "https://any.example/a"},
		{name: "listed", url: "https://GitHub.com/a", policy: Policy{AllowedHosts: []string{"github.com"}, Token: "t"}},
		{name: "default port", url: "https://github.com:443/a", policy: Policy{AllowedHosts: []string{"github.com"}}},
		{name: "not listed", url: "https://evil.example/a", policy: Policy{AllowedHosts: []string{"github.com"}}, wantErr: "not in NIMBOPACKS_SOURCE_HOSTS"},
		{name: "subdomain", url: "https://x.github.com/a", policy: Policy{AllowedHosts: []string{"github.com"}}, wantErr: "not in"},
		{name: "other port", url: "https://github.com:8443/a", policy: Policy{AllowedHosts: []string{"github.com"}, Token: "t"}, wantErr: "not in"},
		{name: "token without hosts", url: "https://github.com/a", policy: Policy{Token: "t"}, wantErr: "needs NIMBOPACKS_SOURCE_HOSTS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := checkPolicy(tc.url, tc.policy)
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("want %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestParseHosts(t *testing.T) {
	got, err := ParseHosts(" GitHub.com, git.example.com:8443 ,")
	if err != nil || !slices.Equal(got, []string{"github.com", "git.example.com:8443"}) {
		t.Errorf("got %v, %v", got, err)
	}
	for _, bad := range []string{"", " , ", "https://github.com", "*.github.com"} {
		if _, err := ParseHosts(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

// --- Tree checks ---

func TestCheckTree(t *testing.T) {
	cases := []struct {
		name    string
		build   func(t *testing.T, dir string)
		wantErr string
	}{
		{name: "links inside", build: func(t *testing.T, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "a/b/file"), "x", 0o644)
			symlink(t, "a/b/file", filepath.Join(dir, "ok"))
			symlink(t, "../b", filepath.Join(dir, "a/b/dir"))
			symlink(t, "missing", filepath.Join(dir, "dangling"))
		}},
		{name: "absolute", wantErr: "absolute path", build: func(t *testing.T, dir string) {
			t.Helper()
			symlink(t, "/etc/passwd", filepath.Join(dir, "x"))
		}},
		{name: "escaping", wantErr: "does not resolve inside", build: func(t *testing.T, dir string) {
			t.Helper()
			symlink(t, "../x", filepath.Join(dir, "x"))
		}},
		{name: "escaping and dangling", wantErr: "does not resolve inside", build: func(t *testing.T, dir string) {
			t.Helper()
			symlink(t, "../../no/such/file", filepath.Join(dir, "x"))
		}},
		{name: "escaping only as a chain", wantErr: "does not resolve inside", build: func(t *testing.T, dir string) {
			t.Helper()
			// a/b/x cleans to a/x, but a/b/d is the root, so it opens ../x.
			symlink(t, "../..", filepath.Join(dir, "a/b/d"))
			symlink(t, "d/../x", filepath.Join(dir, "a/b/x"))
		}},
		{name: "fifo", wantErr: "special file", build: func(t *testing.T, dir string) {
			t.Helper()
			if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
				t.Skip(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "tree")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			tc.build(t, dir)
			err := checkTree(dir)
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("want %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestApplyOverlay(t *testing.T) {
	overlay, dir, outside := t.TempDir(), t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, "victim"), "keep", 0o644)
	write(t, filepath.Join(dir, "conf/core.yaml"), "upstream", 0o600)
	write(t, filepath.Join(dir, "untouched"), "upstream", 0o644)
	symlink(t, filepath.Join(outside, "victim"), filepath.Join(dir, "link"))
	write(t, filepath.Join(overlay, "conf/core.yaml"), "mine", 0o666)
	write(t, filepath.Join(overlay, "new/run.sh"), "#!", 0o700)
	write(t, filepath.Join(overlay, "link"), "mine", 0o644)

	if err := applyOverlay(overlay, dir); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]struct {
		content string
		mode    fs.FileMode
	}{
		"conf/core.yaml": {"mine", 0o644},
		"new/run.sh":     {"#!", 0o755},
		"link":           {"mine", 0o644},
		"untouched":      {"upstream", 0o644},
	} {
		info, err := os.Lstat(filepath.Join(dir, path))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(filepath.Join(dir, path))
		if string(got) != want.content || info.Mode() != want.mode {
			t.Errorf("%s = %q %v, want %q %v", path, got, info.Mode(), want.content, want.mode)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(outside, "victim")); string(got) != "keep" {
		t.Error("the overlay wrote through a symlink")
	}

	for name, build := range map[string]func(dir string){
		"symlink": func(d string) { symlink(t, "x", filepath.Join(d, "l")) },
		".git":    func(d string) { write(t, filepath.Join(d, ".git/config"), "", 0o644) },
	} {
		bad := t.TempDir()
		build(bad)
		if err := applyOverlay(bad, t.TempDir()); err == nil {
			t.Errorf("%s in the overlay must be refused", name)
		}
	}
}

func TestApplyOverlay_ParentSymlinkCannotEscape(t *testing.T) {
	overlay, dir, outside := t.TempDir(), t.TempDir(), t.TempDir()
	symlink(t, outside, filepath.Join(dir, "sub"))
	write(t, filepath.Join(overlay, "sub/file"), "x", 0o644)
	if err := applyOverlay(overlay, dir); err == nil {
		t.Error("want an error")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Error("the overlay escaped the source tree")
	}
}

func TestPrintable(t *testing.T) {
	if got := printable("a\x1b[31mb\rc\n"); got != "a[31mbc\n" {
		t.Errorf("got %q", got)
	}
}

// git runs its HTTPS transport in a child process, which must not outlive a
// canceled fetch. The FIFO reaches EOF only once every process holding it ends.
func TestExecCommand_CancelEndsChildProcesses(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "alive")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := execCommand(ctx, []string{"PATH=" + os.Getenv("PATH")}, []string{"sh", "-c", `sleep 30 >"$0" & wait`, fifo})
		done <- err
	}()

	childEnded := make(chan error, 1)
	go func() {
		f, err := os.Open(fifo) // blocks until the child has opened it
		if err != nil {
			childEnded <- err
			return
		}
		defer f.Close()
		cancel()
		_, err = io.Copy(io.Discard, f)
		childEnded <- err
	}()

	select {
	case err := <-childEnded:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the child process is still running after the command was canceled")
	}
	if err := <-done; err == nil {
		t.Error("a canceled command must return an error")
	}
}

// git is outside the terminal's process group, so Ctrl-C reaches it only
// through the fetch context.
func TestFetchContext_CanceledBySignal(t *testing.T) {
	ctx, cancel := fetchContext(t.Context())
	defer cancel()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Errorf("got %v", ctx.Err())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SIGTERM did not cancel the fetch")
	}
}

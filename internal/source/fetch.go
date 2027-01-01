package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

// Paths inside the sandbox.
const (
	guestSource     = "/src"
	guestCredential = "/nimbopacks/gitconfig" // #nosec G101 -- a path, not a credential
	guestCABundle   = "/nimbopacks/ca.pem"
)

// hardening is passed to every git command that talks to the network or writes
// the tree. https is the only transport, whatever validation let through;
// redirects are off so that the host in nimpack.yaml is the host contacted and
// a credential cannot be steered elsewhere; and nothing configured on this
// machine (credential helpers, hooks, fsmonitor) can run.
var hardening = []string{
	"-c", "protocol.allow=never",
	"-c", "protocol.https.allow=always",
	"-c", "http.followRedirects=false",
	"-c", "credential.helper=",
	"-c", "core.askPass=",
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
}

// proxyVars are passed through so that fetches work behind a corporate proxy.
var proxyVars = []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"}

// Seams for tests.
var (
	lookPath = exec.LookPath

	execCommand = func(ctx context.Context, env, argv []string) (stdout, stderr []byte, err error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- argv is built in this file; config values are validated and follow "--"
		cmd.Env = env
		// git runs its HTTPS transport in a child process. Killing only git
		// would leave that child waiting on a stalled server.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		cmd.WaitDelay = 5 * time.Second
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err = cmd.Run()
		return out.Bytes(), errOut.Bytes(), err
	}
)

var errNoBubblewrap = errors.New("bubblewrap (bwrap) not found; it isolates git while it reads a repository chosen by nimpack.yaml. " +
	"Install it (for example `apt install bubblewrap`), or pass --fetch-sandbox none to run git directly on this machine: " +
	"a git vulnerability could then run code as your user")

// fetchContext limits a fetch to fetchTimeout and cancels it on the signals
// that end nimbopacks. git has its own process group, so a Ctrl-C in the
// terminal does not reach it directly.
func fetchContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	var signals []os.Signal
	for _, s := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		// Under nohup, for example, SIGHUP must stay ignored.
		if !signal.Ignored(s) {
			signals = append(signals, s)
		}
	}
	if len(signals) == 0 { // NotifyContext would take this to mean every signal
		return ctx, cancel
	}
	ctx, stop := signal.NotifyContext(ctx, signals...)
	return ctx, func() { stop(); cancel() }
}

type fetcher struct {
	dir        string // host path of the checkout
	sandboxed  bool
	caBundle   string // host path, or ""
	credential string // host path, or ""
}

// selectSandbox never falls back: like the build runner (threat-model RUN-1),
// a missing bwrap is an error unless the operator chose to go without.
func (f *fetcher) selectSandbox(requested string) error {
	switch requested {
	case "", SandboxBubblewrap:
		if _, err := lookPath("bwrap"); err != nil {
			return errNoBubblewrap
		}
		f.sandboxed = true
	case SandboxNone:
		fmt.Fprintln(os.Stderr, "warning: --fetch-sandbox none: git runs unsandboxed on a repository chosen by nimpack.yaml")
	default:
		return fmt.Errorf("--fetch-sandbox %q is not supported; supported: %s, %s", requested, SandboxBubblewrap, SandboxNone)
	}
	if _, err := lookPath("git"); err != nil {
		return errors.New("git not found; it is needed to fetch source.git")
	}
	return nil
}

func (f *fetcher) fetch(ctx context.Context, src *types.GitSource) error {
	format := "sha1"
	if len(src.Commit) == 64 {
		format = "sha256"
	}
	if _, err := f.git(ctx, "init", "-q", "--template=", "--object-format="+format); err != nil {
		return err
	}

	fetchArgs := []string{"fetch", "-q", "--depth", "1", "--no-tags", "--no-recurse-submodules", "--", src.URL}
	if _, err := f.git(ctx, append(fetchArgs, src.Commit)...); err != nil {
		// Some servers refuse to serve a bare commit. The ref then only finds
		// the object; the rev-parse check below still decides.
		if src.Ref == "" || ctx.Err() != nil {
			return fmt.Errorf("fetching %s at %s: %w", src.URL, src.Commit, err)
		}
		if _, refErr := f.git(ctx, append(fetchArgs, "refs/tags/"+src.Ref)...); refErr != nil {
			return fmt.Errorf("fetching %s at %s: %w", src.URL, src.Commit, err)
		}
	}
	if _, err := f.git(ctx, "-c", "advice.detachedHead=false", "checkout", "-q", "--detach", src.Commit, "--"); err != nil {
		return fmt.Errorf("checking out %s: %w", src.Commit, err)
	}
	head, err := f.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	if head = strings.TrimSpace(head); head != src.Commit {
		return fmt.Errorf("source.git: fetched commit %q, but nimpack.yaml pins %s", printable(head), src.Commit)
	}

	if src.Ref != "" {
		tag, branch := "refs/tags/"+src.Ref, "refs/heads/"+src.Ref
		out, err := f.git(ctx, "ls-remote", "--", src.URL, tag, tag+"^{}", branch)
		if err != nil {
			return fmt.Errorf("looking up source.git.ref %q: %w", src.Ref, err)
		}
		return checkRef(out, src)
	}
	return nil
}

// checkRef requires the tag or branch src.Ref to be at src.Commit in
// ls-remote's output.
func checkRef(lsRemote string, src *types.GitSource) error {
	refs := map[string]string{}
	for line := range strings.SplitSeq(lsRemote, "\n") {
		if id, name, ok := strings.Cut(line, "\t"); ok {
			refs[strings.TrimSpace(name)] = id
		}
	}
	tag := refs["refs/tags/"+src.Ref]
	// An annotated tag has its own object ID; ^{} is the commit it points to.
	if peeled := refs["refs/tags/"+src.Ref+"^{}"]; peeled != "" {
		tag = peeled
	}
	branch := refs["refs/heads/"+src.Ref]
	switch {
	case tag == src.Commit || branch == src.Commit:
		return nil
	case tag == "" && branch == "":
		return fmt.Errorf("source.git.ref %q does not exist in %s", src.Ref, src.URL)
	case tag == "":
		tag = branch
	}
	return fmt.Errorf("source.git.ref %q is at %s, but source.git.commit is %s. Either the ref was moved upstream or only one of the two was updated",
		src.Ref, printable(tag), src.Commit)
}

// git runs one hardened git command in the checkout and returns its stdout.
func (f *fetcher) git(ctx context.Context, args ...string) (string, error) {
	dir, credential, caBundle := f.dir, f.credential, f.caBundle
	var argv []string
	if f.sandboxed {
		argv = f.bwrapArgs()
		dir = guestSource
		if credential != "" {
			credential = guestCredential
		}
		if caBundle != "" {
			caBundle = guestCABundle
		}
	}
	argv = append(argv, "git", "-C", dir)
	argv = append(argv, hardening...)
	if caBundle != "" {
		argv = append(argv, "-c", "http.sslCAInfo="+caBundle)
	}
	argv = append(argv, args...)

	stdout, stderr, err := execCommand(ctx, f.env(credential), argv)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("git %s: %w", args[0], ctx.Err())
		}
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, printable(strings.TrimSpace(string(stderr))))
	}
	return string(stdout), nil
}

// env is the complete environment of git, and of bwrap around it: nothing else
// is inherited. It is set on the process rather than with bwrap's --setenv
// because a proxy URL can hold a password and arguments are visible in ps.
func (f *fetcher) env(credential string) []string {
	path := "/usr/bin:/bin"
	if !f.sandboxed {
		path = os.Getenv("PATH")
	}
	globalConfig := "/dev/null"
	if credential != "" {
		globalConfig = credential
	}
	env := []string{
		"PATH=" + path,
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + globalConfig,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_LFS_SKIP_SMUDGE=1",
	}
	for _, name := range proxyVars {
		if v := os.Getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// bwrapArgs builds the sandbox: the system's programs and CA roots read-only,
// the checkout writable, the network, and nothing else. The user's home
// directory does not exist inside it.
func (f *fetcher) bwrapArgs() []string {
	args := []string{
		"bwrap",
		"--unshare-all", "--share-net",
		"--die-with-parent", "--new-session",
		"--cap-drop", "ALL",
		"--ro-bind", "/usr", "/usr",
	}
	// Symlinks into /usr on merged-/usr distributions, real directories elsewhere.
	for _, dir := range []string{"/bin", "/sbin", "/lib", "/lib32", "/lib64"} {
		info, err := os.Lstat(dir)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(dir); err == nil {
				args = append(args, "--symlink", target, dir)
			}
			continue
		}
		args = append(args, "--ro-bind", dir, dir)
	}
	for _, p := range []string{
		"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf",
		"/etc/pki", "/etc/ssl", "/etc/ca-certificates", "/etc/crypto-policies",
	} {
		args = append(args, "--ro-bind-try", p, p)
	}
	args = append(args, "--dev", "/dev", "--tmpfs", "/tmp", "--bind", f.dir, guestSource)
	if f.caBundle != "" {
		args = append(args, "--ro-bind", f.caBundle, guestCABundle)
	}
	if f.credential != "" {
		args = append(args, "--ro-bind", f.credential, guestCredential)
	}
	return append(args, "--")
}

// printable drops control characters from text a remote server can influence,
// so that it cannot send escape sequences to the user's terminal.
func printable(s string) string {
	const maxLen = 2000
	if len(s) > maxLen {
		s = s[:maxLen] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}

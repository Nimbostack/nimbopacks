// Package source fetches the upstream commit named by source.git in
// nimpack.yaml and turns it into a plain directory that packs and backends can
// treat like a local project (ADR-0006 Part A).
//
// Everything about the repository is untrusted: its URL comes from
// nimpack.yaml and its content from whatever that URL serves. git therefore
// runs inside a bubblewrap sandbox, and the resulting tree is checked before
// anything on the host reads it (threat-model SRC-1 to SRC-5).
package source

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Nimbostack/nimbopacks/internal/config"
	"github.com/Nimbostack/nimbopacks/internal/types"
	tlsutil "github.com/Nimbostack/nimbopacks/internal/utils"
)

// Values of --fetch-sandbox.
const (
	SandboxBubblewrap = "bubblewrap" // the default
	SandboxNone       = "none"
)

// defaultTokenUser is the user name GitHub expects with an access token. Other
// hosts ignore it or document their own.
const defaultTokenUser = "x-access-token"

// fetchTimeout bounds a server that accepts the connection and then stalls.
const fetchTimeout = 15 * time.Minute

// Policy is what the operator, not the repository, decides about fetching. It
// comes only from flags and environment variables.
type Policy struct {
	// AllowedHosts limits fetches to these hosts when it is not empty. An
	// entry is a host name, or host:port for a port other than 443.
	AllowedHosts []string

	// Token authenticates to a private repository. It needs AllowedHosts.
	Token string
	// TokenUser is the user name sent with Token.
	TokenUser string

	// Sandbox is SandboxBubblewrap, SandboxNone, or "" for the default.
	Sandbox string
}

// Options says where to fetch to and under which policy.
type Options struct {
	ProjectDir string // resolves source.overlay and tls paths
	WorkDir    string // per-build work dir; the tree is written to WorkDir/source
	TLS        types.TLSConfig
	Policy     Policy
}

// ParseHosts splits a NIMBOPACKS_SOURCE_HOSTS value. A value with no hosts is
// an error: an unset CI variable expands to "", and reading that as "allow
// every host" would silently remove the restriction.
func ParseHosts(value string) ([]string, error) {
	var hosts []string
	for h := range strings.SplitSeq(value, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if strings.ContainsAny(h, "/@* ") {
			return nil, fmt.Errorf("NIMBOPACKS_SOURCE_HOSTS: %q is not a host name; list exact hosts such as github.com", h)
		}
		hosts = append(hosts, h)
	}
	if len(hosts) == 0 {
		return nil, errors.New("NIMBOPACKS_SOURCE_HOSTS is set but names no host; unset it to allow any host")
	}
	return hosts, nil
}

// Prepare fetches the pinned commit, checks the tree, applies the overlay and
// returns the resulting directory. src must have passed config.Validate.
func Prepare(ctx context.Context, src *types.SourceConfig, opts Options) (string, error) {
	git := src.Git
	host, err := checkPolicy(git.URL, opts.Policy)
	if err != nil {
		return "", err
	}

	dir := filepath.Join(opts.WorkDir, "source")
	if err := os.Mkdir(dir, 0o755); err != nil { // #nosec G301 -- a source checkout, read by the build sandbox
		return "", fmt.Errorf("creating source dir: %w", err)
	}

	f := &fetcher{dir: dir}
	if err := f.selectSandbox(opts.Policy.Sandbox); err != nil {
		return "", err
	}

	bundle := filepath.Join(opts.WorkDir, "source-ca.pem")
	ok, err := tlsutil.WriteHostBundle(bundle, opts.ProjectDir, opts.TLS)
	if err != nil {
		return "", fmt.Errorf("preparing CA certs for the source fetch: %w", err)
	}
	if ok {
		f.caBundle = bundle
	}

	if opts.Policy.Token != "" {
		cred := filepath.Join(opts.WorkDir, "source-credential")
		if err := writeCredential(cred, host, opts.Policy); err != nil {
			return "", err
		}
		defer os.Remove(cred)
		f.credential = cred
	}

	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	if err := f.fetch(ctx, git); err != nil {
		return "", err
	}

	// The pin does not cover .git, so nothing downstream may read it (A6).
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		return "", fmt.Errorf("removing .git from the fetched source: %w", err)
	}
	if err := checkTree(dir); err != nil {
		return "", fmt.Errorf("source.git: %w", err)
	}

	if src.Overlay != "" {
		overlay, err := config.OverlayDir(opts.ProjectDir, src.Overlay)
		if err != nil {
			return "", err
		}
		if err := applyOverlay(overlay, dir); err != nil {
			return "", fmt.Errorf("source.overlay: %w", err)
		}
		// Again: a new directory can change where an existing link leads.
		if err := checkTree(dir); err != nil {
			return "", fmt.Errorf("source tree after source.overlay: %w", err)
		}
	}
	return dir, nil
}

// checkPolicy applies A7 and A10 and returns the URL's host[:port].
func checkPolicy(rawURL string, p Policy) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", errors.New("source.git.url is not a valid URL")
	}
	// host:port must match as a whole, so that listing a host does not also
	// trust (or send the token to) another service on the same machine.
	host := strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	listed := slices.Contains(p.AllowedHosts, host) || slices.Contains(p.AllowedHosts, host+":443")

	if p.Token != "" && len(p.AllowedHosts) == 0 {
		return "", errors.New("NIMBOPACKS_SOURCE_TOKEN needs NIMBOPACKS_SOURCE_HOSTS: the URL comes from nimpack.yaml, so the hosts that may receive the token must be listed")
	}
	if len(p.AllowedHosts) > 0 && !listed {
		return "", fmt.Errorf("source.git.url host %q is not in NIMBOPACKS_SOURCE_HOSTS (%s)", host, strings.Join(p.AllowedHosts, ", "))
	}
	return host, nil
}

// writeCredential writes the token as a git config file scoped to host. A file
// keeps the token off every command line, where ps would show it.
func writeCredential(path, host string, p Policy) error {
	user := p.TokenUser
	if user == "" {
		user = defaultTokenUser
	}
	if strings.ContainsAny(user, ":\r\n") {
		return errors.New("NIMBOPACKS_SOURCE_USER must not contain a colon or newline")
	}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + p.Token))
	content := fmt.Sprintf("[http \"https://%s/\"]\n\textraHeader = \"Authorization: Basic %s\"\n", host, basic)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("writing source credential: %w", err)
	}
	return nil
}

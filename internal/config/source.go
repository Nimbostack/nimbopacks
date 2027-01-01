package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Nimbostack/nimbopacks/internal/types"
	tlsutil "github.com/Nimbostack/nimbopacks/internal/utils"
)

var (
	// sourceURLRe is an allowlist on top of url.Parse. The URL reaches git's
	// argv, melange's env file and an image annotation, so it is limited to
	// characters that mean nothing special in any of them.
	sourceURLRe = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?/[A-Za-z0-9._~/+%@-]+$`)

	commitRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	refRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)
)

// validateSource applies ADR-0006 A2 and A3. nimpack.yaml may come from a
// repository the operator does not control, so everything here is checked
// before any of it reaches git (threat-model SRC-2).
func validateSource(s *types.SourceConfig) error {
	if s == nil {
		return nil
	}
	if s.Git == nil {
		return errors.New("source.git is required when source is set")
	}
	if err := validateSourceURL(s.Git.URL); err != nil {
		return err
	}
	if s.Git.Commit == "" {
		return errors.New("source.git.commit is required: a tag or branch can move, so only a full commit ID pins the source")
	}
	if !commitRe.MatchString(s.Git.Commit) {
		return fmt.Errorf("source.git.commit %q must be a full commit ID: 40 (or, for SHA-256 repositories, 64) lowercase hex digits", s.Git.Commit)
	}
	if ref := s.Git.Ref; ref != "" {
		bad := !refRe.MatchString(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "//") ||
			strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, ".lock")
		if bad {
			return fmt.Errorf("source.git.ref %q is not a valid tag or branch name", ref)
		}
		if strings.HasPrefix(ref, "refs/") {
			return fmt.Errorf("source.git.ref %q must be the short name, without refs/tags/ or refs/heads/", ref)
		}
	}
	return nil
}

func validateSourceURL(raw string) error {
	if raw == "" {
		return errors.New("source.git.url is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		// Not %w, and not the URL: it may carry a password.
		return errors.New("source.git.url is not a valid URL")
	}
	if u.User != nil {
		return errors.New("source.git.url must not contain credentials; for a private repository set NIMBOPACKS_SOURCE_TOKEN and NIMBOPACKS_SOURCE_HOSTS")
	}
	if u.Scheme != "https" {
		return fmt.Errorf("source.git.url %q must be an https:// URL; no other transport is supported", raw)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("source.git.url %q must not have a query or fragment", raw)
	}
	if !sourceURLRe.MatchString(raw) {
		return fmt.Errorf("source.git.url %q must be https://<host>/<path> using only letters, digits and . _ ~ / + %% @ -", raw)
	}
	return nil
}

// OverlayDir resolves source.overlay to a directory strictly inside the
// project, following symlinks.
func OverlayDir(projectDir, overlay string) (string, error) {
	if filepath.IsAbs(overlay) {
		return "", fmt.Errorf("source.overlay %q must be relative to the project directory", overlay)
	}
	dir, err := tlsutil.ContainedPath(projectDir, overlay, "source.overlay")
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("source.overlay: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("source.overlay %q is not a directory", overlay)
	}
	root, err := tlsutil.ContainedPath(projectDir, ".", "project directory")
	if err != nil {
		return "", err
	}
	if dir == root {
		return "", fmt.Errorf("source.overlay %q is the project directory itself; use a subdirectory", overlay)
	}
	return dir, nil
}

// ValidateArchs rejects unknown and repeated architectures. field names where
// the list came from: image.archs or --arch.
func ValidateArchs(field string, archs []string) error {
	seen := map[string]bool{}
	for _, a := range archs {
		if !slices.Contains(types.Archs, a) {
			hint := ""
			switch a {
			case "amd64":
				hint = "; use " + types.ArchX86_64
			case "arm64":
				hint = "; use " + types.ArchAarch64
			}
			return fmt.Errorf("%s: %q is not supported%s (supported: %s)", field, a, hint, strings.Join(types.Archs, ", "))
		}
		if seen[a] {
			return fmt.Errorf("%s: %q is listed twice", field, a)
		}
		seen[a] = true
	}
	return nil
}

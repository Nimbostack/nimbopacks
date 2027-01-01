// Package tlsutil handles custom CA certificates across the entire nimbopacks pipeline.
// This package provides helpers for all five scenarios.
package tlsutil

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

// LoadCACerts reads all custom CA certificates from the TLS config
// and returns a combined PEM bundle. Every file must hold only PEM
// CERTIFICATE blocks that parse as X.509; anything else fails the build
// (see validateCertPEM). Paths from nimpack.yaml must also resolve inside
// srcDir (see CheckCAPaths); paths the operator passed with --ca-cert may be
// anywhere.
func LoadCACerts(srcDir string, cfg types.TLSConfig) ([]byte, error) {
	var combined []byte
	add := func(name, path string) error {
		// #nosec G304 -- config paths are contained to srcDir by containedPath; operator paths are the operator's choice. Either way the content is rejected unless it is X.509 certificates.
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("reading CA cert %s: %w", name, err)
		}
		if err := validateCertPEM(data); err != nil {
			return fmt.Errorf("CA cert %s: %w", name, err)
		}
		combined = append(combined, data...)
		if !strings.HasSuffix(string(data), "\n") {
			combined = append(combined, '\n')
		}
		return nil
	}

	// Individual cert files from nimpack.yaml, contained to the project.
	for _, certPath := range cfg.CACertPaths {
		resolved, err := containedPath(srcDir, certPath, "tls.ca_cert_paths")
		if err != nil {
			return nil, err
		}
		if err := add(certPath, resolved); err != nil {
			return nil, err
		}
	}

	// All certs from a directory named in nimpack.yaml. Each entry is
	// contained separately: a symlink inside the directory could point out.
	if cfg.CADirPath != "" {
		files, err := caDirFiles(srcDir, cfg.CADirPath)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if err := add(f[0], f[1]); err != nil {
				return nil, err
			}
		}
	}

	// Files the operator named on the command line.
	for _, certPath := range cfg.OperatorCACertPaths {
		if err := add(certPath, resolvePath(srcDir, certPath)); err != nil {
			return nil, err
		}
	}

	return combined, nil
}

// CheckCAPaths reports the first CA path from nimpack.yaml that does not
// resolve inside srcDir. config.ValidateProject calls it so that a config
// reaching outside the project fails at load time, before any build step
// runs; LoadCACerts applies the same rule again where the files are read.
func CheckCAPaths(srcDir string, cfg types.TLSConfig) error {
	for _, certPath := range cfg.CACertPaths {
		if _, err := containedPath(srcDir, certPath, "tls.ca_cert_paths"); err != nil {
			return err
		}
	}
	if cfg.CADirPath != "" {
		if _, err := caDirFiles(srcDir, cfg.CADirPath); err != nil {
			return err
		}
	}
	return nil
}

// caDirFiles returns {name, resolved path} for each .pem or .crt file in
// dir, after checking that dir and every one of those files resolve inside
// srcDir.
func caDirFiles(srcDir, dir string) ([][2]string, error) {
	resolved, err := containedPath(srcDir, dir, "tls.ca_dir_path")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return nil, fmt.Errorf("reading CA dir %s: %w", dir, err)
	}
	var files [][2]string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".pem") && !strings.HasSuffix(name, ".crt") {
			continue
		}
		file, err := containedPath(srcDir, filepath.Join(resolved, name), "tls.ca_dir_path entry")
		if err != nil {
			return nil, err
		}
		files = append(files, [2]string{name, file})
	}
	return files, nil
}

// containedPath resolves path (relative to srcDir, or absolute) with every
// symlink followed, and returns it only if the result is inside srcDir.
// nimpack.yaml may come from a repository the operator does not control, and
// without this a ca_cert_paths entry such as ../../.ssh/id_rsa or
// ~/.docker/config.json would be read on the build host (threat-model CFG-1,
// mitigation 1). Content validation (mitigation 2) still applies to
// whatever this lets through.
func containedPath(srcDir, path, field string) (string, error) {
	resolved, err := ContainedPath(srcDir, path, field)
	if errors.Is(err, ErrOutsideProject) {
		return "", fmt.Errorf("%w. nimpack.yaml may only name CA files inside the project; "+
			"for a CA elsewhere on this machine, pass --ca-cert or set NIMBOPACKS_CA_CERT", err)
	}
	return resolved, err
}

// ErrOutsideProject is returned by ContainedPath for a path that leaves the
// project directory.
var ErrOutsideProject = errors.New("resolves outside the project directory")

// ContainedPath resolves path (relative to srcDir, or absolute), following
// every symlink, and returns it only if the result is inside srcDir. field
// names the config key in errors.
func ContainedPath(srcDir, path, field string) (string, error) {
	root, err := filepath.Abs(srcDir)
	if err != nil {
		return "", err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return "", fmt.Errorf("resolving project directory: %w", err)
	}
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, full)
	}
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", fmt.Errorf("%s: %w", field, err)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s: %q %w", field, path, ErrOutsideProject)
	}
	return resolved, nil
}

// validateCertPEM rejects anything that is not a PEM bundle of X.509
// certificates. tls.ca_cert_paths comes from nimpack.yaml, which may not be
// trusted, and the bundle is copied into the image by default. A path that
// points at an SSH key or a registry credential file must therefore fail the
// build rather than ship (threat model CFG-1, mitigation 2). Text between
// PEM blocks is allowed, as in the comment headers of common CA bundles, but
// a BEGIN line is not text: every one must open a block that decodes.
func validateCertPEM(data []byte) error {
	// pem.Decode skips anything it cannot decode as if it were comment text,
	// including a block with no END line. A truncated private key after the
	// last certificate, or between two, would otherwise pass and be copied
	// into the image. Counting BEGIN lines against decoded blocks rejects both.
	begins := bytes.Count(data, []byte("-----BEGIN"))
	count := 0
	for rest := data; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		count++
		// Name the block type, never its content: the point is not to echo secrets.
		if block.Type != "CERTIFICATE" {
			return fmt.Errorf("PEM block %d is %q; only CERTIFICATE blocks are allowed", count, block.Type)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Errorf("PEM block %d is not a valid X.509 certificate: %w", count, err)
		}
	}
	if count == 0 {
		return errors.New("no PEM certificates found")
	}
	if begins != count {
		return fmt.Errorf("%d PEM BEGIN line(s) but only %d complete block(s); a block is truncated or malformed", begins, count)
	}
	return nil
}

// NewTLSConfig creates a *tls.Config that trusts both system CAs
// and any custom CAs from the nimbopacks config.
// Used by the toolchain manager, updater, and registry push operations.
func NewTLSConfig(srcDir string, cfg types.TLSConfig) (*tls.Config, error) {
	if cfg.Insecure {
		// #nosec G402 -- unreachable: NewTLSConfig has no callers, and config.Validate rejects tls.insecure: true (threat-model TLS-1).
		return &tls.Config{InsecureSkipVerify: true}, nil
	}

	if !cfg.HasCustomCAs() {
		return nil, nil // Use system defaults.
	}

	// Start with system CA pool.
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}

	// Add custom CAs.
	pemData, err := LoadCACerts(srcDir, cfg)
	if err != nil {
		return nil, err
	}
	if len(pemData) > 0 {
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, errors.New("failed to parse custom CA certificates")
		}
	}

	return &tls.Config{RootCAs: pool}, nil
}

// systemBundles are the usual locations of the host's CA bundle, in the order
// Go's crypto/x509 looks for them, plus macOS.
var systemBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

// WriteHostBundle writes the host's CA roots followed by the custom CAs to
// path, for tools run on the host whose CA setting replaces the default trust
// store instead of adding to it (git's http.sslCAInfo, SSL_CERT_FILE). Giving
// them only the custom CAs would make every public host untrusted, which is
// the threat-model TLS-2 mistake. It returns false, and writes nothing, when
// no custom CAs are configured.
func WriteHostBundle(path, srcDir string, cfg types.TLSConfig) (bool, error) {
	if !cfg.HasCustomCAs() {
		return false, nil
	}
	custom, err := LoadCACerts(srcDir, cfg)
	if err != nil {
		return false, err
	}
	if len(custom) == 0 {
		return false, nil
	}
	var bundle []byte
	for _, p := range systemBundles {
		data, err := os.ReadFile(p) // #nosec G304 -- fixed list above
		if err == nil && len(data) > 0 {
			bundle = append(data, '\n')
			break
		}
	}
	bundle = append(bundle, custom...)
	// #nosec G703 -- path is a fixed name in the per-build work dir, chosen by the caller, not by nimpack.yaml
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		return false, fmt.Errorf("writing CA bundle: %w", err)
	}
	return true, nil
}

// MelangeEnvVars returns environment variables that tell melange's
// build sandbox to trust the custom CAs.
func MelangeEnvVars(bundlePath string) map[string]string {
	if bundlePath == "" {
		return nil
	}
	return map[string]string{
		"SSL_CERT_FILE":       bundlePath,
		"REQUESTS_CA_BUNDLE":  bundlePath, // Python requests
		"NODE_EXTRA_CA_CERTS": bundlePath, // Node.js
		"CURL_CA_BUNDLE":      bundlePath, // curl
		"GIT_SSL_CAINFO":      bundlePath, // git
	}
}

// ImageCACertInstallStep returns a melange pipeline step that installs custom
// CAs into the image so the running app trusts them.
func ImageCACertInstallStep(bundlePath string) *types.MelangePipelineStep {
	if bundlePath == "" {
		return nil
	}
	return &types.MelangePipelineStep{
		Runs: fmt.Sprintf(`# Install custom CA certificates into the image trust locations
mkdir -p "${{targets.destdir}}/usr/local/share/ca-certificates"
cp %[1]s "${{targets.destdir}}/usr/local/share/ca-certificates/nimbopacks-custom-ca.crt"
mkdir -p "${{targets.destdir}}/etc/ssl/certs"
cp %[1]s "${{targets.destdir}}/etc/ssl/certs/nimbopacks-custom-ca.pem"
# The host-side bundle is 0600; the image copies must stay world-readable
# so a non-root workload can still trust them.
chmod 0644 "${{targets.destdir}}/usr/local/share/ca-certificates/nimbopacks-custom-ca.crt" "${{targets.destdir}}/etc/ssl/certs/nimbopacks-custom-ca.pem"
`, bundlePath),
	}
}

// resolvePath makes an operator-supplied cert path absolute, resolving a
// relative one against srcDir. Config paths go through containedPath instead.
func resolvePath(srcDir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(srcDir, path)
}

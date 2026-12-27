package tlsutil

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

// testCertPEM returns a freshly generated self-signed CA certificate in PEM form.
func testCertPEM(t *testing.T, cn string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Unix(0, 0),
		NotAfter:              time.Unix(0, 0).Add(100 * 365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func writeFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeSSHKey has the shape of an OpenSSH private key but holds no key
// material. It is the CFG-1 proof of concept: a ca_cert_paths entry pointing
// at ~/.ssh/id_rsa. It is encoded at run time rather than written as a PEM
// literal, which secret scanners (gitleaks' private-key rule) rightly flag.
var fakeSSHKey = string(pem.EncodeToMemory(&pem.Block{
	Type:  "OPENSSH PRIVATE KEY",
	Bytes: []byte("not-a-key"),
}))

func TestLoadCACertsAcceptsCertificates(t *testing.T) {
	dir := t.TempDir()
	one := testCertPEM(t, "one")
	two := testCertPEM(t, "two")
	writeFile(t, dir, "one.pem", one)
	// A bundle with comment text between blocks, as in common CA bundles.
	bundle := append(append([]byte("# Corporate root\n"), two...), []byte("# end\n")...)
	writeFile(t, dir, "bundle.pem", bundle)

	got, err := LoadCACerts(dir, types.TLSConfig{CACertPaths: []string{"one.pem", "bundle.pem"}})
	if err != nil {
		t.Fatalf("LoadCACerts: %v", err)
	}
	// Valid files pass through byte for byte, so existing images keep their digest.
	want := append(append([]byte{}, one...), bundle...)
	if !bytes.Equal(got, want) {
		t.Errorf("bundle changed:\ngot  %q\nwant %q", got, want)
	}
}

func TestLoadCACertsRejectsNonCertificates(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantErr string
	}{
		{"ssh private key", fakeSSHKey, `"OPENSSH PRIVATE KEY"`},
		{"registry credentials", `{"auths":{"ghcr.io":{"auth":"c2VjcmV0"}}}`, "no PEM certificates"},
		{"empty file", "", "no PEM certificates"},
		{"corrupt certificate", "-----BEGIN CERTIFICATE-----\nbm90IGEgY2VydA==\n-----END CERTIFICATE-----\n", "not a valid X.509"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "ca.pem", []byte(tc.content))

			got, err := LoadCACerts(dir, types.TLSConfig{CACertPaths: []string{"ca.pem"}})
			if err == nil {
				t.Fatalf("LoadCACerts accepted %s and returned %d bytes", tc.name, len(got))
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not mention %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "c2Vj") {
				t.Errorf("error echoes file content: %q", err)
			}
		})
	}
}

func TestLoadCACertsRejectsSecretAfterValidCert(t *testing.T) {
	dir := t.TempDir()
	data := append(testCertPEM(t, "ok"), []byte(fakeSSHKey)...)
	writeFile(t, dir, "ca.pem", data)

	if _, err := LoadCACerts(dir, types.TLSConfig{CACertPaths: []string{"ca.pem"}}); err == nil {
		t.Fatal("a private key following a valid certificate was accepted")
	}
}

// TestLoadCACertsRejectsTruncatedBlock covers a key block with no END line.
// pem.Decode treats it as filler text, so before the BEGIN-line count it
// passed both after the last certificate and between two certificates, and
// the key bytes were copied into the image.
func TestLoadCACertsRejectsTruncatedBlock(t *testing.T) {
	truncatedKey, _, ok := strings.Cut(fakeSSHKey, "-----END")
	if !ok {
		t.Fatal("fixture has no END line")
	}
	cases := map[string][]byte{
		"after the last cert": append(testCertPEM(t, "a"), truncatedKey...),
		"between two certs":   append(append(testCertPEM(t, "a"), truncatedKey...), testCertPEM(t, "b")...),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "ca.pem", data)
			_, err := LoadCACerts(dir, types.TLSConfig{CACertPaths: []string{"ca.pem"}})
			if err == nil || !strings.Contains(err.Error(), "truncated") {
				t.Fatalf("want a truncated-block error, got %v", err)
			}
			if strings.Contains(err.Error(), "not-a-key") {
				t.Errorf("error echoes file content: %q", err)
			}
		})
	}
}

// Text after a certificate that has no BEGIN line is allowed: CA bundles
// carry comment headers, and validateCertPEM's contract permits them.
func TestLoadCACertsAllowsTrailingText(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "ca.pem", append(testCertPEM(t, "a"), "# end of bundle\n"...))
	if _, err := LoadCACerts(dir, types.TLSConfig{CACertPaths: []string{"ca.pem"}}); err != nil {
		t.Fatalf("trailing comment rejected: %v", err)
	}
}

func TestLoadCACertsValidatesDirEntries(t *testing.T) {
	dir := t.TempDir()
	certs := filepath.Join(dir, "certs")
	if err := os.Mkdir(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, certs, "good.crt", testCertPEM(t, "good"))
	writeFile(t, certs, "notes.txt", []byte("ignored: not .pem or .crt"))

	if _, err := LoadCACerts(dir, types.TLSConfig{CADirPath: "certs"}); err != nil {
		t.Fatalf("valid dir rejected: %v", err)
	}

	writeFile(t, certs, "id_rsa.pem", []byte(fakeSSHKey))
	if _, err := LoadCACerts(dir, types.TLSConfig{CADirPath: "certs"}); err == nil {
		t.Fatal("a private key inside ca_dir_path was accepted")
	}
}

func TestImageCACertInstallStepKeepsImageCopiesReadable(t *testing.T) {
	step := ImageCACertInstallStep("/home/build/.nimbopacks-ca-bundle.pem")
	if step == nil {
		t.Fatal("no step for a non-empty bundle path")
	}
	// The host bundle is 0600 and cp keeps that mode, so without the chmod a
	// non-root workload could not read its own trust store.
	if !strings.Contains(step.Runs, "chmod 0644") {
		t.Errorf("install step does not make the image copies world-readable:\n%s", step.Runs)
	}
}

// TestLoadCACertsContainsConfigPaths is the CFG-1 mitigation 1 regression
// test: nimpack.yaml paths that leave the project are refused before the
// file is read, whether by "..", an absolute path, or a symlink.
func TestLoadCACertsContainsConfigPaths(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, outside, "ca.pem", testCertPEM(t, "outside"))
	outsideCA := filepath.Join(outside, "ca.pem")

	src := t.TempDir()
	writeFile(t, src, "inside.pem", testCertPEM(t, "inside"))
	if err := os.Symlink(outsideCA, filepath.Join(src, "link.pem")); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(src, outsideCA)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		tls     types.TLSConfig
		wantErr string
	}{
		{"relative inside", types.TLSConfig{CACertPaths: []string{"inside.pem"}}, ""},
		{"absolute inside", types.TLSConfig{CACertPaths: []string{filepath.Join(src, "inside.pem")}}, ""},
		{"dot-dot escape", types.TLSConfig{CACertPaths: []string{rel}}, "outside the project"},
		{"absolute outside", types.TLSConfig{CACertPaths: []string{outsideCA}}, "outside the project"},
		{"symlink out", types.TLSConfig{CACertPaths: []string{"link.pem"}}, "outside the project"},
		{"dir outside", types.TLSConfig{CADirPath: outside}, "outside the project"},
		{"missing file", types.TLSConfig{CACertPaths: []string{"nope.pem"}}, "no such file"},
		// --ca-cert is the operator's own choice and may be anywhere.
		{"operator path outside", types.TLSConfig{OperatorCACertPaths: []string{outsideCA}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, loadErr := LoadCACerts(src, tc.tls)
			checkErr := CheckCAPaths(src, tc.tls)
			for fn, err := range map[string]error{"LoadCACerts": loadErr, "CheckCAPaths": checkErr} {
				if tc.wantErr == "" {
					if err != nil {
						t.Errorf("%s: %v", fn, err)
					}
					continue
				}
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("%s: want error containing %q, got %v", fn, tc.wantErr, err)
				}
			}
		})
	}
}

// TestLoadCACertsContainsDirEntries checks that a symlink inside ca_dir_path
// cannot point back out of the project.
func TestLoadCACertsContainsDirEntries(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, outside, "ca.pem", testCertPEM(t, "outside"))

	src := t.TempDir()
	certs := filepath.Join(src, "certs")
	if err := os.Mkdir(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, certs, "good.pem", testCertPEM(t, "good"))
	if err := os.Symlink(filepath.Join(outside, "ca.pem"), filepath.Join(certs, "escape.pem")); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadCACerts(src, types.TLSConfig{CADirPath: "certs"}); err == nil || !strings.Contains(err.Error(), "outside the project") {
		t.Fatalf("a symlink out of ca_dir_path was followed: %v", err)
	}
}

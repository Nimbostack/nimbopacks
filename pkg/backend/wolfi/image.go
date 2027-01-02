package wolfi

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

// maxIndexBytes caps index.json; a two-arch index is under 1 KiB.
const maxIndexBytes = 1 << 20

// tarballDigest returns the digest of the image in an apko tarball: the sha256
// of its OCI index.json, which is what a registry reports for the tag.
func tarballDigest(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- the tarball this package just built
	if err != nil {
		return "", err
	}
	defer f.Close()
	for tr := tar.NewReader(f); ; {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("%s has no index.json", path)
		}
		if err != nil {
			return "", err
		}
		if hdr.Name != "index.json" {
			continue
		}
		if hdr.Size > maxIndexBytes {
			return "", fmt.Errorf("index.json in %s is %d bytes", path, hdr.Size)
		}
		h := sha256.New()
		if _, err := io.CopyN(h, tr, hdr.Size); err != nil {
			return "", err
		}
		return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
	}
}

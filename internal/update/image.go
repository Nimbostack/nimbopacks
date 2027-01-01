package update

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

// maxImageJSON caps manifest.json and each image config, which are a few KiB.
const maxImageJSON = 1 << 20

const imageManifest = "manifest.json"

// imageEntry is one image in a tarball's manifest.json.
type imageEntry struct {
	Config   string   `json:"Config"`   //nolint:tagliatelle // docker-archive format
	RepoTags []string `json:"RepoTags"` //nolint:tagliatelle // docker-archive format
	Layers   []string `json:"Layers"`   //nolint:tagliatelle // docker-archive format
}

// splitImage returns one scan input for each architecture in an image tarball.
// grype refuses a tarball that holds several, so each is copied to a tarball
// of its own in tmpDir (ADR-0007). A single image is scanned where it is.
//
// Files go from tar to tar and are never unpacked: no name in the archive is
// used as a path on this machine.
func splitImage(path, tmpDir string) ([]ScanInput, error) {
	entries, err := readManifest(path)
	if err != nil {
		return nil, err
	}
	inputs := make([]ScanInput, 0, len(entries))
	for i, e := range entries {
		arch, err := imageArch(path, e.Config)
		if err != nil {
			return nil, err
		}
		in := ScanInput{Type: ScanDockerArchive, Path: path, Arch: arch}
		if len(entries) > 1 {
			in.Path = filepath.Join(tmpDir, fmt.Sprintf("image-%d.tar", i))
			if err := copyImage(path, in.Path, e); err != nil {
				return nil, err
			}
		}
		inputs = append(inputs, in)
	}
	return inputs, nil
}

func readManifest(path string) ([]imageEntry, error) {
	data, err := readImageJSON(path, imageManifest)
	if err != nil {
		return nil, err
	}
	var entries []imageEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", imageManifest, err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%s lists no image", imageManifest)
	}
	return entries, nil
}

// imageArch reads the architecture from an image config, as its APK name.
func imageArch(path, config string) (string, error) {
	data, err := readImageJSON(path, config)
	if err != nil {
		return "", err
	}
	var c struct {
		Architecture string `json:"architecture"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return "", fmt.Errorf("parsing image config: %w", err)
	}
	switch c.Architecture {
	case "":
		return "", errors.New("the image config names no architecture")
	case "amd64":
		return types.ArchX86_64, nil
	case "arm64":
		return types.ArchAarch64, nil
	}
	return c.Architecture, nil
}

// copyImage writes a tarball with just the image e.
func copyImage(src, dst string, e imageEntry) (err error) {
	manifest, err := json.Marshal([]imageEntry{e})
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- a name made by splitImage in its own temp dir
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	tw := tar.NewWriter(out)

	missing := map[string]bool{e.Config: true}
	for _, l := range e.Layers {
		missing[l] = true
	}
	err = eachFile(src, func(name string, size int64, r io.Reader) error {
		if !missing[name] {
			return nil
		}
		delete(missing, name)
		return addFile(tw, name, size, r)
	})
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("%q is listed in %s but is not in the image", slices.Sorted(maps.Keys(missing)), imageManifest)
	}
	if err := addFile(tw, imageManifest, int64(len(manifest)), bytes.NewReader(manifest)); err != nil {
		return err
	}
	return tw.Close()
}

func addFile(tw *tar.Writer, name string, size int64, r io.Reader) error {
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: size, Mode: 0o600}); err != nil {
		return err
	}
	_, err := io.CopyN(tw, r, size)
	return err
}

// readImageJSON returns the content of one small file in the tarball.
func readImageJSON(path, name string) ([]byte, error) {
	var data []byte
	err := eachFile(path, func(n string, size int64, r io.Reader) error {
		if n != name {
			return nil
		}
		if size > maxImageJSON {
			return fmt.Errorf("%q is %d bytes; the limit is %d", name, size, maxImageJSON)
		}
		var err error
		if data, err = io.ReadAll(r); err != nil {
			return err
		}
		return errStop
	})
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, fmt.Errorf("no %q in the image; it must be a tarball written by `nimbopacks build`", name)
	}
	return data, nil
}

var errStop = errors.New("stop")

// eachFile calls fn for every regular file in a tarball until it returns an
// error. errStop ends the walk without one.
func eachFile(path string, fn func(name string, size int64, r io.Reader) error) error {
	f, err := os.Open(path) // #nosec G304 -- the image just built, or the operator's own --image
	if err != nil {
		return err
	}
	defer f.Close()
	for tr := tar.NewReader(f); ; {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if err := fn(hdr.Name, hdr.Size, tr); err != nil {
			if errors.Is(err, errStop) {
				return nil
			}
			return err
		}
	}
}

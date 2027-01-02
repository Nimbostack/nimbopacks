package push

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// maxJSON caps index.json, manifest.json and each image manifest, which are a
// few KiB.
const maxJSON = 1 << 20

// archive is an image tarball written by apko: an OCI index.json, the image
// manifests and blobs it names, and a docker-format manifest.json.
type archive struct {
	f     *os.File
	files map[string]*io.SectionReader
	used  map[string]bool // the files opened so far

	index     []byte
	indexType types.MediaType
	images    []image
}

type image struct {
	digest    v1.Hash
	manifest  []byte
	mediaType types.MediaType
	blobs     []*blob
}

// openArchive reads an image tarball and checks it completely, so that a
// damaged or altered one is refused before anything is pushed.
func openArchive(path string) (_ *archive, err error) {
	f, err := os.Open(path) // #nosec G304 -- the image just built, or the operator's own --image
	if err != nil {
		return nil, err
	}
	a := &archive{f: f, files: map[string]*io.SectionReader{}, used: map[string]bool{}}
	defer func() {
		if err != nil {
			err = errors.Join(fmt.Errorf("%s: %w", path, err), f.Close())
		}
	}()

	for tr := tar.NewReader(f); ; {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("not an image archive: %w", err)
		}
		// apko writes only plain files. Everything else is refused, because tar
		// readers disagree on it: a sparse file, for one, is stored differently
		// from what a scanner reads, and the stored bytes are what is pushed.
		if hdr.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("%q is not a regular file", hdr.Name)
		}
		if len(hdr.PAXRecords) > 0 {
			return nil, fmt.Errorf("%q has an extended tar header", hdr.Name)
		}
		// A scanner could read the first of two files and a push the second.
		if a.files[hdr.Name] != nil {
			return nil, fmt.Errorf("it holds %q twice", hdr.Name)
		}
		offset, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		a.files[hdr.Name] = io.NewSectionReader(f, offset, hdr.Size)
	}
	if err := a.readIndex(); err != nil {
		return nil, err
	}
	if err := a.checkScanned(); err != nil {
		return nil, err
	}
	// A file that nothing names could still be read by a scanner, such as a
	// second manifest under "./manifest.json".
	for name := range a.files {
		if !a.used[name] {
			return nil, fmt.Errorf("it holds %q, which is not part of the image", name)
		}
	}
	return a, nil
}

func (a *archive) close() error { return a.f.Close() }

func (a *archive) readIndex() error {
	var err error
	if a.index, err = a.readJSON("index.json"); err != nil {
		return err
	}
	var index v1.IndexManifest
	if err := json.Unmarshal(a.index, &index); err != nil {
		return fmt.Errorf("parsing index.json: %w", err)
	}
	if !index.MediaType.IsIndex() {
		return fmt.Errorf("index.json has media type %q, which is not an image index", index.MediaType)
	}
	if len(index.Manifests) == 0 {
		return errors.New("index.json lists no image")
	}
	a.indexType = index.MediaType

	for _, desc := range index.Manifests {
		if !desc.MediaType.IsImage() {
			return fmt.Errorf("index.json lists %s with media type %q, which is not an image", desc.Digest, desc.MediaType)
		}
		raw, err := a.readJSON(desc.Digest.String())
		if err != nil {
			return err
		}
		if got := sum(raw); got != desc.Digest {
			return fmt.Errorf("the image manifest %s has digest %s", desc.Digest, got)
		}
		if desc.Size != int64(len(raw)) {
			return fmt.Errorf("the image manifest %s is %d bytes, but index.json says %d", desc.Digest, len(raw), desc.Size)
		}
		var manifest v1.Manifest
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return fmt.Errorf("parsing the image manifest %s: %w", desc.Digest, err)
		}
		img := image{digest: desc.Digest, manifest: raw, mediaType: desc.MediaType}
		config, err := a.blob(manifest.Config.Digest.String(), manifest.Config)
		if err != nil {
			return err
		}
		img.blobs = append(img.blobs, config)
		for _, l := range manifest.Layers {
			layer, err := a.blob(l.Digest.Hex+".tar.gz", l)
			if err != nil {
				return err
			}
			img.blobs = append(img.blobs, layer)
		}
		a.images = append(a.images, img)
	}
	return nil
}

// checkScanned makes sure manifest.json describes the same images as
// index.json. The CVE scan reads the first and a push sends the second, so an
// archive where they differ could be scanned as one image and pushed as another.
func (a *archive) checkScanned() error {
	raw, err := a.readJSON("manifest.json")
	if err != nil {
		return err
	}
	var scanned []struct {
		Config string   `json:"Config"` //nolint:tagliatelle // docker-archive format
		Layers []string `json:"Layers"` //nolint:tagliatelle // docker-archive format
	}
	if err := json.Unmarshal(raw, &scanned); err != nil {
		return fmt.Errorf("parsing manifest.json: %w", err)
	}
	var want, got []string
	for _, s := range scanned {
		got = append(got, strings.Join(append([]string{s.Config}, s.Layers...), " "))
	}
	for _, img := range a.images {
		names := make([]string, 0, len(img.blobs))
		for _, b := range img.blobs {
			names = append(names, b.name)
		}
		want = append(want, strings.Join(names, " "))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) {
		return errors.New("manifest.json and index.json describe different images, so the image that was scanned is not the one that would be pushed")
	}
	return nil
}

func (a *archive) readJSON(name string) ([]byte, error) {
	r, err := a.open(name)
	if err != nil {
		return nil, err
	}
	if r.Size() > maxJSON {
		return nil, fmt.Errorf("%q is %d bytes; the limit is %d", name, r.Size(), maxJSON)
	}
	return io.ReadAll(r)
}

// open returns a reader of its own for one file, so reads can overlap.
func (a *archive) open(name string) (*io.SectionReader, error) {
	s := a.files[name]
	if s == nil {
		return nil, fmt.Errorf("it has no %q; it must be a tarball written by `nimbopacks build`", name)
	}
	a.used[name] = true
	return io.NewSectionReader(s, 0, s.Size()), nil
}

// blob returns the config or layer stored under name after checking it.
func (a *archive) blob(name string, desc v1.Descriptor) (*blob, error) {
	r, err := a.open(name)
	if err != nil {
		return nil, err
	}
	if r.Size() != desc.Size {
		return nil, fmt.Errorf("%q is %d bytes, but the image says %d", name, r.Size(), desc.Size)
	}
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return nil, fmt.Errorf("reading %q: %w", name, err)
	}
	if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != desc.Digest.String() {
		return nil, fmt.Errorf("%q has digest %s, but the image names %s", name, got, desc.Digest)
	}
	return &blob{archive: a, name: name, desc: desc}, nil
}

func sum(data []byte) v1.Hash {
	h := sha256.Sum256(data)
	return v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(h[:])}
}

// blob is a config or layer in an archive. It implements v1.Layer, of which a
// push uses only the compressed half.
type blob struct {
	archive *archive
	name    string
	desc    v1.Descriptor
}

var errNotStored = errors.New("the archive holds only the compressed blob")

func (b *blob) Digest() (v1.Hash, error)             { return b.desc.Digest, nil }
func (b *blob) DiffID() (v1.Hash, error)             { return v1.Hash{}, errNotStored }
func (b *blob) Uncompressed() (io.ReadCloser, error) { return nil, errNotStored }
func (b *blob) Size() (int64, error)                 { return b.desc.Size, nil }
func (b *blob) MediaType() (types.MediaType, error)  { return b.desc.MediaType, nil }

func (b *blob) Compressed() (io.ReadCloser, error) {
	r, err := b.archive.open(b.name)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(r), nil
}

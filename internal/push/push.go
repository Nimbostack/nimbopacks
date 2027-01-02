// Package push sends an image archive to a registry exactly as it was built.
//
// Nothing is assembled again: the manifests and blobs in the archive are the
// bytes that are uploaded, so the pushed digest is the digest of the archive
// that was scanned (ADR-0008).
package push

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/authn/github"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Archive pushes the image in the tarball at path to tag and returns its
// digest. Credentials come from `docker login`, and for ghcr.io also from
// GITHUB_TOKEN. tlsConfig may be nil.
//
// The tag moves last, after every blob and manifest it needs is stored, so a
// push that fails leaves the tag where it was.
func Archive(ctx context.Context, path, tag string, tlsConfig *tls.Config) (_ string, err error) {
	dst, err := name.NewTag(tag)
	if err != nil {
		return "", fmt.Errorf("invalid tag: %w", err)
	}
	a, err := openArchive(path)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, a.close()) }()

	opts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithAuthFromKeychain(authn.NewMultiKeychain(authn.DefaultKeychain, github.Keychain)),
	}
	if tlsConfig != nil {
		transport := remote.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = tlsConfig
		opts = append(opts, remote.WithTransport(transport))
	}
	pusher, err := remote.NewPusher(opts...)
	if err != nil {
		return "", err
	}

	for _, img := range a.images {
		for _, b := range img.blobs {
			if err := pusher.Upload(ctx, dst.Context(), b); err != nil {
				return "", fmt.Errorf("pushing %s: %w", b.desc.Digest, err)
			}
		}
		ref := dst.Context().Digest(img.digest.String())
		if err := pusher.Push(ctx, ref, manifest{img.manifest, img.mediaType}); err != nil {
			return "", fmt.Errorf("pushing the image manifest %s: %w", img.digest, err)
		}
	}
	if err := pusher.Push(ctx, dst, manifest{a.index, a.indexType}); err != nil {
		return "", fmt.Errorf("pushing %s: %w", dst, err)
	}
	return sum(a.index).String(), nil
}

// manifest is sent as it is in the archive, never parsed and written again.
type manifest struct {
	raw       []byte
	mediaType types.MediaType
}

func (m manifest) RawManifest() ([]byte, error)        { return m.raw, nil }
func (m manifest) MediaType() (types.MediaType, error) { return m.mediaType, nil }

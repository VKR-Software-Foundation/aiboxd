// Package registry pulls an OCI image's config and layers from a registry.
package registry

import (
	"context"
	"fmt"
	"io"

	"aiboxd/internal/shared/image"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// LayerBlob is one layer, in manifest order, with its uncompressed tar bytes
// available lazily. Reading is deferred so a very large layer is read only when
// it is about to be applied, and Read reports its own failure rather than
// returning a truncated stream that Apply would misread as a short layer.
type LayerBlob struct {
	// Index is the layer's position in the manifest.
	Index int
	// Read returns the layer's uncompressed tar bytes.
	Read func() ([]byte, error)
}

// Puller fetches an image's config blob and its layer blobs in manifest order.
// It exists so the pipeline can be exercised without a registry: the production
// implementation is Source (below), and tests supply a local fixture.
type Puller interface {
	Pull(ctx context.Context, ref image.ImageRef) (image.ImageConfig, []LayerBlob, error)
}

// Source pulls from an OCI registry over HTTP.
//
// go-containerregistry is used for exactly the things that are dangerous to
// hand-roll: registry token exchange and auth, manifest-list selection for this
// platform, and digest verification of every blob it returns. Importing it does
// not start anything: it is a client library.
type Source struct {
	// keychain and options default to the ambient docker config and HTTPS.
	keychain authn.Keychain
	opts     []remote.Option
}

// NewSource returns the production registry source.
func NewSource() *Source {
	return &Source{keychain: authn.DefaultKeychain}
}

// Pull resolves ref, selects the manifest for this platform, reads the image
// config blob and returns the layers in manifest order.
//
// The order is the manifest's order (demo/cmd/ingest/main.go:260 iterates
// rc.Layers() as returned); it is never sorted.
func (s *Source) Pull(ctx context.Context, ref image.ImageRef) (image.ImageConfig, []LayerBlob, error) {
	tag, err := NewTag(ref)
	if err != nil {
		return image.ImageConfig{}, nil, fmt.Errorf("parse reference: %w", err)
	}

	opts := append([]remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(s.keychain)}, s.opts...)

	img, err := remote.Image(tag, opts...)
	if err != nil {
		return image.ImageConfig{}, nil, fmt.Errorf("pull image: %w", err)
	}

	cfg, err := s.imageConfig(img)
	if err != nil {
		return image.ImageConfig{}, nil, err
	}

	layers, err := img.Layers()
	if err != nil {
		return image.ImageConfig{}, nil, fmt.Errorf("layers: %w", err)
	}
	blobs := make([]LayerBlob, len(layers))
	for i, l := range layers {
		layer := l
		blobs[i] = LayerBlob{
			Index: i,
			Read: func() ([]byte, error) {
				rc, err := layer.Uncompressed()
				if err != nil {
					return nil, fmt.Errorf("uncompress: %w", err)
				}
				defer rc.Close()
				b, err := io.ReadAll(rc)
				if err != nil {
					return nil, fmt.Errorf("read: %w", err)
				}
				return b, nil
			},
		}
	}
	return cfg, blobs, nil
}

// NewTag resolves ref into the name.Reference Pull hands to remote.Image and is
// split out of Pull so the resolution is assertable without a network round
// trip.
//
// It returns name.Reference rather than name.Tag because name.NewTag cannot be
// given a digest: "@" is not a repository character, so "alpine@sha256:..." is
// rejected outright (pkg/name/tag.go:107, pkg/name/repository.go:26). A digest
// ref must go through name.NewDigest, which parses the repository part with
// NewTag itself (pkg/name/digest.go:116). image.ParseImageRef guarantees at
// most one of tag and digest is set (ErrImageRefTagAndDigest).
//
// No name.WithDefaultRegistry option is passed, deliberately. name.NewTag only
// adds Docker Hub's implicit "library/" namespace when the effective registry is
// exactly name.DefaultRegistry == "index.docker.io"
// (pkg/name/repository.go:42-44, pkg/name/options.go:20). Overriding the default
// to "registry-1.docker.io" — the API host, not the name host — makes
// hasImplicitNamespace false, so "alpine:3.20" would resolve to repository
// "alpine" and the pull would request /v2/alpine/manifests/3.20, which does not
// exist; Docker Hub answers 401 for unknown repositories, which reads like an
// auth failure. With the default left alone the same ref resolves to
// index.docker.io/library/alpine:3.20.
//
// An explicitly given "docker.io" host is rewritten to "index.docker.io" by
// NewRegistry before the namespace check (pkg/name/registry.go:134-138), so
// "docker.io/alpine:3.20" resolves the same way as "alpine:3.20".
func NewTag(ref image.ImageRef) (name.Reference, error) {
	if ref.HasDigest() {
		return name.NewDigest(ref.String())
	}
	return name.NewTag(ref.String())
}

// imageConfig decodes the config blob. The field names are the OCI image
// config's Config object (image-spec config.md), matching image.ImageConfig.
func (s *Source) imageConfig(img v1.Image) (image.ImageConfig, error) {
	cf, err := img.ConfigFile()
	if err != nil {
		return image.ImageConfig{}, fmt.Errorf("config file: %w", err)
	}
	if cf == nil {
		return image.ImageConfig{}, nil
	}
	c := cf.Config
	return image.ImageConfig{
		Entrypoint: append([]string(nil), c.Entrypoint...),
		Cmd:        append([]string(nil), c.Cmd...),
		Env:        append([]string(nil), c.Env...),
		User:       c.User,
		WorkingDir: c.WorkingDir,
		StopSignal: c.StopSignal,
		Labels:     c.Labels,
	}, nil
}

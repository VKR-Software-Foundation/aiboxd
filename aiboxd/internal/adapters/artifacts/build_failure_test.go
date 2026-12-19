package artifacts

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/domain"
)

// layerFailures is a fixtureSource wrapper that fails one layer index, so a
// build can be stopped halfway with the layers before it already applied.
//
// It is the mutation seam for TestAFailedBuildLeavesNoTreeBehind: an
// implementation that applies layers straight into the final tree leaves those
// earlier layers there, and the next build adopts them.
type layerFailures struct {
	inner *fixtureSource
	fail  int
}

func (l *layerFailures) pull(ctx context.Context, ref domain.ImageRef) (domain.ImageConfig, []layerBlob, error) {
	cfg, blobs, err := l.inner.pull(ctx, ref)
	if err != nil {
		return cfg, nil, err
	}
	out := make([]layerBlob, len(blobs))
	for i, b := range blobs {
		i, b := i, b
		out[i] = layerBlob{index: b.index, read: func() ([]byte, error) {
			if i == l.fail {
				return nil, fmt.Errorf("injected layer %d failure", i)
			}
			return b.read()
		}}
	}
	return cfg, out, nil
}

// failLayer makes every later build of this store fail layer index. It must be
// installed through store.source; the store reads that field once per build.
func (s *Store) failLayer(src *fixtureSource, index int) error {
	if s == nil || src == nil {
		return errors.New("failLayer: nil store or source")
	}
	s.source = &layerFailures{inner: src, fail: index}
	return nil
}

// clearFailLayer documents that the source was already replaced: installing a
// plain fixture source through store.source is what removes the failure.
func (s *Store) clearFailLayer() {}

package registry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/team-loco/loco/builder/internal/diskcopy"
	"golang.org/x/sync/errgroup"
)

const (
	restoreWorkers = 4
	blobPerm       = 0o644
	blobsPerm      = 0o755
)

// layerless is an image whose layers the layout already holds.
type layerless struct{ v1.Image }

func (layerless) Layers() ([]v1.Layer, error) { return nil, nil }

// restoreLayers downloads the image's layers into the blobs of the layout at dir.
func restoreLayers(img v1.Image, dir string) error {
	layers, err := img.Layers()
	if err != nil {
		return fmt.Errorf("read cache layers: %w", err)
	}
	var group errgroup.Group
	group.SetLimit(restoreWorkers)
	seen := map[v1.Hash]bool{}
	for _, layer := range layers {
		digest, err := layer.Digest()
		if err != nil {
			return errors.Join(fmt.Errorf("read layer digest: %w", err), group.Wait())
		}
		if seen[digest] {
			continue
		}
		seen[digest] = true
		group.Go(func() error {
			if err := restoreLayer(layer, filepath.Join(dir, "blobs", digest.Algorithm, digest.Hex)); err != nil {
				return fmt.Errorf("restore layer %s: %w", digest, err)
			}
			return nil
		})
	}
	return group.Wait()
}

func restoreLayer(layer v1.Layer, file string) error {
	if err := os.MkdirAll(filepath.Dir(file), blobsPerm); err != nil {
		return err
	}
	body, err := layer.Compressed()
	if err != nil {
		return err
	}
	defer body.Close()
	out, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, blobPerm)
	if err != nil {
		return err
	}
	_, err = diskcopy.Copy(out, body)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

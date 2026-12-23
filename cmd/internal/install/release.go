package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"golang.org/x/mod/semver"

	"github.com/team-loco/loco/cmd/internal/update"
	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	releaseManifest = "release.json"
	releaseTimeout  = 30 * time.Second
)

// Release is a published Loco version: release.json's digest-pinned charts, CRDs and images.
type Release struct {
	Version   string            `json:"version"`
	Commit    string            `json:"coreCommit"`
	Artifacts map[string]string `json:"artifacts"`
	Images    map[string]string `json:"images"`
}

// LoadRelease reads release.json from file or, when file is empty, from the GitHub release of version.
func LoadRelease(ctx context.Context, version, file string) (Release, error) {
	return loadRelease(ctx, update.ReleasesURL, version, file)
}

func loadRelease(ctx context.Context, releasesURL, version, file string) (Release, error) {
	var data []byte
	var err error
	if file != "" {
		data, err = os.ReadFile(file)
	} else {
		data, err = publishedRelease(ctx, releasesURL, version)
	}
	if err != nil {
		return Release{}, err
	}
	var release Release
	if err = json.Unmarshal(data, &release); err != nil {
		return Release{}, fmt.Errorf("read release.json: %w", err)
	}
	if release.Version == "" {
		return Release{}, errors.New("release.json has no version")
	}
	if file == "" && release.Version != strings.TrimPrefix(version, "v") {
		return Release{}, fmt.Errorf("the release.json of %s is for version %s", version, release.Version)
	}
	if err = platformrelease.ValidateImages(release.Images); err != nil {
		return Release{}, fmt.Errorf("release.json: %w", err)
	}
	artifacts := platformrelease.CRDs
	for _, chart := range platformrelease.Charts {
		artifacts = append(slices.Clip(artifacts), chart.Artifact)
	}
	for _, artifact := range artifacts {
		if _, err = name.NewDigest(release.Artifacts[artifact]); err != nil {
			return Release{}, fmt.Errorf("release.json: artifact %s has no digest-pinned reference", artifact)
		}
	}
	return release, nil
}

func publishedRelease(ctx context.Context, releasesURL, version string) ([]byte, error) {
	if !semver.IsValid(version) || semver.Prerelease(version) != "" {
		return nil, fmt.Errorf("locoadm %s is not a published release; pass --release", version)
	}
	data, err := update.New("locoadm", releasesURL, releaseTimeout).Asset(ctx, version, releaseManifest)
	if errors.Is(err, update.ErrNotPublished) {
		return nil, fmt.Errorf("the Loco release %s has no release.json; pass --release: %w", version, err)
	}
	return data, err
}

// pullLayer downloads the only layer of a public artifact and verifies its digest. The registry client uses
// plain HTTP only for hosts on this machine or a private network.
func pullLayer(ctx context.Context, reference string) ([]byte, error) {
	data, err := func() ([]byte, error) {
		ref, err := name.ParseReference(reference)
		if err != nil {
			return nil, err
		}
		image, err := remote.Image(ref, remote.WithContext(ctx))
		if err != nil {
			return nil, err
		}
		layers, err := image.Layers()
		if err != nil {
			return nil, err
		}
		if len(layers) != 1 {
			return nil, fmt.Errorf("it has %d layers, want 1", len(layers))
		}
		reader, err := layers[0].Compressed()
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		return io.ReadAll(reader)
	}()
	if err != nil {
		return nil, fmt.Errorf("pull %s: %w", reference, err)
	}
	return data, nil
}

// archiveFiles returns the regular files of a gzipped tar archive by path.
func archiveFiles(data []byte) (map[string][]byte, error) {
	compressed, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	reader := tar.NewReader(compressed)
	files := map[string][]byte{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		if files[header.Name], err = io.ReadAll(reader); err != nil {
			return nil, err
		}
	}
}

package imageresolver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/team-loco/loco/internal/contextcause"
	"github.com/team-loco/loco/internal/workloadplatform"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"

	"github.com/team-loco/loco/api/pkg/exposedport"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/tracespan"
)

const (
	resolveSpan   = "image.resolve"
	imageNameAttr = "container.image.name"
	imageRefAttr  = "loco.image.reference"
)

var ErrPlatformUnsupported = errors.New("image has no requested platform variant")

type Result struct {
	Digest     string
	Entrypoint []string
	Cmd        []string
	// Port is the lowest TCP port the image exposes, or 0.
	Port int32
	// Volumes are the folders a variant of the image declares with VOLUME, in order.
	Volumes []string
}

type Resolver struct {
	platform  workloadplatform.Platform
	timeout   time.Duration
	maxBytes  int64
	transport http.RoundTripper
}

func New(timeout time.Duration, maxBytes int64, platform workloadplatform.Platform) *Resolver {
	transport := otelhttp.NewTransport(remote.DefaultTransport)
	return &Resolver{platform: platform, timeout: timeout, transport: transport, maxBytes: maxBytes}
}

// Resolve wraps one image's registry calls in a span, so a plan's lookups read as one step per image.
func (r *Resolver) Resolve(ctx context.Context, ref name.Reference) (Result, error) {
	ctx, span := tracing.Start(ctx, resolveSpan,
		attribute.String(imageNameAttr, ref.Context().Name()),
		attribute.String(imageRefAttr, ref.String()),
	)
	result, err := r.resolve(ctx, ref)
	tracespan.End(span, err)
	return result, err
}

func (r *Resolver) resolve(ctx context.Context, ref name.Reference) (Result, error) {
	ctx, cancel := contextcause.WithTimeout(ctx, r.timeout, "image resolution")
	defer cancel()

	auth := remote.WithAuth(authn.Anonymous)
	withCtx := remote.WithContext(ctx)
	withTransport := remote.WithTransport(r.transport)
	desc, err := remote.Get(ref, auth, withCtx, withTransport)
	if err != nil {
		return Result{}, fmt.Errorf("fetch manifest for %s: %w", ref, err)
	}

	var config v1.Config
	switch {
	case desc.MediaType.IsIndex():
		index, indexErr := desc.ImageIndex()
		if indexErr != nil {
			return Result{}, fmt.Errorf("read image index: %w", indexErr)
		}
		config, err = checkIndex(index, r.maxBytes, r.platform)
	case desc.MediaType.IsImage():
		img, imageErr := desc.Image()
		if imageErr != nil {
			return Result{}, fmt.Errorf("read image: %w", imageErr)
		}
		config, err = checkImage(img, r.maxBytes, r.platform)
	default:
		return Result{}, fmt.Errorf("unsupported manifest media type %s", desc.MediaType)
	}
	if err != nil {
		return Result{}, err
	}
	return Result{
		Digest:     desc.Digest.String(),
		Entrypoint: config.Entrypoint,
		Cmd:        config.Cmd,
		Port:       exposedport.FromImage(config.ExposedPorts),
		Volumes:    slices.Sorted(maps.Keys(config.Volumes)),
	}, nil
}

// SizeLimitError contains only byte counts, safe to expose to API callers.
type SizeLimitError struct{ Size, Limit int64 }

func (e *SizeLimitError) Error() string {
	return fmt.Sprintf("image size %d bytes exceeds limit %d bytes", e.Size, e.Limit)
}

func checkSize(img v1.Image, limit int64) error {
	manifest, err := img.Manifest()
	if err != nil {
		return fmt.Errorf("read image manifest: %w", err)
	}
	sizes := make(map[v1.Hash]int64)
	var total int64
	for _, blob := range slices.Concat([]v1.Descriptor{manifest.Config}, manifest.Layers) {
		// A compressed layer or image config cannot be an empty blob. This also
		// rejects omitted and null size fields, which decode as zero.
		if blob.Size <= 0 {
			return fmt.Errorf("invalid size %d for blob %s", blob.Size, blob.Digest)
		}
		if size, ok := sizes[blob.Digest]; ok {
			if size != blob.Size {
				return fmt.Errorf("conflicting sizes for blob %s", blob.Digest)
			}
			continue
		}
		sizes[blob.Digest] = blob.Size
		if blob.Size > math.MaxInt64-total {
			return errors.New("image size overflow")
		}
		total += blob.Size
	}
	if total > limit {
		return &SizeLimitError{Size: total, Limit: limit}
	}
	return nil
}

// Check every eligible variant and keep only the command and port defaults they share, and every folder
// one of them declares with VOLUME.
func checkIndex(index v1.ImageIndex, limit int64, platform workloadplatform.Platform) (v1.Config, error) {
	manifest, err := index.IndexManifest()
	if err != nil {
		return v1.Config{}, fmt.Errorf("read index manifest: %w", err)
	}
	found := false
	var shared v1.Config
	for _, m := range manifest.Manifests {
		if m.Platform != nil && (m.Platform.OS != "linux" || m.Platform.Architecture != platform.Architecture()) {
			continue
		}
		var config v1.Config
		switch {
		case m.MediaType.IsIndex():
			child, childErr := index.ImageIndex(m.Digest)
			if childErr != nil {
				return v1.Config{}, fmt.Errorf("read child index: %w", childErr)
			}
			config, err = checkIndex(child, limit, platform)
		case m.MediaType.IsImage():
			img, imageErr := index.Image(m.Digest)
			if imageErr != nil {
				return v1.Config{}, fmt.Errorf("read child image: %w", imageErr)
			}
			config, err = checkImage(img, limit, platform)
		default:
			return v1.Config{}, fmt.Errorf("unsupported manifest media type %s", m.MediaType)
		}
		if err != nil {
			return v1.Config{}, err
		}
		if !found {
			shared = config
		} else {
			if !slices.Equal(shared.Entrypoint, config.Entrypoint) {
				shared.Entrypoint = nil
			}
			if !slices.Equal(shared.Cmd, config.Cmd) {
				shared.Cmd = nil
			}
			if !maps.Equal(shared.ExposedPorts, config.ExposedPorts) {
				shared.ExposedPorts = nil
			}
			volumes := maps.Clone(config.Volumes)
			if volumes == nil {
				volumes = map[string]struct{}{}
			}
			maps.Copy(volumes, shared.Volumes)
			shared.Volumes = volumes
		}
		found = true
	}
	if !found {
		return v1.Config{}, fmt.Errorf("%w: %s", ErrPlatformUnsupported, platform)
	}
	return shared, nil
}

func checkImage(img v1.Image, limit int64, platform workloadplatform.Platform) (v1.Config, error) {
	if err := checkSize(img, limit); err != nil {
		return v1.Config{}, err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return v1.Config{}, fmt.Errorf("read image config: %w", err)
	}
	if cfg.OS == "linux" && cfg.Architecture == platform.Architecture() {
		return cfg.Config, nil
	}
	return v1.Config{}, fmt.Errorf("%w: %s", ErrPlatformUnsupported, platform)
}

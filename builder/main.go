package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/team-loco/loco/builder/internal/extract"
	"github.com/team-loco/loco/builder/internal/isolation"
	"github.com/team-loco/loco/builder/internal/ocilayout"
	"github.com/team-loco/loco/builder/internal/registry"
	"github.com/team-loco/loco/internal/buildinfo"
	"github.com/team-loco/loco/internal/workloadplatform"
)

const (
	terminationLogPerm = 0o600
	isolationTimeout   = 30 * time.Second
	// Kubernetes divides 12 KiB among all containers of a pod; this leaves room for six.
	maxTerminationMessage = 2048
)

// result is the termination message the controller parses; keep it in sync with
// buildResult in controller/internal/builds/reconciler.go.
type result struct {
	ImageDigest string `json:"imageDigest"`
	CacheDigest string `json:"cacheDigest,omitempty"`
	// Cmd is the CMD of the pushed image.
	Cmd []string `json:"cmd,omitempty"`
	// Volumes are the folders the image declares with VOLUME, null when they do not fit the message.
	Volumes []string `json:"volumes"`
}

var version string

func main() {
	handler := slog.NewTextHandler(os.Stderr, nil)
	logger := slog.New(handler)
	slog.SetDefault(logger)
	builderVersion := buildinfo.Version(version)
	slog.Info("starting loco builder", "version", builderVersion)

	cfg, err := newConfig(os.Args[1:], os.Getenv)
	if err != nil {
		panic(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = run(ctx, cfg)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config) error {
	if cfg.Command == commandPush {
		return push(ctx, cfg.Push)
	}
	return fetch(ctx, cfg.Fetch)
}

func fetch(ctx context.Context, cfg fetchConfig) error {
	if err := isolation.Wait(ctx, cfg.ForbiddenAddress, isolationTimeout); err != nil {
		return err
	}
	slog.InfoContext(ctx, "network policy in effect", "forbidden", cfg.ForbiddenAddress)
	if err := extract.Fetch(ctx, cfg.Source, cfg.Workspace, cfg.Limits); err != nil {
		return fmt.Errorf("fetch source: %w", err)
	}
	if cfg.Dockerfile != "" {
		if err := extract.CheckDockerfile(cfg.Workspace, cfg.Dockerfile); err != nil {
			return err
		}
	}
	slog.InfoContext(ctx, "source extracted", "workspace", cfg.Workspace)

	if cfg.CacheRef == "" {
		return nil
	}
	client := registry.New(ctx, cfg.Insecure)
	if err := client.RestoreCache(cfg.CacheRef, cfg.CacheDir, cfg.MaxCacheBytes); err != nil {
		logCacheFailure(ctx, "building without cache", err)
		return nil
	}
	slog.InfoContext(ctx, "cache restored", "ref", cfg.CacheRef)
	return nil
}

func logCacheFailure(ctx context.Context, msg string, err error) {
	if registry.CredentialRejected(err) {
		slog.ErrorContext(ctx, msg, "error", err)
		return
	}
	slog.WarnContext(ctx, msg, "error", err)
}

func push(ctx context.Context, cfg pushConfig) error {
	imageBytes, err := ocilayout.Validate(cfg.ImageDir, cfg.MaxImageBytes)
	if err != nil {
		return fmt.Errorf("validate image: %w", err)
	}
	imageConfig, err := ocilayout.PlatformConfig(cfg.ImageDir, workloadplatform.Platform(cfg.Platform))
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "image validated", "bytes", imageBytes)

	client := registry.New(ctx, cfg.Insecure)
	imageDigest, err := client.PushLayout(cfg.ImageDir, cfg.ImageRef, false)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "image pushed", "ref", cfg.ImageRef, "digest", imageDigest.String())
	out := result{
		ImageDigest: imageDigest.String(),
		Cmd:         imageConfig.Cmd,
		Volumes:     declaredVolumes(imageConfig.Volumes),
	}

	if cfg.CacheRef != "" {
		cacheDigest, cacheErr := pushCache(ctx, client, cfg.CacheDir, cfg.CacheRef, cfg.MaxCacheBytes)
		if cacheErr != nil {
			logCacheFailure(ctx, "build cache not saved", cacheErr)
		}
		out.CacheDigest = cacheDigest
	}

	encoded, err := encodeResult(ctx, out)
	if err != nil {
		return err
	}
	if err := os.WriteFile(cfg.TerminationLog, encoded, terminationLogPerm); err != nil {
		return fmt.Errorf("write %s: %w", cfg.TerminationLog, err)
	}
	return nil
}

// declaredVolumes are the sorted folders of an image config's volumes, empty and not nil when it has none.
func declaredVolumes(volumes map[string]struct{}) []string {
	folders := slices.AppendSeq([]string{}, maps.Keys(volumes))
	slices.Sort(folders)
	return folders
}

// encodeResult leaves out a CMD, then the volumes, when they do not fit the termination message.
func encodeResult(ctx context.Context, out result) ([]byte, error) {
	encoded, err := json.Marshal(out)
	if err == nil && len(encoded) > maxTerminationMessage {
		slog.WarnContext(ctx, "image CMD is too long to report", "bytes", len(encoded), "limit", maxTerminationMessage)
		out.Cmd = nil
		encoded, err = json.Marshal(out)
	}
	if err == nil && len(encoded) > maxTerminationMessage {
		slog.WarnContext(ctx, "image volumes are too long to report", "bytes", len(encoded),
			"limit", maxTerminationMessage)
		out.Volumes = nil
		encoded, err = json.Marshal(out)
	}
	if err != nil {
		return nil, fmt.Errorf("encode result: %w", err)
	}
	return encoded, nil
}

func pushCache(ctx context.Context, client *registry.Client, dir, ref string, maxBytes int64) (string, error) {
	cacheBytes, err := ocilayout.Validate(dir, maxBytes)
	if err != nil {
		return "", fmt.Errorf("validate cache: %w", err)
	}
	digest, err := client.PushLayout(dir, ref, true)
	if err != nil {
		return "", err
	}
	slog.InfoContext(ctx, "cache pushed", "ref", ref, "digest", digest.String(), "bytes", cacheBytes)
	return digest.String(), nil
}

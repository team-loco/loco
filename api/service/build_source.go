package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/imageresolver"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	buildSourceTypeDockerfile = "dockerfile"
	buildSourceTypeImage      = "image"
)

var (
	errBuildSourceRequired = rpcerr.NewCoded(connect.CodeInvalidArgument, "spec.service.build is required")
	errBuildImageMismatch  = rpcerr.NewCoded(connect.CodeInvalidArgument, "image does not match the referenced build")
	errDockerfileNoBuildID = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"build_id is required for dockerfile deployments",
	)
	errBuildNotSucceeded = rpcerr.NewCoded(connect.CodeFailedPrecondition, "build has not succeeded")
	errImageBuildIDSet   = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"build_id must not be set for image deployments",
	)
	errImageRequired     = rpcerr.NewCoded(connect.CodeInvalidArgument, "image is required for image deployments")
	errBuildImageDeleted = rpcerr.NewCoded(connect.CodeFailedPrecondition,
		"the build's image was deleted from the registry by image retention; build the source again",
	)
	errImageFromLocoRegistry = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"images from the loco registry can only be deployed through a build",
	)
)

type ImageResolver interface {
	Resolve(ctx context.Context, ref name.Reference) (imageresolver.Result, error)
	ResolveBuild(
		ctx context.Context,
		ref name.Reference,
		platform workloadplatform.Platform,
	) (imageresolver.Result, error)
}

func pinBuildSource(
	ctx context.Context,
	builds genDb.Querier,
	resolver ImageResolver,
	registryHost string,
	resourceID uuid.UUID,
	src *deploymentv1.BuildSource,
	platform workloadplatform.Platform,
) (*deploymentv1.BuildSource, error) {
	if src == nil {
		return nil, errBuildSourceRequired
	}

	sourceType := src.GetType()
	switch sourceType {
	case buildSourceTypeDockerfile:
		return pinDockerfileBuild(ctx, builds, resolver, resourceID, src, platform)
	case buildSourceTypeImage:
		return pinPublicImage(ctx, resolver, registryHost, src)
	default:
		unsupported := fmt.Errorf("unsupported build type %q: use \"dockerfile\" or \"image\"", sourceType)
		return nil, connect.NewError(connect.CodeInvalidArgument, "Unsupported build type. Use dockerfile or image.").
			WithCause(unsupported)
	}
}

func pinDockerfileBuild(
	ctx context.Context,
	builds genDb.Querier,
	resolver ImageResolver,
	resourceID uuid.UUID,
	src *deploymentv1.BuildSource,
	platform workloadplatform.Platform,
) (*deploymentv1.BuildSource, error) {
	build, err := loadResourceBuild(ctx, builds, resourceID, src.GetBuildId())
	if err != nil {
		return nil, err
	}

	if build.Platform != string(platform) {
		return nil, rpcerr.New(
			connect.CodeFailedPrecondition,
			fmt.Errorf(
				"build targets %s; this installation requires %s; build the source again",
				build.Platform,
				platform,
			),
		)
	}

	image := buildImage(build)
	if src.GetImage() != "" && src.GetImage() != image {
		return nil, errBuildImageMismatch
	}
	buildIDStr := build.ID.String()
	pinned := &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, Image: image, BuildId: &buildIDStr}
	if build.ImageDigest != nil {
		if err := resolveBuildDefaults(ctx, resolver, pinned, workloadplatform.Platform(build.Platform)); err != nil {
			return nil, err
		}
	}
	return pinned, nil
}

func loadResourceBuild(
	ctx context.Context,
	builds genDb.Querier,
	resourceID uuid.UUID,
	rawBuildID string,
) (genDb.Build, error) {
	if rawBuildID == "" {
		return genDb.Build{}, errDockerfileNoBuildID
	}
	buildID, err := uuid.Parse(rawBuildID)
	if err != nil {
		invalid := fmt.Errorf("invalid build_id: %w", err)
		return genDb.Build{}, &invalidInputError{public: publicInvalidRequest, err: invalid}
	}

	build, err := builds.GetBuildByID(ctx, buildID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Build{}, ErrBuildNotFound
	}
	if err != nil {
		return genDb.Build{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	if build.ResourceID != resourceID {
		slog.WarnContext(ctx, "build belongs to another resource", "buildId", buildID, "resourceId", resourceID)
		return genDb.Build{}, ErrBuildNotFound
	}
	if build.Status == genDb.BuildStatusFailed || build.Status == genDb.BuildStatusCanceled {
		return genDb.Build{}, errBuildNotSucceeded
	}
	if build.ImageDeletionStartedAt != nil {
		return genDb.Build{}, errBuildImageDeleted
	}

	return build, nil
}

func lockPinnedBuildImage(
	ctx context.Context,
	qtx *genDb.Queries,
	resolver ImageResolver,
	pinned *deploymentv1.BuildSource,
) error {
	rawBuildID := pinned.GetBuildId()
	if rawBuildID == "" {
		return nil
	}
	buildID, err := uuid.Parse(rawBuildID)
	if err != nil {
		return fmt.Errorf("parse pinned build id: %w", err)
	}
	build, err := qtx.LockBuildImageForDeploy(ctx, buildID)
	if err != nil {
		return fmt.Errorf("lock build %s: %w", buildID, err)
	}
	if build.ImageDeletionStartedAt != nil {
		return errBuildImageDeleted
	}
	if build.Status == genDb.BuildStatusFailed || build.Status == genDb.BuildStatusCanceled {
		return errBuildNotSucceeded
	}
	image := buildImage(build)
	if pinned.GetImage() != image {
		pinned.Image = image
		if build.ImageDigest != nil {
			return resolveBuildDefaults(ctx, resolver, pinned, workloadplatform.Platform(build.Platform))
		}
	}
	return nil
}

func buildImage(build genDb.Build) string {
	if build.ImageDigest != nil {
		return build.ImageRepository + "@" + *build.ImageDigest
	}
	return build.ImageRepository + ":" + loco.BuildImageTagPrefix + build.ID.String()
}

func pinPublicImage(
	ctx context.Context,
	resolver ImageResolver,
	registryHost string,
	src *deploymentv1.BuildSource,
) (*deploymentv1.BuildSource, error) {
	if src.GetBuildId() != "" {
		return nil, errImageBuildIDSet
	}
	resolved, err := resolvePublicImage(ctx, resolver, registryHost, src.GetImage())
	if err != nil {
		return nil, err
	}
	return &deploymentv1.BuildSource{
		Type:       buildSourceTypeImage,
		Image:      resolved.GetImage(),
		Entrypoint: resolved.GetEntrypoint(),
		Cmd:        resolved.GetCmd(),
	}, nil
}

func resolvePublicImage(
	ctx context.Context,
	resolver ImageResolver,
	registryHost, image string,
) (*deploymentv1.ResolveImageResponse, error) {
	if image == "" {
		return nil, errImageRequired
	}

	ref, err := name.ParseReference(image)
	if err != nil {
		invalid := fmt.Errorf("invalid image reference %q: %w", image, err)
		return nil, fieldError(
			"image",
			"Invalid image reference. Use a repository with a tag or digest.", imageReferenceInvalidReason,
		).WithCause(invalid)
	}

	repository := ref.Context()
	imageHost := repository.RegistryStr()
	if registryHost != "" && strings.EqualFold(imageHost, registryHost) {
		return nil, errImageFromLocoRegistry
	}

	result, err := resolver.Resolve(ctx, ref)
	if err != nil {
		slog.WarnContext(ctx, "failed to resolve image", "image", image, "error", err)
		message, reason := imageResolutionFailure(image, err)
		return nil, fieldError("image", message, reason).WithCause(err)
	}

	pinned := repository.Name()
	if tag := imageTag(image); tag != "" {
		pinned += ":" + tag
	}
	pinned += "@" + result.Digest
	return &deploymentv1.ResolveImageResponse{Image: pinned, Entrypoint: result.Entrypoint, Cmd: result.Cmd}, nil
}

// imageTag is the tag the reference names, if any, before an optional digest.
func imageTag(image string) string {
	reference, _, _ := strings.Cut(image, "@")
	colon := strings.LastIndex(reference, ":")
	if colon <= strings.LastIndex(reference, "/") {
		return ""
	}
	return reference[colon+1:]
}

func imageResolutionFailure(image string, err error) (message, reason string) {
	if sizeErr, ok := errors.AsType[*imageresolver.SizeLimitError](err); ok {
		return fmt.Sprintf("Cannot deploy image %q: %s.", image, sizeErr), imageSizeExceededReason
	}
	if errors.Is(err, imageresolver.ErrPlatformUnsupported) {
		return fmt.Sprintf(
			"Cannot deploy image %q: %s.", image, err,
		), imagePlatformUnsupportedReason
	}
	registryErr, ok := errors.AsType[*transport.Error](err)
	if ok {
		denied := registryErr.StatusCode == http.StatusUnauthorized || registryErr.StatusCode == http.StatusForbidden
		missing := registryErr.StatusCode == http.StatusNotFound
		for _, diagnostic := range registryErr.Errors {
			switch diagnostic.Code {
			case transport.UnauthorizedErrorCode, transport.DeniedErrorCode:
				denied = true
			case transport.ManifestUnknownErrorCode, transport.NameUnknownErrorCode:
				missing = true
			}
		}
		if denied {
			return fmt.Sprintf(
				"Access to image %q was denied. It may require registry credentials; only public images are supported.",
				image,
			), imageAccessDeniedReason
		}
		if missing {
			return fmt.Sprintf(
				"Image %q was not found. Check the repository and tag or digest.",
				image,
			), imageNotFoundReason
		}
	}
	return fmt.Sprintf("Could not resolve image %q. The registry may be unavailable; try again.", image), ""
}

func resolveBuildDefaults(
	ctx context.Context,
	resolver ImageResolver,
	source *deploymentv1.BuildSource,
	platform workloadplatform.Platform,
) error {
	ref, err := name.ParseReference(source.GetImage())
	if err != nil {
		return fmt.Errorf("parse build image: %w", err)
	}
	defaults, err := resolver.ResolveBuild(ctx, ref, platform)
	if err != nil {
		return fmt.Errorf("resolve build defaults: %w", err)
	}
	source.Entrypoint, source.Cmd = defaults.Entrypoint, defaults.Cmd
	return nil
}

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/uuid"
	"google.golang.org/genproto/googleapis/rpc/errdetails"

	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/imageresolver"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

const (
	testDigest      = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testPublicImage = "nginx:1.27"
)

type fakeResolver struct {
	digest          string
	entrypoint, cmd []string
	port            int32
	volumes         []string
	err             error
	mu              sync.Mutex
	calls           []string
}

func (f *fakeResolver) Resolve(_ context.Context, ref name.Reference) (imageresolver.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ref.Name())
	return imageresolver.Result{
		Digest: f.digest, Entrypoint: f.entrypoint, Cmd: f.cmd, Port: f.port, Volumes: f.volumes,
	}, f.err
}

func connectCode(t *testing.T, err error) connect.Code {
	t.Helper()
	public := publicError(err)
	if public == nil {
		t.Fatalf("err = %v, want a connect or coded error", err)
	}
	return public.Code()
}

func TestPinPublicImage(t *testing.T) {
	t.Parallel()
	resourceID := uuid.New()
	buildID := uuid.NewString()

	tests := []struct {
		name      string
		src       *deploymentv1.BuildSource
		resolver  *fakeResolver
		wantCode  connect.Code
		wantImage string
		wantCalls []string
	}{
		{
			name:      "tagged docker hub image",
			src:       &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
			resolver:  &fakeResolver{digest: testDigest},
			wantImage: "index.docker.io/library/nginx:1.27@" + testDigest,
		},
		{
			name:      "untagged image",
			src:       &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: "localhost:5000/app"},
			resolver:  &fakeResolver{digest: testDigest},
			wantImage: "localhost:5000/app@" + testDigest,
		},
		{
			name:      "ghcr image",
			src:       &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: "ghcr.io/acme/app:v1"},
			resolver:  &fakeResolver{digest: testDigest},
			wantImage: "ghcr.io/acme/app:v1@" + testDigest,
		},
		{
			name: "tag and digest",
			src: &deploymentv1.BuildSource{
				Type:  buildSourceTypeImage,
				Image: "nginxinc/nginx-unprivileged:1.31.6-alpine@" + testDigest,
			},
			resolver:  &fakeResolver{digest: testDigest},
			wantImage: "index.docker.io/nginxinc/nginx-unprivileged:1.31.6-alpine@" + testDigest,
			wantCalls: []string{"index.docker.io/nginxinc/nginx-unprivileged@" + testDigest},
		},
		{
			name:     "build id set",
			src:      &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage, BuildId: &buildID},
			resolver: &fakeResolver{digest: testDigest},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:     "no image",
			src:      &deploymentv1.BuildSource{Type: buildSourceTypeImage},
			resolver: &fakeResolver{digest: testDigest},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:     "invalid reference",
			src:      &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: "UPPER/Case::bad"},
			resolver: &fakeResolver{digest: testDigest},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name: "loco registry image",
			src: &deploymentv1.BuildSource{
				Type:  buildSourceTypeImage,
				Image: "registry.loco.test/builds/ws-1/app@" + testDigest,
			},
			resolver: &fakeResolver{digest: testDigest},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:     "unresolvable image",
			src:      &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: "ghcr.io/acme/private:v1"},
			resolver: &fakeResolver{err: errors.New("unauthorized")},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:     "buildpack",
			src:      &deploymentv1.BuildSource{Type: "buildpack", Image: testPublicImage},
			resolver: &fakeResolver{digest: testDigest},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:     "docker",
			src:      &deploymentv1.BuildSource{Type: "docker", Image: testPublicImage},
			resolver: &fakeResolver{digest: testDigest},
			wantCode: connect.CodeInvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			pinned, err := pinBuildSource(ctx, nil, tt.resolver, testRegistryHost, resourceID, tt.src, testPlatform)
			if tt.wantCode != 0 {
				if code := connectCode(t, err); code != tt.wantCode {
					t.Fatalf("code = %v, want %v (%v)", code, tt.wantCode, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("pin: %v", err)
			}
			if image := pinned.GetImage(); image != tt.wantImage {
				t.Fatalf("image = %q, want %q", image, tt.wantImage)
			}
			if sourceType := pinned.GetType(); sourceType != buildSourceTypeImage {
				t.Fatalf("type = %q, want image", sourceType)
			}
			if tt.wantCalls != nil && !slices.Equal(tt.resolver.calls, tt.wantCalls) {
				t.Fatalf("resolved %q, want %q", tt.resolver.calls, tt.wantCalls)
			}
		})
	}
}

func TestPinBuildSourceRequiresSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	resolver := &fakeResolver{digest: testDigest}
	resourceID := uuid.New()
	_, err := pinBuildSource(ctx, nil, resolver, "", resourceID, nil, testPlatform)
	if code := connectCode(t, err); code != connect.CodeInvalidArgument {
		t.Fatalf("code = %v, want invalid argument", code)
	}
}

func TestImageErrorsOnWire(t *testing.T) {
	t.Parallel()
	const deniedMessage = `Access to image "nginx:1.27" was denied. ` +
		`It may require registry credentials; only public images are supported.`
	tests := []struct {
		name       string
		image      string
		sourceType string
		cause      error
		want       string
		reason     string
	}{
		{
			name:   "not found",
			reason: "IMAGE_NOT_FOUND",
			cause:  &transport.Error{StatusCode: http.StatusNotFound},
			want:   `Image "nginx:1.27" was not found. Check the repository and tag or digest.`,
		},
		{
			name:   "manifest unknown",
			reason: "IMAGE_NOT_FOUND",
			cause:  &transport.Error{Errors: []transport.Diagnostic{{Code: transport.ManifestUnknownErrorCode}}},
			want:   `Image "nginx:1.27" was not found. Check the repository and tag or digest.`,
		},
		{
			name:   "unauthorized",
			reason: imageAccessDeniedReason,
			cause:  &transport.Error{StatusCode: http.StatusUnauthorized},
			want:   deniedMessage,
		},
		{
			name:   "forbidden",
			reason: imageAccessDeniedReason,
			cause:  &transport.Error{StatusCode: http.StatusForbidden},
			want:   deniedMessage,
		},
		{
			name:   "registry denial",
			reason: imageAccessDeniedReason,
			cause: &transport.Error{
				Errors: []transport.Diagnostic{
					{Code: transport.DeniedErrorCode, Message: "secret registry.internal token=password"},
				},
			},
			want: deniedMessage,
		},
		{
			name:   "invalid",
			reason: "IMAGE_REFERENCE_INVALID",
			image:  "https://user:" + t.Name() + "@registry.internal/app",
			want:   "Invalid image reference. Use a repository with a tag or digest.",
		},
		{
			name:       "unsupported source",
			sourceType: "unsupported",
			want:       "Unsupported build type. Use dockerfile or image.",
		},
		{
			name:   "image too large",
			reason: "IMAGE_SIZE_EXCEEDED",
			cause:  &imageresolver.SizeLimitError{Size: 501, Limit: 500},
			want:   `Cannot deploy image "nginx:1.27": image size 501 bytes exceeds limit 500 bytes.`,
		},
		{
			name:   "unsupported platform",
			reason: "IMAGE_PLATFORM_UNSUPPORTED",
			cause:  fmt.Errorf("%w: %s", imageresolver.ErrPlatformUnsupported, testPlatform),
			want:   `Cannot deploy image "nginx:1.27": image has no requested platform variant: linux/amd64.`,
		},
		{
			name:  "registry outage",
			cause: errors.New("registry.internal token=password"),
			want:  `Could not resolve image "nginx:1.27". The registry may be unavailable; try again.`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			image := testPublicImage
			if tt.image != "" {
				image = tt.image
			}
			sourceType := buildSourceTypeImage
			if tt.sourceType != "" {
				sourceType = tt.sourceType
			}
			resolver := &fakeResolver{err: tt.cause}
			workspaceID := uuid.New()
			ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: []genDb.EntityScope{{
				EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeWrite,
			}}})
			server := &DeploymentServer{resolver: resolver, registryHost: testRegistryHost, authz: authz.New(nil)}
			_, err := server.ResolveImage(
				ctx,
				&deploymentv1.ResolveImageRequest{WorkspaceId: workspaceID.String(), Image: image},
			)
			if sourceType != buildSourceTypeImage {
				_, err = pinBuildSource(
					ctx,
					nil,
					resolver,
					testRegistryHost,
					uuid.New(),
					&deploymentv1.BuildSource{Type: sourceType, Image: image},
					testPlatform,
				)
			}
			public, ok := errors.AsType[*connect.Error](wireError(err))
			if !ok || public.Code() != connect.CodeInvalidArgument {
				t.Fatalf("wire error = %v", public)
			}
			if public.Message() != tt.want {
				t.Fatalf("message = %q, want %q", public.Message(), tt.want)
			}
			if sourceType != buildSourceTypeImage {
				if len(public.Details()) != 0 {
					t.Fatalf("unsupported build details = %v", public.Details())
				}
				return
			}
			wantDetails := 1
			if tt.reason != "" {
				wantDetails++
			}
			if len(public.Details()) != wantDetails {
				t.Fatalf("details = %v", public.Details())
			}
			detail, detailErr := connectproto.UnmarshalErrorDetail(public.Details()[0])
			if detailErr != nil {
				t.Fatal(detailErr)
			}
			violations, ok := detail.(*errdetails.BadRequest)
			if !ok || len(violations.GetFieldViolations()) != 1 {
				t.Fatalf("detail = %v", detail)
			}
			violation := violations.GetFieldViolations()[0]
			if violation.GetField() != "image" || violation.GetDescription() != tt.want {
				t.Fatalf("violation = %v", violation)
			}
			if tt.reason != "" {
				detail, detailErr := connectproto.UnmarshalErrorDetail(public.Details()[1])
				if detailErr != nil {
					t.Fatal(detailErr)
				}
				info, ok := detail.(*errdetails.ErrorInfo)
				if !ok || info.GetReason() != tt.reason || info.GetDomain() != "loco.build" {
					t.Fatalf("error info = %v", detail)
				}
			}
			planner := &PlanServer{resolver: resolver, registryHost: testRegistryHost}
			images := planner.resolveImages(t.Context(), []string{image})
			planErrors := planErrorsToProto([]configplan.Error{{Err: images[image].Err}})
			if got := planErrors[0].GetMessage(); got != tt.want {
				t.Fatalf("plan message = %q", got)
			}
		})
	}
}

func TestResolveImage(t *testing.T) {
	t.Parallel()
	workspaceID := uuid.New()
	resolver := &fakeResolver{
		digest: testDigest, entrypoint: []string{"/image/start"}, cmd: []string{"serve"}, port: 8080,
	}
	server := &DeploymentServer{resolver: resolver, authz: authz.New(nil)}
	req := &deploymentv1.ResolveImageRequest{WorkspaceId: workspaceID.String(), Image: testPublicImage}
	if _, err := server.ResolveImage(t.Context(), req); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("unauthenticated resolve: %v", err)
	}
	if len(resolver.calls) != 0 {
		t.Fatal("resolved before authorization")
	}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: []genDb.EntityScope{{
		EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeWrite,
	}}})
	result, err := server.ResolveImage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if want := "index.docker.io/library/nginx:1.27@" + testDigest; result.GetImage() != want {
		t.Fatalf("image = %q, want %q", result.GetImage(), want)
	}
	if !slices.Equal(result.GetEntrypoint(), resolver.entrypoint) || !slices.Equal(result.GetCmd(), resolver.cmd) {
		t.Fatalf("defaults = %v", result)
	}
	if result.GetPort() != resolver.port {
		t.Fatalf("port = %d, want %d", result.GetPort(), resolver.port)
	}
	resolver.port = 0
	if result, err = server.ResolveImage(ctx, req); err != nil || result.GetPort() != 0 {
		t.Fatalf("image without a port = %v, %v; want port 0", result, err)
	}
}

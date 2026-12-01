package service

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/imageresolver"
	"github.com/team-loco/loco/api/pkg/registryclient"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/workloadplatform"
)

func TestResolveImageDefaults(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	const imageOS, username = "linux", "image-config-reader"
	inner := registry.New()
	password := uuid.NewString()
	var protected atomic.Bool
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if protected.Load() {
			user, pass, ok := r.BasicAuth()
			if !ok || user != username || pass != password {
				w.Header().Set("WWW-Authenticate", `Basic realm="image-config-password"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		inner.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	host := strings.TrimPrefix(endpoint.URL, "http://")
	config := v1.Config{Entrypoint: []string{"/app/start", "hello world"}, Cmd: []string{"--port=8080"}}
	img := imageWithDefaults(t, testPlatform, config)
	ref, err := name.ParseReference(host + "/builds/app:test")
	if err != nil {
		t.Fatal(err)
	}
	if err = remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	server := &DeploymentServer{
		queries: f.queries, authz: authz.New(f.queries), defaults: testServiceDefaults(),
		resolver: imageresolver.New(time.Second, 1<<30, testPlatform),
	}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: []genDb.EntityScope{{
		EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeRead,
	}}})
	req := &deploymentv1.ResolveImageRequest{
		WorkspaceId: f.workspaceID(t).String(),
		ResourceId:  f.resourceID.String(),
		Image:       ref.Name(),
	}
	result, err := server.ResolveImage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.GetEntrypoint(), config.Entrypoint) || !slices.Equal(result.GetCmd(), config.Cmd) {
		t.Fatalf("defaults = %v", result)
	}
	t.Logf("public image request=%v response=%v", req, result)

	req.ResourceId = uuid.NewString()
	if _, err = server.ResolveImage(ctx, req); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("other resource: %v", err)
	}
	req.ResourceId = f.resourceID.String()
	resource, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	img = imageWithDefaults(t, workloadplatform.ARM64, config)
	index := mutate.AppendManifests(
		empty.Index,
		mutate.IndexAddendum{
			Add:      img,
			Platform: &v1.Platform{OS: imageOS, Architecture: workloadplatform.ARM64.Architecture()},
		},
	)
	if err = remote.WriteIndex(ref, index); err != nil {
		t.Fatal(err)
	}
	digest, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}
	server.defaults.TargetPlatform = workloadplatform.ARM64
	req.BuildId = f.addRunningBuild(t, resource.Slug).String()
	if _, err = f.pool.Exec(
		t.Context(),
		`UPDATE builds SET status='succeeded', platform='linux/arm64', image_repository=$2, image_digest=$3 WHERE id=$1`,
		req.GetBuildId(),
		ref.Context().Name(),
		digest.String(),
	); err != nil {
		t.Fatal(err)
	}
	protected.Store(true)
	server.registryHost = host
	server.registry, err = registryclient.New(
		registryclient.Config{
			URL:      endpoint.URL,
			Username: username,
			Password: password,
			Timeout:  time.Second,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Image = ref.Context().Name() + "@" + digest.String()
	result, err = server.ResolveImage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if result.GetImage() != req.GetImage() {
		t.Fatalf("build image = %q, want %q", result.GetImage(), req.GetImage())
	}
	if !slices.Equal(result.GetEntrypoint(), config.Entrypoint) || !slices.Equal(result.GetCmd(), config.Cmd) {
		t.Fatalf("build defaults = %v", result)
	}
	t.Logf("source build request=%v response=%v", req, result)

	otherConfig := config
	otherConfig.Entrypoint = []string{"/other/start"}
	variant := imageWithDefaults(t, workloadplatform.ARM64, otherConfig)
	index = mutate.AppendManifests(
		index,
		mutate.IndexAddendum{
			Add:      variant,
			Platform: &v1.Platform{OS: imageOS, Architecture: workloadplatform.ARM64.Architecture(), Variant: "v8"},
		},
	)
	credentials := remote.WithAuth(authn.FromConfig(authn.AuthConfig{Username: username, Password: password}))
	if err = remote.WriteIndex(ref, index, credentials); err != nil {
		t.Fatal(err)
	}
	digest, err = index.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(
		t.Context(),
		`UPDATE builds SET image_digest=$2 WHERE id=$1`,
		req.GetBuildId(),
		digest.String(),
	); err != nil {
		t.Fatal(err)
	}
	req.Image = ref.Context().Name() + "@" + digest.String()
	result, err = server.ResolveImage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.GetEntrypoint()) != 0 || !slices.Equal(result.GetCmd(), config.Cmd) {
		t.Fatalf("differing build defaults = %v", result)
	}
	t.Logf("source index with differing entrypoints: response=%v", result)

	if _, err = remote.Image(ref, remote.WithAuth(authn.Anonymous)); err == nil {
		t.Fatal("registry accepted an anonymous request")
	}
	other := f.otherResource(t, "other")
	otherCtx := reqctx.WithPrincipal(
		t.Context(),
		reqctx.Principal{
			Scopes: []genDb.EntityScope{
				{EntityType: genDb.EntityTypeResource, EntityID: other, Scope: genDb.ScopeRead},
			},
		},
	)
	req.ResourceId = other.String()
	if _, err = server.ResolveImage(otherCtx, req); connectCode(t, err) != connect.CodeNotFound {
		t.Fatalf("another resource's build: %v", err)
	}
	req.ResourceId = f.resourceID.String()
	req.Image = ref.Context().Name() + "@" + testDigest
	if _, err = server.ResolveImage(ctx, req); connectCode(t, err) != connect.CodeInvalidArgument {
		t.Fatalf("mismatched build image: %v", err)
	}
}

func imageWithDefaults(t *testing.T, platform workloadplatform.Platform, config v1.Config) v1.Image {
	t.Helper()
	img, err := mutate.ConfigFile(
		empty.Image,
		&v1.ConfigFile{OS: "linux", Architecture: platform.Architecture(), Config: config},
	)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

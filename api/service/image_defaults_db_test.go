package service

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/imageresolver"
	"github.com/team-loco/loco/api/pkg/registryclient"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/workloadplatform"
)

func TestDeploymentRecordsImageDefaults(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	inner := registry.New()
	var protected atomic.Bool
	password := uuid.NewString()
	const reader = "image-reader"
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if protected.Load() {
			user, pass, ok := r.BasicAuth()
			if !ok || user != reader || pass != password {
				w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		inner.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	config := v1.Config{Entrypoint: []string{"/image/start", "hello world"}, Cmd: []string{"--serve"}}
	img := imageWithDefaults(t, testPlatform, config)
	ref, err := name.ParseReference(strings.TrimPrefix(endpoint.URL, "http://") + "/image:test")
	if err != nil {
		t.Fatal(err)
	}
	if err = remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	client, err := registryclient.New(
		registryclient.Config{URL: endpoint.URL, Username: reader, Password: password, Timeout: 10 * time.Second},
	)
	if err != nil {
		t.Fatal(err)
	}
	resolver := imageresolver.New(10*time.Second, 1<<30, testPlatform, client)
	server := NewDeploymentServer(
		f.pool,
		f.queries,
		resolver,
		"",
		testServiceDefaults(),
		testClusterSilentAfter,
		testMaxPlacementBytes,
		limits.Defaults(),
		nil,
	)
	seedDeployment(t, f, sameRegionSpec)
	ctx := f.tenant.owner(t)
	preview, err := server.ResolveImage(
		ctx,
		&deploymentv1.ResolveImageRequest{WorkspaceId: f.workspaceID(t).String(), Image: ref.Name()},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(preview.GetEntrypoint(), config.Entrypoint) || !slices.Equal(preview.GetCmd(), config.Cmd) {
		t.Fatalf("preview = %v", preview)
	}
	deploy := func(t *testing.T, source *deploymentv1.BuildSource) *deploymentv1.Deployment {
		t.Helper()
		response, deployErr := server.CreateDeployment(
			ctx,
			&deploymentv1.CreateDeploymentRequest{
				ResourceId:    f.resourceID.String(),
				EnvironmentId: f.envID.String(),
				Regions:       []string{testRegion},
				Spec: &deploymentv1.DeploymentSpec{
					Spec: &deploymentv1.DeploymentSpec_Service{
						Service: &deploymentv1.ServiceDeploymentSpec{Build: source},
					},
				},
			},
		)
		if deployErr != nil {
			t.Fatal(deployErr)
		}
		got, readErr := server.GetDeployment(
			ctx,
			&deploymentv1.GetDeploymentRequest{DeploymentId: response.GetDeploymentId()},
		)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return got.GetDeployment()
	}
	public := deploy(
		t,
		&deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: ref.Name(), Entrypoint: []string{"spoofed"}},
	)
	f.finishRollouts(t)
	if len(public.GetSpec().GetService().GetCommand()) != 0 || len(public.GetSpec().GetService().GetArgs()) != 0 {
		t.Fatal("image defaults became runtime overrides")
	}
	defaults := public.GetSpec().GetService().GetBuild()
	if !slices.Equal(defaults.GetEntrypoint(), config.Entrypoint) || !slices.Equal(defaults.GetCmd(), config.Cmd) {
		t.Fatalf("public snapshot = %v", defaults)
	}
	protected.Store(true)
	reloaded, err := server.GetDeployment(ctx, &deploymentv1.GetDeploymentRequest{DeploymentId: public.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.GetDeployment().GetSpec().GetService().GetBuild().GetCmd(), config.Cmd) {
		t.Fatal("stored defaults were lost")
	}

	for _, differs := range []bool{false, true} {
		t.Run(map[bool]string{false: "agree", true: "different entrypoints"}[differs], func(t *testing.T) {
			index := mutate.AppendManifests(
				empty.Index,
				mutate.IndexAddendum{
					Add: img,
					Platform: &v1.Platform{
						OS:           "linux",
						Architecture: workloadplatform.Platform(testPlatform).Architecture(),
					},
				},
			)
			other := config
			if differs {
				other.Entrypoint = []string{"/other/start"}
			}
			variant := imageWithDefaults(t, testPlatform, other)
			index = mutate.AppendManifests(index, mutate.IndexAddendum{Add: variant})
			auth := remote.WithAuth(authn.FromConfig(authn.AuthConfig{Username: reader, Password: password}))
			if writeErr := remote.WriteIndex(ref, index, auth); writeErr != nil {
				t.Fatal(writeErr)
			}
			digest, err := index.Digest()
			if err != nil {
				t.Fatal(err)
			}
			resource, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
			if err != nil {
				t.Fatal(err)
			}
			buildID := f.addRunningBuild(t, resource.Slug)
			if _, updateErr := f.pool.Exec(
				t.Context(),
				`UPDATE builds SET status='succeeded',image_repository=$2,image_digest=$3 WHERE id=$1`,
				buildID,
				ref.Context().Name(),
				digest.String(),
			); updateErr != nil {
				t.Fatal(updateErr)
			}
			built := deploy(
				t,
				&deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: new(buildID.String())},
			)
			f.finishRollouts(t)
			source := built.GetSpec().GetService().GetBuild()
			command := config.Entrypoint
			if differs {
				command = nil
			}
			if !slices.Equal(source.GetEntrypoint(), command) || !slices.Equal(source.GetCmd(), config.Cmd) {
				t.Fatalf("built snapshot = %v", source)
			}
		})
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

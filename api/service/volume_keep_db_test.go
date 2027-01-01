package service

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestAPushDeployKeepsTheVolume(t *testing.T) {
	t.Parallel()
	source := newGitHubBuildFixture(t)
	f := volumeFixtureFor(t, source.deployFixture)
	running := imageService()
	running.Volume = f.mount()
	p := pushFixtureRunning(t, source, running, []genDb.EntityScope{f.volumeScope()})
	p.push(t, pushPayload("refs/heads/main"))
	p.work(t)

	deployments := p.pushDeployments(t)
	if len(deployments) != 1 {
		t.Fatalf("push deployments = %d, want 1", len(deployments))
	}
	spec, err := converter.StoredDeploymentSpec(deployments[0], genDb.ResourceTypeService)
	if err != nil {
		t.Fatal(err)
	}
	if mounted := spec.GetService().GetVolume().GetVolumeId(); mounted != f.volumeID.String() {
		t.Errorf("the pushed version mounts %q, want the attached volume", mounted)
	}
	if user := f.attachedTo(t); user == "" {
		t.Error("the push detached the volume")
	}
}

func TestAFinishedBuildRunsWithTheVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.attach(t)
	builds := buildFixtureFor(t, f.deployFixture)
	buildID := builds.queued(t)
	service := imageService()
	service.Build = &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID}
	if _, err := deployServiceIn(t, f.deployFixture, service, f.envID); err != nil {
		t.Fatal(err)
	}
	builds.succeed(t, buildID)
	f.wantPlacedVolume(t)
}

func TestCopiesOfAServiceLeaveItsVolumeOut(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.attach(t)
	staging := f.addStagingEnvironment(t)
	server := NewEnvironmentServer(f.pool, f.queries, f.provider, limits.Defaults(), nil)
	if _, err := server.AddResource(f.tenant.owner(t), &environmentv1.AddResourceRequest{
		EnvironmentId: staging.String(), ResourceId: f.resourceID.String(), SourceEnvironmentId: f.envID.String(),
	}); err != nil {
		t.Fatalf("add the service to staging: %v", err)
	}
	created, err := server.CreateEnvironment(f.tenant.owner(t), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: f.workspaceID(t).String(), Name: copyEnvironment, SourceEnvironmentId: new(f.envID.String()),
	})
	if err != nil {
		t.Fatalf("copy the environment: %v", err)
	}
	for _, environmentID := range []uuid.UUID{staging, uuid.MustParse(created.GetEnvironmentId())} {
		run, runErr := storedRun(t.Context(), f.queries, f.resourceID, environmentID)
		if runErr != nil {
			t.Fatal(runErr)
		}
		if run.GetBuild() == nil || run.GetVolume() != nil {
			t.Errorf("copied run settings = %v, want the image without the volume", run)
		}
		volume, volumeErr := attachedVolume(t.Context(), f.queries, f.resourceID, environmentID)
		if volumeErr != nil || volume != nil {
			t.Errorf("volume in the copy = %v, %v, want none", volume, volumeErr)
		}
	}
}

func TestLocoYAMLDoesNotTakeOverAServiceWithAVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.prepareApply(t)
	f.attach(t)
	transfer := func() error {
		_, err := f.resources.TransferPartial(f.as(t, genDb.ScopeAdmin), &resourcev1.TransferPartialRequest{
			ResourceId: f.resourceID.String(), Partial: testPartial,
		})
		return err
	}
	if err := transfer(); !errors.Is(err, errVolumeTakeover) {
		t.Errorf("transfer a service with a volume = %v, want %v", err, errVolumeTakeover)
	}
	before := f.stored(t)
	file := planFileHeader + planFileSvc
	planned, err := plan(t, f.deployFixture, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatal(err)
	}
	errs := planned.GetErrors()
	if len(errs) != 1 || errs[0].GetService() != planSvc {
		t.Errorf("plan errors = %v, want the takeover refused", errs)
	}
	if _, err = applyFile(t, f.deployFixture, file, applyOptions{}, f.applyScopes(t)); err == nil {
		t.Error("apply took over a service with a volume")
	}
	if after := f.stored(t); after != before {
		t.Errorf("the refused apply changed the service from\n%s\nto\n%s", before, after)
	}

	if err = f.saveVolume(t, nil); err != nil {
		t.Fatal(err)
	}
	if err = transfer(); err != nil {
		t.Fatalf("transfer after the detach: %v", err)
	}
	if _, err = f.deployMount(t, f.mount()); !errors.Is(err, errVolumeTakeover) {
		t.Errorf("attach to a managed service = %v, want %v", err, errVolumeTakeover)
	}
}

func TestADeployDoesNotAttachAVolumeToAServiceTakenOverMeanwhile(t *testing.T) {
	t.Parallel()
	for name, job := range map[string]bool{"service": false, "job": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.markClustersHealthy(t)
			image := &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage}
			spec := &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{
				Service: &deploymentv1.ServiceDeploymentSpec{Build: image, Volume: f.mount()},
			}}
			if job {
				f.useJob(t, testJobSpec())
				spec.Spec = &deploymentv1.DeploymentSpec_Job{
					Job: &deploymentv1.JobDeploymentSpec{Build: image, Volume: f.mount()},
				}
			} else {
				seedDeployment(t, f.deployFixture, sameRegionSpec)
			}
			takeOver := resolverFunc(func() {
				if _, err := f.resources.TransferPartial(f.as(t, genDb.ScopeAdmin), &resourcev1.TransferPartialRequest{
					ResourceId: f.resourceID.String(), Partial: testPartial,
				}); err != nil {
					t.Errorf("take the %s over: %v", name, err)
				}
			})
			_, err := deployResolving(t, f.deployFixture, takeOver, &deploymentv1.CreateDeploymentRequest{
				ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Spec: spec,
			}, f.volumeScope())
			if !errors.Is(err, errVolumeTakeover) {
				t.Errorf("attach to a %s taken over meanwhile = %v, want %v", name, err, errVolumeTakeover)
			}
			if user := f.attachedTo(t); user != "" {
				t.Errorf("the volume is attached to %s", user)
			}
		})
	}
}

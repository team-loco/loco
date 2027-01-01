package service

import (
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/proto"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// testDataFolder is what postgres up to 17 declares with VOLUME, inside testVolumePath.
const testDataFolder = testVolumePath + "/data"

func TestHoldsFolderComparesWholeSegmentsOfCleanPaths(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		mount, folder string
		want          bool
	}{
		"inside":                   {testVolumePath, testDataFolder, true},
		"the same folder":          {testDataFolder, testDataFolder, false},
		"above":                    {testDataFolder, testVolumePath, false},
		"beside":                   {"/data/db", "/data/configdb", false},
		"a longer name":            {"/data", "/database", false},
		"closing slashes":          {testDataFolder, testDataFolder + "/", false},
		"inside, closing slashes":  {testVolumePath + "/", testDataFolder + "/", true},
		"relative":                 {testVolumePath, testDataFolder[1:], true},
		"leaving through a parent": {testVolumePath, testVolumePath + "/../files", false},
		"entering by a parent":     {testVolumePath, "/files/.." + testDataFolder, true},
		"the root":                 {testVolumePath, "/", false},
	} {
		if got := holdsFolder(cleanFolder(test.mount), cleanFolder(test.folder)); got != test.want {
			t.Errorf("%s: %q holds %q = %t, want %t", name, test.mount, test.folder, got, test.want)
		}
	}
}

// wantMountRefused checks for a refusal on the field of the mount that says detail.
func wantMountRefused(t *testing.T, action string, err error, detail string) {
	t.Helper()
	connectErr, ok := errors.AsType[*connect.Error](err)
	if !ok || connectErr.Code() != connect.CodeInvalidArgument || len(connectErr.Details()) == 0 ||
		!strings.Contains(err.Error(), detail) {
		t.Errorf("%s = %v, want it refused with %q", action, err, detail)
		return
	}
	value, valueErr := connectproto.UnmarshalErrorDetail(connectErr.Details()[0])
	if valueErr != nil {
		t.Fatal(valueErr)
	}
	violations, ok := value.(*errdetails.BadRequest)
	if !ok || violations.GetFieldViolations()[0].GetField() != volumePathField {
		t.Errorf("%s: detail = %v, want field %s", action, value, volumePathField)
	}
}

// deployImage deploys the service with the mount and an image that declares the folders.
func (f *volumeFixture) deployImage(t *testing.T, mount *deploymentv1.VolumeMount, folders ...string) error {
	t.Helper()
	service := imageService()
	service.Volume = mount
	_, err := deployResolving(t, f.deployFixture, &fakeResolver{digest: testDigest, volumes: folders},
		&deploymentv1.CreateDeploymentRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
			Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
		}, f.volumeScope())
	return err
}

// mountAt is the fixture's mount at the path.
func (f *volumeFixture) mountAt(path string) *deploymentv1.VolumeMount {
	mount := f.mount()
	mount.Path = path
	return mount
}

func TestAMountOverAFolderThePublicImageKeepsIsRefused(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE resource_environments SET spec = $2 WHERE resource_id = $1", f.resourceID, sameRegionSpec)
	attach := func(mount *deploymentv1.VolumeMount, resolver ImageResolver) error {
		run := imageRun(nil)
		run.Volume = mount
		return updateResolving(t, f.deployFixture, resolver, &resourcev1.UpdateResourceRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Run: run,
			RunRevision: runRevision(t, f.deployFixture),
		}, f.volumeScope())
	}
	postgres17 := &fakeResolver{digest: testDigest, volumes: []string{testDataFolder}}
	before := f.stored(t)
	wantMountRefused(t, "attach where nothing runs", attach(f.mount(), postgres17), testDataFolder)
	wantMountRefused(t, "deploy", f.deployImage(t, f.mount(), testDataFolder), testDataFolder)
	err := attach(f.mount(), &fakeResolver{err: errors.New("registry unavailable")})
	if err == nil || !strings.Contains(err.Error(), "registry may be unavailable") {
		t.Errorf("attach while the registry does not answer = %v, want it refused", err)
	}
	if after := f.stored(t); after != before {
		t.Errorf("a refused mount changed the service from\n%s\nto\n%s", before, after)
	}

	if err = f.deployImage(t, f.mountAt(testDataFolder), testDataFolder); err != nil {
		t.Fatalf("deploy with the volume at the image's own folder: %v", err)
	}
	f.finishRollouts(t)
	wantMountRefused(t, "move the volume above it", attach(f.mount(), postgres17), testDataFolder)
	wantMountRefused(t, "deploy an image with a folder inside the mount",
		f.deployImage(t, nil, testDataFolder+"/wal"), testDataFolder+"/wal")
	f.finishRollouts(t)
}

func TestAPublicImageWithoutARecordOfItsFoldersIsReadAgainOrRefused(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	unrecorded, err := f.deployMount(t, f.mount())
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	f.exec(t, "UPDATE deployment_requests SET spec = spec #- '{build,volumes}' WHERE id = $1", unrecorded)
	postgres17 := &fakeResolver{digest: testDigest, volumes: []string{testDataFolder}}
	again := func(trigger deploymentv1.DeploymentTrigger) error {
		_, againErr := deployResolving(t, f.deployFixture, postgres17, &deploymentv1.CreateDeploymentRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
			Trigger: trigger, SourceDeploymentId: unrecorded,
		})
		return againErr
	}
	wantMountRefused(t, "redeploy", again(deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY), testDataFolder)

	recorded, err := f.deployMount(t, nil)
	if err != nil {
		t.Fatalf("deploy the image again: %v", err)
	}
	wantMountRefused(t, "cancel back to it", f.cancelDeployment(t, recorded), "no record")
	f.finishRollouts(t)
	wantMountRefused(t, "roll back", again(deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK), testDataFolder)
}

func TestABuiltImageRunsOnlyWithAMountThatKeepsItsFiles(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		volumes *deploymentv1.ImageVolumes
		refusal string
	}{
		"a folder inside the mount": {&deploymentv1.ImageVolumes{Paths: []string{testDataFolder}}, testDataFolder},
		"no record of its folders":  {nil, "no record"},
		"no folder of its own":      {&deploymentv1.ImageVolumes{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.runWithVolume(t)
			serving := f.placement(t, f.clusterID).DeploymentID
			builds := buildFixtureFor(t, f.deployFixture)
			buildID := builds.queued(t)
			service := imageService()
			service.Build = &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID}
			waiting, err := deployServiceIn(t, f.deployFixture, service, f.envID)
			if err != nil {
				t.Fatal(err)
			}
			if err = builds.reportImage(builds.row(t, buildID), test.volumes); err != nil {
				t.Fatal(err)
			}
			if test.refusal == "" {
				if now := f.placement(t, f.clusterID).DeploymentID; *now == *serving {
					t.Error("the built version is not placed")
				}
				return
			}
			if now := f.placement(t, f.clusterID).DeploymentID; *now != *serving {
				t.Errorf("the placement runs %v, want the version before the build", now)
			}
			got := f.getDeployment(t, waiting.GetDeploymentId())
			problem := got.GetPlacements()[0].GetProblem()
			if got.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED ||
				problem.GetReason() != string(
					loco.ProblemConfigError,
				) || !strings.Contains(problem.GetDetail(), test.refusal) {
				t.Errorf("deployment = %v with problem %v, want it failed for its image", got.GetStatus(), problem)
			}
			_, err = deployServiceIn(t, f.deployFixture, service, f.envID)
			wantMountRefused(t, "deploy the finished build", err, test.refusal)
			if outcome := builds.row(t, buildID).Status; outcome != genDb.BuildStatusSucceeded {
				t.Errorf("build = %s, want it succeeded", outcome)
			}
		})
	}
}

func TestARegionEditKeepsWhatTheImageConfigDeclares(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.runWithVolume(t)
	resource, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	running := func() (string, *deploymentv1.ServiceDeploymentSpec) {
		deployment, getErr := f.queries.GetDeploymentByID(t.Context(), *f.placement(t, f.clusterID).DeploymentID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		spec, specErr := converter.StoredDeploymentSpec(deployment, resource.Type)
		if specErr != nil {
			t.Fatal(specErr)
		}
		return deployment.ID.String(), spec.GetService()
	}
	before, was := running()
	targets, revision := regionTargets(t, f.deployFixture)
	targets[testRegion].Cpu = "750m"
	if _, err = f.resources.UpdateResource(f.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision,
		Regions: &resourcev1.RegionTargets{Targets: targets},
	}); err != nil {
		t.Fatalf("change the CPU: %v", err)
	}
	after, is := running()
	if after == before || is.GetRegions()[testRegion].GetCpu() != "750m" {
		t.Errorf("the service runs %s with %v, want a new version with the new CPU", after, is.GetRegions())
	}
	if len(was.GetBuild().GetEntrypoint()) == 0 || !proto.Equal(is.GetBuild(), was.GetBuild()) {
		t.Errorf("the new version's image = %v, want %v", is.GetBuild(), was.GetBuild())
	}
	f.wantPlacedVolume(t)
}

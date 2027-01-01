package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	testOtherFolder = "/files"
	testMongoData   = "/data/db"
	testMongoConfig = "/data/configdb"
	testMySQLData   = "/var/lib/mysql"
)

func TestAVolumeBesideTheFoldersOfAnImageIsWarnedAbout(t *testing.T) {
	t.Parallel()
	mongo := []string{testMongoConfig, testMongoData}
	outside := func(folder, mount string) string {
		return fmt.Sprintf("The image stores files in %q, which is outside the volume at %q. "+
			"Files in %q are deleted with the replica.", folder, mount, folder)
	}
	advice := func(folder string) string {
		return fmt.Sprintf(" If your data is there, mount the volume at %q.", folder)
	}
	for name, test := range map[string]struct {
		mount    string
		declared []string
		want     []string
	}{
		"postgres 17 at its folder": {testDataFolder, []string{testDataFolder}, nil},
		"postgres 17 elsewhere": {
			testOtherFolder, []string{testDataFolder},
			[]string{outside(testDataFolder, testOtherFolder) + advice(testDataFolder)},
		},
		"postgres 18 at its folder": {testVolumePath, []string{testVolumePath}, nil},
		"postgres 18 at the folder of 17": {
			testDataFolder, []string{testVolumePath},
			[]string{fmt.Sprintf("The image stores files in %q, and the volume at %q is only a part of it. "+
				"All other files in %q are deleted with the replica.", testVolumePath, testDataFolder, testVolumePath) +
				advice(testVolumePath)},
		},
		"postgres 17 at the folder above": {
			testVolumePath, []string{testDataFolder},
			[]string{fmt.Sprintf("The image stores files in %q, which gets a disk of its own inside the volume at %q. "+
				"Files in %q are deleted with the replica.", testDataFolder, testVolumePath, testDataFolder) +
				advice(testDataFolder)},
		},
		"redis 8 declares none":        {testOtherFolder, nil, nil},
		"mongo 8 at its data":          {testMongoData, mongo, nil},
		"mongo 8 with a closing slash": {testMongoData + "/", mongo, nil},
		"mongo 8 elsewhere": {
			testOtherFolder, mongo, []string{outside(testMongoConfig, testOtherFolder), outside(testMongoData, testOtherFolder)},
		},
		"mysql 9 at its folder": {testMySQLData, []string{testMySQLData + "/"}, nil},
	} {
		if got := folderWarnings(test.mount, test.declared); !slices.Equal(got, test.want) {
			t.Errorf("%s: warnings = %q, want %q", name, got, test.want)
		}
	}
}

// warnings are the volume warnings GetResource returns for the fixture's service, one per line.
func (f *volumeFixture) warnings(t *testing.T) string {
	t.Helper()
	server := NewResourceServer(f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter,
		limits.Defaults(), nil, nil, nil, nil)
	got, err := server.GetResource(f.as(t, genDb.ScopeRead), &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.resourceID.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	var warnings []string
	for _, environment := range got.GetResource().GetEnvironments() {
		if environment.GetEnvironmentId() == f.envID.String() {
			warnings = append(warnings, environment.GetVolumeWarnings()...)
		}
	}
	return strings.Join(warnings, "\n")
}

func TestAResourceWarnsOfFoldersUntilItsVolumeIsAtOne(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE resource_environments SET spec = $2 WHERE resource_id = $1", f.resourceID, sameRegionSpec)
	wantNamed := func(step, folder string) {
		t.Helper()
		got := f.warnings(t)
		if folder == "" && got != "" {
			t.Errorf("%s: warnings = %q, want none", step, got)
		}
		if !strings.Contains(got, folder) {
			t.Errorf("%s: warnings = %q, want them to name %s", step, got, folder)
		}
	}
	save := func(path string) {
		t.Helper()
		run := imageRun(nil)
		run.Volume = f.mountAt(path)
		_, err := saveResolving(
			t,
			f.deployFixture,
			&fakeResolver{digest: testDigest, volumes: []string{testDataFolder}},
			&resourcev1.UpdateResourceRequest{
				ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Run: run,
				RunRevision: runRevision(t, f.deployFixture),
			},
			f.volumeScope(),
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	save(testOtherFolder)
	wantNamed("a save beside the image's folder", testDataFolder)
	save(testDataFolder)
	wantNamed("a save at the image's folder", "")

	if err := f.deployImage(t, nil, testMySQLData); err != nil {
		t.Fatal(err)
	}
	wantNamed("a deploy of another image", testMySQLData)
	if err := f.deployImage(t, f.mountAt(testMySQLData), testMySQLData); err != nil {
		t.Fatal(err)
	}
	wantNamed("a deploy at the image's folder", "")
	f.finishRollouts(t)

	builds := buildFixtureFor(t, f.deployFixture)
	buildID := builds.queued(t)
	service := imageService()
	service.Build = &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID}
	if _, err := deployServiceIn(t, f.deployFixture, service, f.envID); err != nil {
		t.Fatal(err)
	}
	wantNamed("a build that runs", "")
	folders := &deploymentv1.ImageVolumes{Paths: []string{testDataFolder}}
	if err := builds.reportImage(builds.row(t, buildID), folders); err != nil {
		t.Fatal(err)
	}
	wantNamed("a finished build", testDataFolder)
	service.Volume = f.mountAt(testDataFolder)
	if _, err := deployResolving(t, f.deployFixture, &fakeResolver{}, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, f.volumeScope()); err != nil {
		t.Fatal(err)
	}
	wantNamed("the built image with the volume at its folder", "")
	f.finishRollouts(t)
}

func TestAResourceIsReadAfterItsBuildIsPruned(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.runWithVolume(t)
	f.exec(t, `UPDATE resource_environments
SET run = jsonb_set(run, '{build}', jsonb_build_object('type', 'dockerfile', 'buildId', gen_random_uuid()))
WHERE resource_id = $1`, f.resourceID)
	if got := f.warnings(t); got != "" {
		t.Errorf("warnings = %q, want none without a record of the folders", got)
	}
}

func TestAPlanWarnsOfFoldersWhenItChangesTheImageOrTheMount(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	planned := func(file string) *planv1.PlanResponse {
		t.Helper()
		server := newPlanServer(f.deployFixture)
		server.resolver = &fakeResolver{digest: testDigest, volumes: []string{testDataFolder}}
		ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: f.workspaceReadScopes(t)})
		plan, err := server.Plan(ctx, &planv1.PlanRequest{File: []byte(file), EnvironmentId: f.envID.String()})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	warns := func(op *planv1.PlanOperation) bool {
		return strings.Contains(strings.Join(op.GetWarnings(), "\n"), testDataFolder)
	}
	beside := volumeFile(testVolumeSize, volumeService(fileDatabase, "volume: { name: pgdata, path: /files }"))
	if op := operation(t, planned(beside), fileDatabase); !warns(op) || op.GetDestructive() {
		t.Errorf("create = %v, want a warning that names %s and no confirmation", op, testDataFolder)
	}
	f.apply(t, beside)
	if op := operation(t, planned(strings.ReplaceAll(beside, "100m", "200m")), fileDatabase); warns(op) {
		t.Errorf("another CPU warns %q, want nothing about folders", op.GetWarnings())
	}
	if op := operation(t, planned(strings.ReplaceAll(beside, testOtherFolder, "/other")), fileDatabase); !warns(op) {
		t.Errorf("another path warns %q, want it to name %s", op.GetWarnings(), testDataFolder)
	}
	if op := operation(t, planned(strings.ReplaceAll(beside, "nginx:1.27", "nginx:1.28")), fileDatabase); !warns(op) {
		t.Errorf("another image warns %q, want it to name %s", op.GetWarnings(), testDataFolder)
	}
}

func TestAPlanWarnsOfTheFoldersOfAFinishedBuild(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	built := func(extra string) string {
		service := volumeService(applyWorker, extra)
		return volumeFile(
			testVolumeSize,
			strings.Replace(service, "image: nginx:1.27", "dockerfile: "+applyBuildDockerfile, 1),
		)
	}
	if _, err := applyProvision(t, f.deployFixture, built(""), []string{applyWorker}, nil); err != nil {
		t.Fatal(err)
	}
	buildID := f.addSucceededBuild(t, applyWorker, applyBuildDockerfile, defaultBuildContext)
	f.exec(t, "UPDATE builds SET image_volumes = ARRAY[$2] WHERE id = $1", buildID, testDataFolder)
	builds := map[string]string{applyWorker: buildID.String()}
	if _, err := applyBuilds(t, f.deployFixture, built(""), builds); err != nil {
		t.Fatal(err)
	}
	planned, err := planIn(
		t,
		f.deployFixture,
		f.envID,
		built("volume: { name: pgdata, path: /files }"),
		f.workspaceReadScopes(t),
	)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(operation(t, planned, applyWorker).GetWarnings(), "\n")
	if !strings.Contains(got, testDataFolder) {
		t.Errorf("a volume beside the folder of the build warns %q, want it to name %s", got, testDataFolder)
	}
}

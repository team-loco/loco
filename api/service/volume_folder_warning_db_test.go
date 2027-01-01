package service

import (
	"context"
	"slices"
	"strings"
	"testing"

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
		return "The image stores files in " + folder + ", which is outside the volume at " + mount +
			". Files in " + folder + " are deleted with the replica."
	}
	for name, test := range map[string]struct {
		mount    string
		declared []string
		want     []string
	}{
		"postgres 17 at its folder": {testDataFolder, []string{testDataFolder}, nil},
		"postgres 17 elsewhere": {
			testOtherFolder, []string{testDataFolder},
			[]string{outside(testDataFolder, testOtherFolder) + " Mount the volume at " + testDataFolder + " to keep them."},
		},
		"postgres 18 at its folder": {testVolumePath, []string{testVolumePath}, nil},
		"postgres 18 at the folder of 17": {
			testDataFolder, []string{testVolumePath},
			[]string{"The image stores files in " + testVolumePath + ", and the volume at " + testDataFolder +
				" is only a part of it. All other files in " + testVolumePath + " are deleted with the replica." +
				" Mount the volume at " + testVolumePath + " to keep them."},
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

func TestASaveWarnsOfFoldersWhenItChangesTheImageOrTheMount(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE resource_environments SET spec = $2 WHERE resource_id = $1", f.resourceID, sameRegionSpec)
	builds := buildFixtureFor(t, f.deployFixture)
	builtID := builds.queued(t)
	built := &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &builtID}
	folders := &deploymentv1.ImageVolumes{Paths: []string{"/built"}}
	if err := builds.reportImage(builds.row(t, builtID), folders); err != nil {
		t.Fatal(err)
	}
	postgres17 := &fakeResolver{digest: testDigest, volumes: []string{testDataFolder}}
	save := func(build *deploymentv1.BuildSource, path string, env map[string]string) string {
		t.Helper()
		run := imageRun(env)
		run.Build, run.Volume = build, f.mountAt(path)
		saved, err := saveResolving(t, f.deployFixture, postgres17, &resourcev1.UpdateResourceRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Run: run,
			RunRevision: runRevision(t, f.deployFixture),
		}, f.volumeScope())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(saved.GetWarnings(), "\n")
	}
	public := imageRun(nil).GetBuild()
	if got := save(public, testOtherFolder, nil); !strings.Contains(got, testDataFolder) {
		t.Errorf("attach outside the image's folder warns %q, want it to name %s", got, testDataFolder)
	}
	if got := save(nil, testOtherFolder, map[string]string{"LEVEL": editedLogLevel}); got != "" {
		t.Errorf("a new variable warns %q, want nothing", got)
	}
	if got := save(nil, "/other", nil); !strings.Contains(got, testDataFolder) {
		t.Errorf("another path for the stored image warns %q, want it to name %s", got, testDataFolder)
	}
	if got := save(built, "/other", nil); !strings.Contains(got, "/built") {
		t.Errorf("a built image warns %q, want it to name /built", got)
	}
	if got := save(public, testDataFolder, nil); got != "" {
		t.Errorf("the volume at the image's folder warns %q, want nothing", got)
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

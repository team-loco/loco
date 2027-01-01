package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
)

// sweepDue makes the volume due for its deletion and runs a sweep.
func (f *volumeFixture) sweepDue(t *testing.T) {
	t.Helper()
	f.exec(t, "UPDATE resource_environments SET volume_delete_after = now() - interval '1 hour' "+
		"WHERE resource_id = $1 AND volume_delete_after IS NOT NULL", f.volumeID)
	if err := NewVolumeSweeper(f.pool, nil).Run(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
}

// disks is the number of disks that the clusters keep for the volume.
func (f *volumeFixture) disks(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.pool.QueryRow(
		t.Context(), "SELECT count(*) FROM placements WHERE resource_id = $1 AND NOT desired_deleted", f.volumeID,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// wantDiskUntilStopped checks that a sweep keeps the disk of a dropped volume while the older version of the
// service runs with it, and deletes it once stop has run the version without the volume.
func (f *volumeFixture) wantDiskUntilStopped(t *testing.T, stop func()) {
	t.Helper()
	settings := f.environment(t).GetVolume()
	if settings.GetDeleteAfter() == nil || !settings.GetUsedBy().GetDetached() {
		t.Errorf("volume = %v, want it deleted later and still used by the older version", settings)
	}
	f.sweepDue(t)
	if f.disks(t) != 1 {
		t.Fatal("the sweep deleted the files a running version uses")
	}
	stop()
	f.finishRollouts(t)
	f.sweepDue(t)
	if f.disks(t) != 0 {
		t.Error("the volume is still there after the version that used it stopped")
	}
}

// repositoryVolumeFixture applies files whose worker builds from a repository.
type repositoryVolumeFixture struct {
	*volumeFixture

	repo   *repoPlanFixture
	builds *buildFixture
}

func newRepositoryVolumeFixture(t *testing.T) *repositoryVolumeFixture {
	t.Helper()
	repo := newRepoPlanFixture(t)
	f := &volumeFixture{bucketFixture: bucketFixtureFor(t, repo.deployFixture)}
	repo.server.placer = newPlanServer(f.deployFixture).placer
	f.exec(t, "UPDATE clusters SET volumes = true")
	return &repositoryVolumeFixture{volumeFixture: f, repo: repo, builds: buildFixtureFor(t, f.deployFixture)}
}

// repositoryWorker is the service that builds from the repository, with the extra line, which can be empty.
func repositoryWorker(extra string) string {
	return strings.Replace(volumeService(applyWorker, extra), "image: nginx:1.27", "repo: "+acmeRepo, 1)
}

// repositoryJob is a loco.yaml with the worker as a job that builds from the repository.
func repositoryJob(mount string) string {
	return strings.TrimSuffix(planFileHeader, "services:\n") + "jobs:\n  " + applyWorker + ":\n    repo: " + acmeRepo +
		"\n    schedule: \"0 3 * * *\"\n" + mount + "    regions: { us-ca-1: { cpu: 100m, memory: 64Mi } }\n"
}

// start applies the file with a new build of the worker and returns the build's ID.
func (f *repositoryVolumeFixture) start(t *testing.T, file string) string {
	t.Helper()
	applied := f.repo.apply(t, file, &planv1.ApplyRequest{RepositoryBuilds: []string{applyWorker}})
	buildID := applied.GetBuilds()[0].GetBuildId()
	// The download of the repository sends the build to its cluster.
	f.exec(t, "UPDATE builds SET status = 'queued', cluster_id = $2 WHERE id = $1", buildID, f.clusterID)
	return buildID
}

func TestADroppedVolumeOutlivesAFailedBuildOfTheVersionWithoutIt(t *testing.T) {
	t.Parallel()
	f := newRepositoryVolumeFixture(t)
	f.builds.succeed(t, f.start(t, volumeFile(testVolumeSize, repositoryWorker(fileMount))))
	volume, _ := f.resourceByName(t, testVolumeSlug)
	f.volumeID = volume.ID
	f.finishRollouts(t)

	dropped := volumeFile(0, repositoryWorker(""))
	f.builds.report(t, f.start(t, dropped), agentv1.BuildPhase_BUILD_PHASE_FAILED)
	f.wantDiskUntilStopped(t, func() { f.builds.succeed(t, f.start(t, dropped)) })
}

func TestABuiltVersionDoesNotRunAfterItsVolumeChanged(t *testing.T) {
	t.Parallel()
	with, without := repositoryWorker(fileMount), repositoryWorker("")
	for name, test := range map[string]struct{ before, after string }{
		"given to another service": {
			volumeFile(testVolumeSize, with, volumeService(fileRival, "")),
			volumeFile(testVolumeSize, without, volumeService(fileRival, fileMount)),
		},
		"deleted":  {volumeFile(testVolumeSize, with), volumeFile(0, without)},
		"attached": {volumeFile(testVolumeSize, without), volumeFile(testVolumeSize, with)},
		"deleted under a job": {
			repositoryJob("    "+fileMount+"\n") + "volumes:\n  pgdata: { region: us-ca-1, size: 10Gi }\n",
			repositoryJob(""),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRepositoryVolumeFixture(t)
			buildID := f.start(t, test.before)
			f.repo.apply(t, test.after, &planv1.ApplyRequest{})
			f.builds.succeed(t, buildID)

			f.useFileService(t, applyWorker)
			var placed int
			var deploymentID string
			if err := f.pool.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM placements WHERE resource_id = $1), "+
				"(SELECT id::text FROM deployments WHERE build_id = $2)", f.resourceID, buildID,
			).Scan(&placed, &deploymentID); err != nil {
				t.Fatal(err)
			}
			if placed != 0 {
				t.Error("the built version is placed without the volume its service has")
			}
			got := f.getDeployment(t, deploymentID)
			problem := got.GetPlacements()[0].GetProblem()
			if got.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED ||
				problem.GetDetail() != builtVolumeChanged {
				t.Errorf("deployment = %v with problem %v, want it failed for its volume", got.GetStatus(), problem)
			}
		})
	}
}

func TestAnImportThatWaitsForABuildStoresTheVolumeOfTheFile(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		attached bool
		extra    string
	}{
		"takes the volume":  {attached: true},
		"gives it a volume": {extra: fileMount},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.prepareApply(t)
			if test.attached {
				f.attach(t)
			}
			f.exec(t, "UPDATE resources SET partial = $2 WHERE id = $1", f.volumeID, testPartial)
			file := volumeFile(testVolumeSize, strings.Replace(
				volumeService(planSvc, test.extra), "image: nginx:1.27", "dockerfile: "+applyBuildDockerfile, 1,
			))
			if applied := f.apply(t, file); len(applied.GetDeployments()) != 0 {
				t.Fatalf("started = %v, want nothing before the build", applied.GetDeployments())
			}
			run, err := storedRun(t.Context(), f.queries, f.resourceID, f.envID)
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if test.extra != "" {
				want = f.volumeID.String()
			}
			if got := run.GetVolume().GetVolumeId(); got != want {
				t.Errorf("the settings name volume %q, want %q", got, want)
			}
			if got := f.attachedTo(t) != ""; got != (want != "") {
				t.Errorf("the volume is attached = %t, want %t", got, want != "")
			}
		})
	}
}

func TestApplyDropsAStoppedServiceThatAnotherEnvironmentHas(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	staging := f.addStagingEnvironment(t)
	rest := volumeService("other", "")
	on := volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount), rest)
	off := strings.Replace(on, "    port", "    environments: { staging: { enabled: false } }\n    port", 1)
	f.apply(t, on)
	for _, file := range []string{on, off, volumeFile(0, rest)} {
		if _, err := f.tryApply(t, file, staging); err != nil {
			t.Fatalf("apply in staging: %v\n%s", err, file)
		}
	}
	f.useFileService(t, fileDatabase)
	var kept bool
	if err := f.pool.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM resource_environments "+
		"WHERE resource_id = $1 AND environment_id = $2)", f.resourceID, staging).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept {
		t.Error("staging keeps the settings of the service that the file dropped")
	}
	if user := f.attachedTo(t); user != fileDatabase {
		t.Errorf("the volume of the other environment is attached to %q, want %s", user, fileDatabase)
	}
}

func TestAVolumeLeftByAServiceThatWaitsForABuildKeepsItsFiles(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		rename, preview bool
	}{
		"dropped": {}, "replaced": {rename: true}, "dropped in a preview": {preview: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeApplyFixture(t)
			if test.preview {
				f.envID = f.addPreview(t, f.envID, "pr-7", time.Now().Add(time.Hour))
			}
			service := strings.Replace(
				volumeService(applyWorker, fileMount), "image: nginx:1.27", "dockerfile: "+applyBuildDockerfile, 1,
			)
			file := volumeFile(testVolumeSize, service)
			if _, err := applyProvision(t, f.deployFixture, file, []string{applyWorker}, nil); err != nil {
				t.Fatalf("provision: %v", err)
			}
			deploy := func(file, dockerfile string) {
				buildID := f.addSucceededBuild(t, applyWorker, dockerfile, defaultBuildContext)
				f.exec(t, "UPDATE builds SET image_volumes = '{}' WHERE id = $1", buildID)
				if _, err := applyBuilds(
					t, f.deployFixture, file, map[string]string{applyWorker: buildID.String()},
				); err != nil {
					t.Fatalf("apply the build: %v", err)
				}
			}
			deploy(file, applyBuildDockerfile)
			volume, _ := f.resourceByName(t, testVolumeSlug)
			f.volumeID = volume.ID
			f.finishRollouts(t)

			left := volumeFile(0, strings.Replace(service, "    "+fileMount+"\n", "", 1))
			if test.rename {
				left = strings.ReplaceAll(file, testVolumeSlug, "data")
			}
			const nextDockerfile = "build/Next"
			left = strings.Replace(left, applyBuildDockerfile, nextDockerfile, 1)
			if _, err := f.tryApply(t, left, f.envID); err != nil {
				t.Fatalf("leave the volume: %v", err)
			}
			if user := f.attachedTo(t); user != "" {
				t.Errorf("the volume is attached to %q", user)
			}
			f.wantDiskUntilStopped(t, func() { deploy(left, nextDockerfile) })
		})
	}
}

func TestApplyGivesAVolumeToTheServiceThatReplacesItsUserInOneEnvironment(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	staging := f.addEnvironment(t, "staging")
	before := volumeFile(testVolumeSize, volumeService("z", fileMount))
	f.apply(t, before)
	if _, err := f.tryApply(t, before, staging); err != nil {
		t.Fatalf("apply in staging: %v", err)
	}
	f.finishRollouts(t)

	f.apply(t, volumeFile(testVolumeSize, volumeService("a", fileMount)))
	var users []string
	rows, err := f.queries.ListVolumeUsers(t.Context(), []uuid.UUID{f.volumeID})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Attached {
			users = append(users, row.Slug)
		}
	}
	if strings.Join(users, " ") != "a z" && strings.Join(users, " ") != "z a" {
		t.Errorf("the volumes are attached to %v, want a here and z in staging", users)
	}
}

func TestTheFileDetachesAServiceItTurnsOff(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	// staging mounts the volume of the service that the file turns off there.
	staging := f.addStagingEnvironment(t)
	on := volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount))
	off := func(override string) string {
		return strings.Replace(on, "volumes:\n", "    environments: { staging: "+override+" }\nvolumes:\n", 1)
	}
	for _, file := range []string{on, off("{ enabled: false }")} {
		if _, err := f.tryApply(t, file, staging); err != nil {
			t.Fatalf("apply: %v\n%s", err, file)
		}
	}
	f.useFileService(t, fileDatabase)
	attached := func() bool {
		volume, err := attachedVolume(t.Context(), f.queries, f.resourceID, staging)
		if err != nil {
			t.Fatal(err)
		}
		return volume != nil
	}
	if !attached() {
		t.Error("turning the service off detached its volume")
	}
	revision := f.revision(t, staging)
	if _, err := f.tryApply(t, off("{ enabled: false, volume: null }"), staging); err != nil {
		t.Fatalf("detach the volume of a service that is off: %v", err)
	}
	if attached() || f.revision(t, staging) == revision {
		t.Error("the volume is still attached, or the environment kept its revision")
	}
	if run, err := storedRun(t.Context(), f.queries, f.resourceID, staging); err != nil || run.GetVolume() != nil ||
		run.GetBuild() == nil {
		t.Errorf("settings = %v, %v, want the image without the volume", run, err)
	}
}

func TestAJobTakesItsVolumeFromTheFile(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	job := func(mount string) string {
		return planFileHeader + "jobs:\n  backup:\n    image: nginx:1.27\n    schedule: \"0 3 * * *\"\n" + mount +
			"    regions: { us-ca-1: { cpu: 100m, memory: 64Mi } }\n" +
			"volumes:\n  pgdata: { region: us-ca-1, size: 10Gi }\n"
	}
	file := strings.Replace(job("    "+fileMount+"\n"), "services:\n", "", 1)
	f.apply(t, file)
	f.useFileService(t, "backup")
	f.wantPlacedVolume(t)
	f.wantNoChanges(t, file)
	f.apply(t, strings.Replace(job(""), "services:\n", "", 1))
	if user := f.attachedTo(t); user != "" {
		t.Errorf("the volume is attached to %q", user)
	}
}

func TestOneEnvironmentRunsAServiceWithoutItsVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	staging := f.addStagingEnvironment(t)
	file := strings.Replace(volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount)),
		"volumes:\n", "    environments: { staging: { volume: null } }\nvolumes:\n", 1)
	f.apply(t, file)
	if _, err := f.tryApply(t, file, staging); err != nil {
		t.Fatalf("apply in staging: %v", err)
	}
	f.useFileService(t, fileDatabase)
	for environment, want := range map[uuid.UUID]bool{f.envID: true, staging: false} {
		volume, err := attachedVolume(t.Context(), f.queries, f.resourceID, environment)
		if err != nil || (volume != nil) != want {
			t.Errorf("volume in %s = %v, %v, want one: %t", environment, volume, err, want)
		}
	}
}

// removedVolumes is the database with every volume removed after the plan reads the settings.
type removedVolumes struct {
	genDb.Querier
}

func (removedVolumes) ListEnvironmentVolumes(
	context.Context, genDb.ListEnvironmentVolumesParams,
) ([]genDb.ListEnvironmentVolumesRow, error) {
	return nil, nil
}

func TestPlanTreatsAVolumeRemovedWhileItReadsAsGone(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	file := volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount))
	f.apply(t, file)
	server := newPlanServer(f.deployFixture)
	server.queries = removedVolumes{f.queries}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: f.workspaceReadScopes(t)})
	for name, test := range map[string]struct {
		file    string
		planned bool
	}{
		"declared": {file, true},
		"dropped":  {volumeFile(0, volumeService(fileDatabase, "")), false},
	} {
		planned, err := server.Plan(ctx, &planv1.PlanRequest{File: []byte(test.file), EnvironmentId: f.envID.String()})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := slices.ContainsFunc(planned.GetOperations(), func(op *planv1.PlanOperation) bool {
			return op.GetService() == testVolumeSlug
		}); got != test.planned {
			t.Errorf("%s: an operation on the volume = %t, want %t", name, got, test.planned)
		}
	}
}

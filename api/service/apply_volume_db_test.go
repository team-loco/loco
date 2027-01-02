package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	fileDatabase = "db"
	fileRival    = "rival"
	fileMount    = "volume: { name: pgdata, path: /var/lib/postgresql, user: 999 }"
)

// volumeService is a service of loco.yaml on one replica with the extra line, which can be empty.
func volumeService(name, extra string) string {
	if extra != "" {
		extra = "    " + extra + "\n"
	}
	return "  " + name + ":\n    image: nginx:1.27\n    port: 5432\n" + extra +
		"    regions:\n      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }\n"
}

// volumeFile is a loco.yaml with the services and the volume pgdata, which a size of 0 leaves out.
func volumeFile(sizeGiB int, services ...string) string {
	file := planFileHeader + strings.Join(services, "")
	if sizeGiB > 0 {
		file += fmt.Sprintf("volumes:\n  pgdata: { region: us-ca-1, size: %dGi }\n", sizeGiB)
	}
	return file
}

// newVolumeApplyFixture has clusters with storage for volumes and an environment without resources of loco.yaml.
func newVolumeApplyFixture(t *testing.T) *volumeFixture {
	t.Helper()
	f := &volumeFixture{bucketFixture: bucketFixtureFor(t, newDeployFixture(t))}
	f.prepareApply(t)
	f.exec(t, "UPDATE clusters SET volumes = true")
	return f
}

// apply applies the file with every change confirmed.
func (f *volumeFixture) apply(t *testing.T, file string) *planv1.ApplyResponse {
	t.Helper()
	applied, err := f.tryApply(t, file, uuid.Nil)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, file)
	}
	if volume, found := f.resourceByName(t, testVolumeSlug); found {
		f.volumeID = volume.ID
	}
	return applied
}

func (f *volumeFixture) tryApply(t *testing.T, file string, environmentID uuid.UUID) (*planv1.ApplyResponse, error) {
	t.Helper()
	return applyFile(t, f.deployFixture, file, applyOptions{
		confirmDestructive: true, confirmImport: true, environmentID: environmentID,
	}, f.adminScopes(t))
}

func (f *volumeFixture) plan(t *testing.T, file string) *planv1.PlanResponse {
	t.Helper()
	planned, err := plan(t, f.deployFixture, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, file)
	}
	return planned
}

// wantNoChanges checks that the environment matches the file.
func (f *volumeFixture) wantNoChanges(t *testing.T, file string) {
	t.Helper()
	planned := f.plan(t, file)
	if len(planned.GetOperations()) != 0 || len(planned.GetErrors()) != 0 {
		t.Errorf("plan = %v, errors %v, want no changes", planned.GetOperations(), planned.GetErrors())
	}
}

// wantPlanError checks that the plan has one error, that it names the detail, and that apply refuses the file.
func (f *volumeFixture) wantPlanError(t *testing.T, file, service string, want error, detail string) {
	t.Helper()
	errs := f.plan(t, file).GetErrors()
	if len(errs) != 1 || errs[0].GetService() != service || !strings.Contains(errs[0].GetMessage(), detail) ||
		!strings.Contains(errs[0].GetMessage(), want.Error()) {
		t.Errorf("plan errors = %v, want %q with %q on %s", errs, want, detail, service)
	}
	if _, err := f.tryApply(t, file, uuid.Nil); err == nil {
		t.Error("apply accepted a file its plan refuses")
	}
}

// useFileService makes the service of loco.yaml the one the fixture's helpers read.
func (f *volumeFixture) useFileService(t *testing.T, name string) {
	t.Helper()
	res, found := f.resourceByName(t, name)
	if !found {
		t.Fatalf("no resource %s", name)
	}
	f.resourceID = res.ID
}

func operation(t *testing.T, planned *planv1.PlanResponse, service string) *planv1.PlanOperation {
	t.Helper()
	index := slices.IndexFunc(planned.GetOperations(), func(op *planv1.PlanOperation) bool {
		return op.GetService() == service
	})
	if index < 0 {
		t.Fatalf("plan = %v, want an operation on %s", planned.GetOperations(), service)
	}
	return planned.GetOperations()[index]
}

func TestApplyCreatesAVolumeAndTheServiceThatUsesIt(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	file := volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount))
	applied := f.apply(t, file)
	started := make([]string, 0, len(applied.GetDeployments()))
	for _, deployment := range applied.GetDeployments() {
		started = append(started, deployment.GetService())
	}
	if !slices.Equal(started, []string{testVolumeSlug, fileDatabase}) {
		t.Errorf("started = %v, want the volume before the service", started)
	}
	if size := f.placedSize(t, f.clusterID); size != testVolumeQuantity {
		t.Errorf("placed size = %s, want 10Gi", size)
	}
	f.useFileService(t, fileDatabase)
	f.wantPlacedVolume(t)
	if user := f.attachedTo(t); user != fileDatabase {
		t.Errorf("the volume is attached to %q, want %s", user, fileDatabase)
	}
	f.wantNoChanges(t, file)
}

func TestApplyGrowsAVolumeWithoutADeploy(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	f.apply(t, volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount)))
	grown := volumeFile(20, volumeService(fileDatabase, fileMount))
	if applied := f.apply(t, grown); len(applied.GetDeployments()) != 1 ||
		applied.GetDeployments()[0].GetService() != testVolumeSlug {
		t.Errorf("started = %v, want only the volume", applied.GetDeployments())
	}
	if size := f.placedSize(t, f.clusterID); size != "20Gi" {
		t.Errorf("placed size = %s, want 20Gi", size)
	}
	f.wantNoChanges(t, grown)
	f.wantPlanError(
		t, volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount)), testVolumeSlug,
		configplan.ErrVolumeShrinks, "20 GiB",
	)
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	f.apply(t, volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount)))
	if size := f.placedSize(t, f.clusterID); size != testVolumeQuantity {
		t.Errorf("placed size = %s, want the 10Gi that the disk has", size)
	}
}

func TestApplyKeepsADroppedVolumeForItsRetention(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	file := volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount))
	f.apply(t, file)
	dropped := volumeFile(0, volumeService(fileDatabase, ""))

	planned := f.plan(t, dropped)
	if deletes := operation(t, planned, testVolumeSlug); !deletes.GetDestructive() ||
		!strings.Contains(strings.Join(deletes.GetWarnings(), " "), "after 48 hours") {
		t.Errorf("delete = %v, want a destructive one that names the 48 hours", deletes)
	}
	if detach := operation(t, planned, fileDatabase); !detach.GetDestructive() ||
		!strings.Contains(strings.Join(detach.GetWarnings(), " "), "detaches the volume pgdata") {
		t.Errorf("update = %v, want a destructive one that names the detach", detach)
	}
	_, err := applyFile(t, f.deployFixture, dropped, applyOptions{}, f.adminScopes(t))
	if unconfirmed := unconfirmedServices(wantRefusal(t, err)); !slices.Contains(unconfirmed, testVolumeSlug) {
		t.Errorf("unconfirmed = %v, want the volume", unconfirmed)
	}

	f.apply(t, dropped)
	deleteAfter := f.environment(t).GetVolume().GetDeleteAfter().AsTime()
	if left := time.Until(deleteAfter); left < volumeRetention-time.Minute || left > volumeRetention {
		t.Errorf("the volume is deleted in %s, want %s", left, volumeRetention)
	}
	f.wantNoChanges(t, dropped)
	f.wantPlanError(t, file, testVolumeSlug, configplan.ErrVolumeDeleted, "loco volume restore")
	if err = f.restoreVolume(t); err != nil {
		t.Fatal(err)
	}
	f.apply(t, file)
	f.useFileService(t, fileDatabase)
	f.wantPlacedVolume(t)
}

func TestApplyDeletesAServiceAndItsVolumeTogether(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	other := volumeService("other", "")
	f.apply(t, volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount), other))
	f.apply(t, volumeFile(0, other))
	if f.hasResource(t, fileDatabase) {
		t.Error("the service survived")
	}
	if f.environment(t).GetVolume().GetDeleteAfter() == nil {
		t.Error("the volume is not being deleted")
	}
}

func TestApplyMovesAVolumeToAnotherService(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	f.apply(t, volumeFile(testVolumeSize, volumeService("a", ""), volumeService("z", fileMount)))
	moved := volumeFile(testVolumeSize, volumeService("a", fileMount), volumeService("z", ""))
	// The cluster still runs z with the volume, so a cannot start with it yet.
	f.wantPlanError(t, moved, "a", errVolumeHeld, "z runs with it")

	f.apply(t, volumeFile(testVolumeSize, volumeService("a", ""), volumeService("z", "")))
	f.useFileService(t, "z")
	f.finishRollouts(t)
	f.apply(t, moved)
	if user := f.attachedTo(t); user != "a" {
		t.Errorf("the volume is attached to %q, want a", user)
	}
}

func TestApplyGivesAVolumeToAServiceThatReplacesItsUser(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	f.apply(t, volumeFile(testVolumeSize, volumeService("z", fileMount)))
	f.apply(t, volumeFile(testVolumeSize, volumeService("a", fileMount)))
	if user := f.attachedTo(t); user != "a" {
		t.Errorf("the volume is attached to %q, want a", user)
	}
}

func TestPlanRefusesAVolumeAServiceOutsideTheFileUses(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.prepareApply(t)
	f.exec(t, "UPDATE resources SET partial = $2 WHERE id = $1", f.volumeID, testPartial)
	f.attach(t)
	f.wantPlanError(t, volumeFile(0, volumeService(fileRival, "")), testVolumeSlug, errVolumeInUse, "svc uses pgdata")
	f.wantPlanError(
		t, volumeFile(testVolumeSize, volumeService(fileRival, fileMount)), fileRival, errVolumeTaken, "svc has it",
	)
}

func TestImportingAServiceTakesItsVolumeFromTheFile(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		size  int
		mount string
		want  string
	}{
		"the file mounts it":       {size: testVolumeSize, mount: fileMount, want: planSvc},
		"the file leaves it out":   {},
		"the file keeps it unused": {size: testVolumeSize},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.prepareApply(t)
			f.attach(t)
			file := volumeFile(test.size, volumeService(planSvc, test.mount))
			imported := operation(t, f.plan(t, file), planSvc)
			warned := strings.Contains(strings.Join(imported.GetWarnings(), " "), "detaches the volume pgdata")
			if warned != (test.mount == "") || imported.GetDestructive() != warned {
				t.Errorf("import = %v, want it destructive with a warning only without the volume", imported)
			}
			f.apply(t, file)
			if user := f.attachedTo(t); user != test.want {
				t.Errorf("the volume is attached to %q, want %q", user, test.want)
			}
			if f.environment(t).GetVolume().GetDeleteAfter() != nil {
				t.Error("the import deleted the volume")
			}
		})
	}
}

func TestApplyDeploysToTheClusterThatHoldsTheVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	f.apply(t, volumeFile(testVolumeSize, volumeService(fileDatabase, "")))
	f.exec(t, "UPDATE clusters SET is_default = false WHERE id = $1", f.clusterID)
	f.exec(t, "UPDATE clusters SET is_default = true WHERE id = $1", f.otherCluster)
	file := volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount))
	f.apply(t, file)
	f.useFileService(t, fileDatabase)
	f.runsOnlyIn(t, f.clusterID, f.volumeID)

	f.exec(t, "UPDATE clusters SET is_active = false WHERE id = $1", f.clusterID)
	f.wantPlanError(t, strings.Replace(file, "1.27", "1.28", 1), fileDatabase, errVolumeCluster, "us-ca-1")
	built := strings.Replace(file, "image: nginx:1.27", "dockerfile: "+applyBuildDockerfile, 1)
	f.wantPlanError(t, built, fileDatabase, errVolumeCluster, "us-ca-1")
}

func TestPlanChecksTheRoomOnTheVolumesNode(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	file := volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount))
	f.apply(t, file)
	f.useFileService(t, fileDatabase)
	f.reportReplica(t, locoControllerV1.ReplicaServing)
	f.reportRoom(t, 1000, 100)
	f.wantPlanError(t, strings.Replace(file, "cpu: 100m", "cpu: 400m", 1), fileDatabase, errNoRoom, "us-ca-1")
	f.apply(t, strings.Replace(file, "cpu: 100m", "cpu: 200m", 1))
}

func TestPlanRefusesAnImageThatKeepsFilesInsideTheVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	server := newPlanServer(f.deployFixture)
	server.resolver = &fakeResolver{digest: testDigest, volumes: []string{testVolumePath + "/data"}}
	planned, err := server.Plan(f.as(t, genDb.ScopeAdmin), &planv1.PlanRequest{
		File: []byte(
			volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount)),
		),
		EnvironmentId: f.envID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	errs := planned.GetErrors()
	if len(errs) != 1 || !strings.Contains(errs[0].GetMessage(), testVolumePath+"/data") {
		t.Errorf("plan errors = %v, want the image's folder refused", errs)
	}
}

func TestApplyGivesAPreviewItsOwnVolumeWithoutARetention(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	file := volumeFile(testVolumeSize, volumeService(fileDatabase, fileMount))
	f.apply(t, file)
	preview := f.addPreview(t, f.envID, "pr-7", time.Now().Add(time.Hour))
	if _, err := f.tryApply(t, file, preview); err != nil {
		t.Fatalf("apply in the preview: %v", err)
	}
	if count := f.disks(t); count != 2 {
		t.Fatalf("the clusters keep %d disks, want one for each environment", count)
	}
	if _, err := f.tryApply(t, volumeFile(0, volumeService(fileDatabase, "")), preview); err != nil {
		t.Fatalf("drop the volume in the preview: %v", err)
	}
	f.finishRollouts(t)
	if err := NewVolumeSweeper(f.pool, nil).Run(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if f.disks(t) != 1 {
		t.Error("the preview keeps the dropped volume after the version that used it stopped")
	}
	if f.environment(t).GetVolume().GetDeleteAfter() != nil {
		t.Error("the preview deleted its base environment's volume")
	}
}

func TestLocoYAMLTakesOverARestoredVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE clusters SET volume_backups = true")
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: testBackups()})
	restored, err := f.restore(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.volumeID = restored
	want := f.environment(t).GetSpec().GetVolume().GetRestoreFrom()
	file := func(sizeGiB int) string {
		return planFileHeader + volumeService(fileDatabase, "") +
			fmt.Sprintf("volumes:\n  restored: { region: us-ca-1, size: %dGi }\n", sizeGiB)
	}
	for _, size := range []int{testVolumeSize, testVolumeSize + 1} {
		if _, err = f.tryApply(t, file(size), uuid.Nil); err != nil {
			t.Fatalf("apply %d GiB: %v", size, err)
		}
		f.wantNoChanges(t, file(size))
		if got := f.environment(t).GetSpec().GetVolume().GetRestoreFrom(); want == nil || !proto.Equal(got, want) {
			t.Fatalf("restore_from = %v after %d GiB, want %v", got, size, want)
		}
	}
}

func TestAPreviewKeepsADroppedVolumeUntilItsRestoreHasEnded(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	file := volumeFile(testVolumeSize, volumeService(fileDatabase, ""))
	f.apply(t, file)
	preview := f.addPreview(t, f.envID, "pr-8", time.Now().Add(time.Hour))
	if _, err := f.tryApply(t, file, preview); err != nil {
		t.Fatalf("apply in the preview: %v", err)
	}
	f.envID = preview
	f.exec(t, "UPDATE clusters SET volume_backups = true")
	report, err := protojson.Marshal(testBackups())
	if err != nil {
		t.Fatal(err)
	}
	reportBackups := func(volumeID uuid.UUID) {
		f.exec(t, "INSERT INTO volume_backups (resource_id, environment_id, report) VALUES ($1, $2, $3)",
			volumeID, preview, report)
	}
	reportBackups(f.volumeID)
	restored, err := f.restore(t, nil)
	if err != nil {
		t.Fatalf("restore in the preview: %v", err)
	}
	disks := f.disks(t)

	if _, err = f.tryApply(t, volumeFile(0, volumeService(fileDatabase, "")), preview); err != nil {
		t.Fatalf("drop the volume in the preview: %v", err)
	}
	sweep := func() {
		if sweepErr := NewVolumeSweeper(f.pool, nil).Run(t.Context()); sweepErr != nil {
			t.Fatalf("sweep: %v", sweepErr)
		}
	}
	sweep()
	if got := f.disks(t); got != disks {
		t.Fatalf("disks = %d, want %d while a volume waits for a backup of the dropped one", got, disks)
	}
	reportBackups(restored)
	sweep()
	if got := f.disks(t); got != disks-1 {
		t.Errorf("disks = %d after the restore, want %d", got, disks-1)
	}
}

func TestApplyDeploysABuiltServiceWithItsVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	service := strings.Replace(
		volumeService(applyWorker, fileMount),
		"image: nginx:1.27",
		"dockerfile: "+applyBuildDockerfile,
		1,
	)
	file := volumeFile(testVolumeSize, service)
	if _, err := applyProvision(t, f.deployFixture, file, []string{applyWorker}, nil); err != nil {
		t.Fatalf("provision: %v", err)
	}
	buildID := f.addSucceededBuild(t, applyWorker, applyBuildDockerfile, defaultBuildContext)
	f.exec(t, "UPDATE builds SET image_volumes = '{}' WHERE id = $1", buildID)
	if _, err := applyBuilds(t, f.deployFixture, file, map[string]string{applyWorker: buildID.String()}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	volume, _ := f.resourceByName(t, testVolumeSlug)
	f.volumeID = volume.ID
	f.useFileService(t, applyWorker)
	f.wantPlacedVolume(t)

	f.wantNoChanges(t, file)
}

func TestPlanRefusesAVolumeWhereTheRegionHasNoStorage(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	f.exec(t, "UPDATE clusters SET volumes = false")
	f.wantPlanError(
		t, volumeFile(testVolumeSize, volumeService(fileRival, "")), testVolumeSlug,
		configplan.ErrVolumeNoStorage, "us-ca-1",
	)
}

func TestApplyRefusesAVolumePastTheOrganizationsLimit(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	f.limitStorage(t, testVolumeSize-1)
	_, err := f.tryApply(t, volumeFile(testVolumeSize, volumeService(fileRival, "")), uuid.Nil)
	wantDetail(t, err, connect.CodeResourceExhausted, "LOCO_LIMIT_VOLUME_STORAGE_GIB")
	if f.hasResource(t, testVolumeSlug) || f.hasResource(t, fileRival) {
		t.Error("the refused apply created something")
	}
}

func TestLocoYAMLTakesOverAServiceWithAVolumeAndItsVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.prepareApply(t)
	f.attach(t)
	for _, id := range []uuid.UUID{f.resourceID, f.volumeID} {
		if _, err := f.resources.TransferPartial(f.as(t, genDb.ScopeAdmin), &resourcev1.TransferPartialRequest{
			ResourceId: id.String(), Partial: testPartial,
		}); err != nil {
			t.Fatalf("transfer: %v", err)
		}
	}
	if user := f.attachedTo(t); user != planSvc {
		t.Errorf("the volume is attached to %q after the transfer, want svc", user)
	}
	if _, err := f.deployMount(t, f.mountAt("/data")); !errors.Is(err, errVolumeManaged) {
		t.Errorf("change the volume of a managed service = %v, want %v", err, errVolumeManaged)
	}
}

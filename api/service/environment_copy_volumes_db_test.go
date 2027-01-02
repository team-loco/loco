package service

import (
	"context"
	"slices"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/limits"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const volumesOfEnvironment = "SELECT count(*) FROM resource_environments re " +
	"JOIN resources r ON r.id = re.resource_id WHERE re.environment_id = $1 AND r.type = 'volume'"

// copyOf creates an environment of the workspace as a copy of source.
func (f *volumeFixture) copyOf(ctx context.Context, workspaceID, source uuid.UUID) (uuid.UUID, error) {
	server := NewEnvironmentServer(f.pool, f.queries, f.provider, limits.Defaults(), nil, f.resources.placer)
	created, err := server.CreateEnvironment(ctx, &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: workspaceID.String(), Name: copyEnvironment, SourceEnvironmentId: new(source.String()),
	})
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.MustParse(created.GetEnvironmentId()), nil
}

// addServiceWithVolume stores a service that uses a new volume of the region in the workspace's default environment.
func (f *volumeFixture) addServiceWithVolume(
	t *testing.T, workspaceID uuid.UUID, name, region string, sizeGiB int32,
) {
	t.Helper()
	environmentID := f.tenant.defaultEnvironment(t, workspaceID)
	serviceID := f.tenant.resource(t, workspaceID, name, &resourcev1.ServiceSpec{
		Routing: &resourcev1.RoutingConfig{Port: new(int32(8080))},
	})
	volume, err := f.resources.CreateResource(f.tenant.owner(t), &resourcev1.CreateResourceRequest{
		WorkspaceId: workspaceID.String(), Name: name + "-volume", Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
		EnvironmentId: environmentID.String(),
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{
			Volume: &deploymentv1.VolumeSpec{Region: region, SizeGib: sizeGiB},
		}},
	})
	if err != nil {
		t.Fatalf("create the volume of %s: %v", name, err)
	}
	run := imageRun(nil)
	run.Volume = &deploymentv1.VolumeMount{VolumeId: volume.GetResourceId(), Path: testVolumePath}
	if err = recordRunSettings(t.Context(), f.queries, serviceID, environmentID, run); err != nil {
		t.Fatalf("attach the volume of %s: %v", name, err)
	}
}

func TestACopiedEnvironmentGetsItsOwnEmptyVolumes(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	restored, err := f.restore(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.volumeID = restored
	f.attach(t)
	service, serviceMount := f.resourceID, f.mount()
	// The fixture's first volume has no user.
	files, err := f.createVolume(t, "files", 3, f.envID)
	if err != nil {
		t.Fatal(err)
	}
	f.volumeID = files
	f.useJob(t, testJobSpec())
	if err = f.deployJob(t, f.mount()); err != nil {
		t.Fatal(err)
	}
	job, jobMount, source := f.resourceID, f.mount(), f.envID
	before := f.settingsIn(t, source)

	recorded := f.auditSeq(t)
	copied, err := f.copyOf(f.tenant.owner(t), f.workspaceID(t), source)
	if err != nil {
		t.Fatalf("copy the environment: %v", err)
	}
	f.wantRecorded(t, environmentv1connect.EnvironmentServiceCreateEnvironmentProcedure, recorded,
		audit.DeploymentRequested, audit.DeploymentRequested, audit.EnvironmentCreated)

	if n := countRows(t, f.pool, volumesOfEnvironment, copied); n != 2 {
		t.Errorf("the copy has %d volumes, want those the service and the job use", n)
	}
	for _, want := range []struct {
		resourceID uuid.UUID
		mount      *deploymentv1.VolumeMount
		user       string
		size       int32
	}{
		{service, serviceMount, planSvc, testVolumeSize},
		{job, jobMount, applyJob, 3},
	} {
		f.volumeID = uuid.MustParse(want.mount.GetVolumeId())
		for _, environmentID := range []uuid.UUID{source, copied} {
			f.envID = environmentID
			if mount := storedRunOf(t, f.deployFixture, want.resourceID, environmentID).GetVolume(); !proto.Equal(
				mount, want.mount,
			) {
				t.Errorf("mount of %s in %s = %v, want %v", want.user, environmentID, mount, want.mount)
			}
			if user := f.attachedTo(t); user != want.user {
				t.Errorf("the volume in %s is used by %q, want %q", environmentID, user, want.user)
			}
		}
		spec := f.environment(t).GetSpec().GetVolume()
		if empty := (&deploymentv1.VolumeSpec{Region: testRegion, SizeGib: want.size}); !proto.Equal(spec, empty) {
			t.Errorf("volume of %s in the copy = %v, want %v", want.user, spec, empty)
		}
		if from := f.placedVolumeSpec(t, f.clusterID).RestoreFrom; from != nil {
			t.Errorf("the disk of %s in the copy starts from %+v, want it empty", want.user, from)
		}
	}
	if after := f.settingsIn(t, source); after != before {
		t.Errorf("settings and deployments in the source = %v, want %v as before", after, before)
	}
	f.resourceID = service
	if err = f.deployStoredIn(t, copied); err != nil {
		t.Errorf("deploy the service in the copy: %v", err)
	}
}

func TestAnEnvironmentWhoseVolumesDoNotAllFitIsNotCopied(t *testing.T) {
	t.Parallel()
	// The source has two volumes of 10 GiB, which hold 20 GiB of the organization's storage.
	for name, test := range map[string]struct {
		prepare func(t *testing.T, f *volumeFixture)
		code    connect.Code
		detail  string
	}{
		"the region has room for one": {
			prepare: func(t *testing.T, f *volumeFixture) {
				t.Helper()
				f.reportServers(t, 2*testVolumeSize, testVolumeSize+5)
			},
			code: connect.CodeFailedPrecondition, detail: "has room for 5 GiB more, and this needs 10 GiB",
		},
		"the organization has storage for one": {
			prepare: func(t *testing.T, f *volumeFixture) {
				t.Helper()
				limits.VolumeStorageGiB.Set(f.resources.placer.counts, 3*testVolumeSize+5)
			},
			code: connect.CodeResourceExhausted, detail: limits.VolumeStorageGiB.Env,
		},
		"the largest volume is smaller": {
			prepare: func(t *testing.T, f *volumeFixture) {
				t.Helper()
				limits.MaxVolumeSizeGiB.Set(f.resources.placer.counts, testVolumeSize-1)
			},
			code: connect.CodeResourceExhausted, detail: limits.MaxVolumeSizeGiB.Env,
		},
		"the region has no storage": {
			prepare: func(t *testing.T, f *volumeFixture) {
				t.Helper()
				f.exec(t, "UPDATE clusters SET volumes = false")
			},
			code: connect.CodeFailedPrecondition, detail: "no storage for volumes",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.attach(t)
			f.addServiceWithVolume(t, f.workspaceID(t), "orders", testRegion, testVolumeSize)
			test.prepare(t, f)
			const everything = "SELECT (SELECT count(*) FROM environments) + (SELECT count(*) FROM resource_environments) + " +
				"(SELECT count(*) FROM placements) + (SELECT count(*) FROM volume_mounts) + (SELECT count(*) FROM audit_log)"
			before := countRows(t, f.pool, everything)
			_, err := f.copyOf(f.tenant.owner(t), f.workspaceID(t), f.envID)
			wantDetail(t, err, test.code, test.detail)
			if after := countRows(t, f.pool, everything); after != before {
				t.Errorf("the refused copy left %d rows", after-before)
			}
		})
	}
}

func TestConcurrentCopiesCountEachOthersVolumes(t *testing.T) {
	t.Parallel()
	const copies, volumes, size = 4, 2, 5
	const held = testVolumeSize + copies*volumes*size
	for name, test := range map[string]struct {
		// leave leaves room for one copy and a half beside the volumes that exist.
		leave func(t *testing.T, f *volumeFixture)
		code  connect.Code
	}{
		"in the region": {
			leave: func(t *testing.T, f *volumeFixture) {
				t.Helper()
				f.reportServers(t, held, volumes*size+size)
			},
			code: connect.CodeFailedPrecondition,
		},
		"in the organization's volume storage": {
			leave: func(t *testing.T, f *volumeFixture) {
				t.Helper()
				limits.VolumeStorageGiB.Set(f.resources.placer.counts, held+volumes*size+size)
			},
			code: connect.CodeResourceExhausted,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			// A workspace's own copies queue on its environments, so each one is in a workspace of its own.
			workspaces := make([]uuid.UUID, copies)
			sources := make([]uuid.UUID, copies)
			for i := range workspaces {
				workspaces[i] = f.tenant.workspace(t, "racer-"+string(rune('a'+i)))
				sources[i] = f.tenant.defaultEnvironment(t, workspaces[i])
				for j := range volumes {
					f.addServiceWithVolume(t, workspaces[i], "service-"+string(rune('a'+j)), testRegion, size)
				}
			}
			test.leave(t, f)

			ctx := f.tenant.owner(t)
			var group sync.WaitGroup
			created, errs := make([]uuid.UUID, copies), make([]error, copies)
			for i := range workspaces {
				group.Go(func() { created[i], errs[i] = f.copyOf(ctx, workspaces[i], sources[i]) })
			}
			group.Wait()
			for _, err := range errs {
				if err != nil {
					wantCode(t, err, test.code)
				}
			}
			created = slices.DeleteFunc(created, func(id uuid.UUID) bool { return id == uuid.Nil })
			if len(created) != 1 {
				t.Fatalf("%d copies created, want the one that fits", len(created))
			}
			if n := countRows(t, f.pool, volumesOfEnvironment, created[0]); n != volumes {
				t.Errorf("the copy has %d volumes, want %d", n, volumes)
			}
			const all = "SELECT count(*) FROM environments WHERE slug = $1"
			if n := countRows(t, f.pool, all, copyEnvironment); n != 1 {
				t.Errorf("%d environments created, want 1", n)
			}
		})
	}
}

func TestConcurrentCopiesWithVolumesInTwoRegionsAllSucceed(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "INSERT INTO regions VALUES ($1) ON CONFLICT DO NOTHING", otherRegion)
	f.exec(t, "UPDATE clusters SET region = $2 WHERE id = $1", f.otherCluster, otherRegion)
	f.markClustersHealthy(t)
	workspaces := make([]uuid.UUID, 6)
	sources := make([]uuid.UUID, len(workspaces))
	for i := range workspaces {
		workspaces[i] = f.tenant.workspace(t, "racer-"+string(rune('a'+i)))
		sources[i] = f.tenant.defaultEnvironment(t, workspaces[i])
		// Every other workspace has its volumes in the opposite order.
		regions := []string{testRegion, otherRegion, testRegion, otherRegion}
		for j := range regions {
			f.addServiceWithVolume(t, workspaces[i], "service-"+string(rune('a'+j)), regions[(i+j)%len(regions)], 1)
		}
	}
	ctx := f.tenant.owner(t)
	var group sync.WaitGroup
	errs := make([]error, len(workspaces))
	for i := range workspaces {
		group.Go(func() { _, errs[i] = f.copyOf(ctx, workspaces[i], sources[i]) })
	}
	group.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("copy %d: %v", i, err)
		}
	}
}

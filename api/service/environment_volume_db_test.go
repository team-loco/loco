package service

import (
	"maps"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	"github.com/team-loco/loco/gen/go/loco/plan/v1/planv1connect"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
)

// addTo adds the fixture's service to the environment with its settings of the fixture's environment.
func (f *volumeFixture) addTo(t *testing.T, environmentID uuid.UUID) error {
	t.Helper()
	server := NewEnvironmentServer(f.pool, f.queries, f.provider, limits.Defaults(), nil, f.resources.placer)
	_, err := server.AddResource(f.tenant.owner(t), &environmentv1.AddResourceRequest{
		EnvironmentId: environmentID.String(), ResourceId: f.resourceID.String(), SourceEnvironmentId: f.envID.String(),
	})
	return err
}

func (f *volumeFixture) deployStoredIn(t *testing.T, environmentID uuid.UUID) error {
	t.Helper()
	_, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: environmentID.String(),
	}, f.workspaceReadScopes(t)...)
	return err
}

// settingsIn counts the services, jobs and volumes with settings in the environment, and its deployments.
func (f *volumeFixture) settingsIn(t *testing.T, environmentID uuid.UUID) [2]int {
	t.Helper()
	var counts [2]int
	const count = "SELECT (SELECT count(*) FROM resource_environments WHERE environment_id = $1), " +
		"(SELECT count(*) FROM deployment_requests WHERE environment_id = $1)"
	if err := f.pool.QueryRow(t.Context(), count, environmentID).Scan(&counts[0], &counts[1]); err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestAnAddedServiceGetsItsOwnEmptyVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.attach(t)
	if err := f.grow(t, testVolumeSize+2, f.environment(t).GetRevision()); err != nil {
		t.Fatal(err)
	}
	staging := f.addStagingEnvironment(t)
	if err := f.addTo(t, staging); err != nil {
		t.Fatalf("add the service to staging: %v", err)
	}
	if mount := storedRunOf(t, f.deployFixture, f.resourceID, staging).GetVolume(); !proto.Equal(mount, f.mount()) {
		t.Errorf("mount in staging = %v, want %v", mount, f.mount())
	}
	if err := f.deployStoredIn(t, staging); err != nil {
		t.Fatalf("deploy in staging: %v", err)
	}
	for _, environmentID := range []uuid.UUID{f.envID, staging} {
		f.envID = environmentID
		if user := f.attachedTo(t); user != planSvc {
			t.Errorf("the volume of %s is used by %q, want the service", environmentID, user)
		}
		if size := f.placedSize(t, f.clusterID); size != "12Gi" {
			t.Errorf("the volume of %s has %s, want 12Gi", environmentID, size)
		}
	}
}

func TestAServiceNotAddedForItsVolumeLeavesNothing(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		prepare func(t *testing.T, f *volumeFixture, staging uuid.UUID)
		code    connect.Code
		detail  string
	}{
		"the region has no storage": {
			prepare: func(t *testing.T, f *volumeFixture, _ uuid.UUID) {
				t.Helper()
				f.exec(t, "UPDATE clusters SET volumes = false")
			},
			code: connect.CodeFailedPrecondition, detail: "no storage for volumes",
		},
		"the region has no room": {
			prepare: func(t *testing.T, f *volumeFixture, _ uuid.UUID) {
				t.Helper()
				f.exec(t, "UPDATE clusters SET volume_largest_free_bytes = 1")
			},
			code: connect.CodeFailedPrecondition, detail: "GiB",
		},
		"the organization's volume storage is used up": {
			prepare: func(t *testing.T, f *volumeFixture, _ uuid.UUID) {
				t.Helper()
				limits.VolumeStorageGiB.Set(f.resources.placer.counts, testVolumeSize+1)
			},
			code: connect.CodeResourceExhausted, detail: "LOCO_LIMIT_VOLUME_STORAGE_GIB",
		},
		"staging's volume is being deleted": {
			prepare: func(t *testing.T, f *volumeFixture, staging uuid.UUID) {
				t.Helper()
				f.leaveVolumeIn(t, staging)
				f.exec(t, "UPDATE resource_environments SET volume_delete_after = now() + interval '1 day' "+
					"WHERE resource_id = $1 AND environment_id = $2", f.volumeID, staging)
			},
			code: connect.CodeFailedPrecondition, detail: "restore it first",
		},
		"staging's volume is in another region": {
			prepare: func(t *testing.T, f *volumeFixture, staging uuid.UUID) {
				t.Helper()
				f.leaveVolumeIn(t, staging)
				f.exec(t, "UPDATE resource_environments SET spec = jsonb_set(spec, '{region}', to_jsonb($3::text)) "+
					"WHERE resource_id = $1 AND environment_id = $2", f.volumeID, staging, otherRegion)
				f.exec(t, "UPDATE placements SET region = $3, cluster_id = $4 WHERE resource_id = $1 AND environment_id = $2",
					f.volumeID, staging, otherRegion, f.otherCluster)
			},
			code: connect.CodeFailedPrecondition, detail: testVolumeSlug + " is in " + otherRegion,
		},
		"another service uses staging's volume": {
			prepare: func(t *testing.T, f *volumeFixture, staging uuid.UUID) {
				t.Helper()
				f.leaveVolumeIn(t, staging)
				rival := f.addService(t, "rival")
				f.exec(t, "INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version) "+
					"SELECT resource_id, $2, workspace_id, spec, spec_version FROM resource_environments WHERE resource_id = $1",
					rival, staging)
				f.exec(t, "INSERT INTO volume_mounts (resource_id, environment_id, volume_id) VALUES ($1, $2, $3)",
					rival, staging, f.volumeID)
			},
			code: connect.CodeFailedPrecondition, detail: "another service or job uses the volume",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.attach(t)
			staging := f.addStagingEnvironment(t)
			test.prepare(t, f, staging)
			before := f.settingsIn(t, staging)
			wantDetail(t, f.addTo(t, staging), test.code, test.detail)
			if after := f.settingsIn(t, staging); after != before {
				t.Errorf("settings and deployments in staging = %v, want %v as before", after, before)
			}
		})
	}
}

// leaveVolumeIn gives the environment the volume and takes its service away again.
func (f *volumeFixture) leaveVolumeIn(t *testing.T, environmentID uuid.UUID) {
	t.Helper()
	if err := f.addTo(t, environmentID); err != nil {
		t.Fatalf("add the service: %v", err)
	}
	if _, err := f.queries.DeleteResourceEnvironment(t.Context(), genDb.DeleteResourceEnvironmentParams{
		ResourceID: f.resourceID, EnvironmentID: environmentID,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestADatabaseAddedAgainGetsItsVolumeAndPasswordBack(t *testing.T) {
	t.Parallel()
	f := newDatabaseFixture(t)
	if _, err := f.server.CreateDatabase(f.as(t, genDb.ScopeWrite), databaseRequest(f)); err != nil {
		t.Fatal(err)
	}
	f.useFileService(t, databaseName)
	volume, _ := f.resourceByName(t, databaseVolume)
	f.volumeID = volume.ID
	staging := f.addStagingEnvironment(t)
	copies := &copyFixture{deployFixture: f.deployFixture, provider: f.provider}
	production := copies.secrets(t, f.envID)

	if _, err := f.secrets.SetSecrets(f.tenant.owner(t), &secretv1.SetSecretsRequest{
		EnvironmentId: staging.String(), Values: map[string]string{databaseSecret: "staging-password"},
	}); err != nil {
		t.Fatal(err)
	}
	f.leaveVolumeIn(t, staging)
	deployments := f.settingsIn(t, staging)[1]
	if err := f.addTo(t, staging); err != nil {
		t.Fatalf("add the database again: %v", err)
	}
	if after := f.settingsIn(t, staging)[1]; after != deployments {
		t.Errorf("staging has %d deployments, want %d: its volume stays as it is", after, deployments)
	}
	attached, err := attachedVolume(t.Context(), f.queries, f.resourceID, staging)
	if err != nil || attached == nil || attached.VolumeID != f.volumeID {
		t.Errorf("volume in staging = %v, %v, want the one it had", attached, err)
	}
	if got := copies.secrets(t, staging)[databaseSecret]; got != "staging-password" {
		t.Error("staging's password changed")
	}
	if !maps.Equal(copies.secrets(t, f.envID), production) {
		t.Error("production's secrets changed")
	}
}

func TestADeployOfAnAddedServiceNamesItsMissingSecret(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.attach(t)
	f.exec(t, `UPDATE resource_environments SET run = run || '{"env": {"PASSWORD": "${{ secrets.DB_PASSWORD }}"}}' `+
		"WHERE resource_id = $1", f.resourceID)
	staging := f.addStagingEnvironment(t)
	if err := f.addTo(t, staging); err != nil {
		t.Fatal(err)
	}
	wantDetail(t, f.deployStoredIn(t, staging), connect.CodeFailedPrecondition, "DB_PASSWORD")
}

func TestAnAddedJobGetsItsOwnVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.useJob(t, testJobSpec())
	if err := f.deployJob(t, f.mount()); err != nil {
		t.Fatal(err)
	}
	staging := f.addStagingEnvironment(t)
	if err := f.addTo(t, staging); err != nil {
		t.Fatalf("add the job to staging: %v", err)
	}
	f.envID = staging
	if user := f.attachedTo(t); user != "backup" {
		t.Errorf("staging's volume is used by %q, want the job", user)
	}
	if err := f.deployJob(t, nil); err != nil {
		t.Errorf("deploy the job in staging: %v", err)
	}
}

// auditSeq is the newest record of the audit log.
func (f *deployFixture) auditSeq(t *testing.T) int64 {
	t.Helper()
	var seq int64
	if err := f.pool.QueryRow(t.Context(), "SELECT max(seq) FROM audit_log").Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

// wantRecorded checks the actions recorded after seq, and that the procedure declares each.
func (f *deployFixture) wantRecorded(t *testing.T, procedure string, seq int64, want ...string) {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), "SELECT action FROM audit_log WHERE seq > $1 ORDER BY seq", seq)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recorded, want) {
		t.Errorf("recorded %q, want %q", recorded, want)
	}
	for _, action := range recorded {
		if !audit.Declares(procedure, action) {
			t.Errorf("%s does not declare %s", procedure, action)
		}
	}
}

func TestAddResourceDeclaresWhatItRecords(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.attach(t)
	staging := f.addStagingEnvironment(t)
	before := f.auditSeq(t)
	if err := f.addTo(t, staging); err != nil {
		t.Fatal(err)
	}
	f.wantRecorded(t, environmentv1connect.EnvironmentServiceAddResourceProcedure, before,
		audit.DeploymentRequested, audit.ResourceUpdated)
}

func TestApplyDeclaresAVolumesDeletion(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		preview bool
		want    string
	}{
		"kept for 48 hours": {want: audit.VolumeDeleteScheduled},
		"of a preview":      {preview: true, want: audit.VolumeDeleted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeApplyFixture(t)
			environmentID := f.envID
			if test.preview {
				environmentID = f.addPreview(t, f.envID, "pr-7", time.Now().Add(time.Hour))
			}
			for _, size := range []int{testVolumeSize, 0} {
				before := f.auditSeq(t)
				if _, err := f.tryApply(
					t,
					volumeFile(size, volumeService(fileDatabase, "")),
					environmentID,
				); err != nil {
					t.Fatal(err)
				}
				if size == 0 {
					f.wantRecorded(t, planv1connect.PlanServiceApplyProcedure, before, test.want)
				}
			}
		})
	}
}

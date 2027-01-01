package service

import (
	"encoding/json"
	"errors"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	secondRegion  = "us-tx-1"
	twoRegionSpec = `{"routing":{"port":8080},"regions":{` +
		`"us-ca-1":{"enabled":true,"cpu":"100m","memory":"64Mi","minReplicas":2,"maxReplicas":2},` +
		`"us-tx-1":{"enabled":true,"cpu":"100m","memory":"64Mi","minReplicas":2,"maxReplicas":2}}}`
)

// newTwoRegionVolumeFixture is the volume fixture with its second cluster alone in another region.
func newTwoRegionVolumeFixture(t *testing.T) *volumeFixture {
	t.Helper()
	f := newVolumeFixture(t)
	dbtest.SeedRegion(t, f.pool, secondRegion)
	f.exec(t, "UPDATE clusters SET region = $2, is_default = true WHERE id = $1", f.otherCluster, secondRegion)
	f.markClustersHealthy(t)
	return f
}

// attachRequest attaches the volume and runs the service once in the region.
func (f *volumeFixture) attachRequest(
	t *testing.T, mount *deploymentv1.VolumeMount, region string,
) *resourcev1.UpdateResourceRequest {
	t.Helper()
	config := testResourceConfiguration(t, f.queries, f.resourceID, f.envID)
	run := imageRun(nil)
	run.Volume = mount
	return &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Revision: config.Revision, RunRevision: config.RunRevision, Run: run,
		Regions: &resourcev1.RegionTargets{Targets: map[string]*resourcev1.RegionTarget{
			region: {
				Enabled: true, Cpu: testRegionCPU, Memory: testRegionMemory, MinReplicas: 1, MaxReplicas: 1,
			},
		}},
	}
}

func (f *volumeFixture) update(t *testing.T, req *resourcev1.UpdateResourceRequest, volumes ...uuid.UUID) error {
	t.Helper()
	if err := protovalidate.Validate(req); err != nil {
		return err
	}
	scopes := []genDb.EntityScope{f.volumeScope()}
	for _, id := range volumes {
		scopes = append(scopes, genDb.EntityScope{
			EntityType: genDb.EntityTypeResource, EntityID: id, Scope: genDb.ScopeWrite,
		})
	}
	return updateAs(t, f.deployFixture, req, scopes...)
}

// stored is everything an update of the resource can change, as text.
func (f *volumeFixture) stored(t *testing.T) string {
	t.Helper()
	var stored string
	if err := f.pool.QueryRow(t.Context(), `SELECT jsonb_build_object(
	'settings', (SELECT jsonb_agg(to_jsonb(re) ORDER BY re.environment_id) FROM resource_environments re
		WHERE re.resource_id = $1),
	'placements', (SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM placements p WHERE p.resource_id = $1),
	'deployments', (SELECT count(*) FROM deployments WHERE resource_id = $1),
	'mounts', (SELECT jsonb_agg(to_jsonb(m) ORDER BY m.volume_id) FROM volume_mounts m))::text`,
		f.resourceID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

// runsOnlyIn checks that the resource's one placement is on the cluster with the volume mounted.
func (f *volumeFixture) runsOnlyIn(t *testing.T, clusterID, volumeID uuid.UUID) {
	t.Helper()
	placements, err := f.queries.ListResourceEnvironmentPlacements(
		t.Context(),
		genDb.ListResourceEnvironmentPlacementsParams{ResourceID: f.resourceID, EnvironmentID: f.envID},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(placements) != 1 || placements[0].ClusterID != clusterID {
		t.Fatalf("placements = %+v, want one on %s", placements, clusterID)
	}
	var payload locoControllerV1.PlacementPayload
	if err = json.Unmarshal(f.placement(t, clusterID).DesiredSpec, &payload); err != nil {
		t.Fatal(err)
	}
	if mounted := payload.AppSpec.VolumeMount(); mounted == nil || mounted.VolumeID != volumeID.String() {
		t.Fatalf("placed volume = %+v, want %s", mounted, volumeID)
	}
}

func TestAttachingMovesAServiceToTheVolumeInOneRollout(t *testing.T) {
	t.Parallel()
	f := newTwoRegionVolumeFixture(t)
	seedDeployment(t, f.deployFixture, twoRegionSpec)
	if _, err := f.deployMount(t, nil); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)

	rival := f.addService(t, "rival")
	before := f.stored(t)
	staleRun := f.attachRequest(t, f.mount(), testRegion)
	staleRun.RunRevision--
	staleRegions := f.attachRequest(t, f.mount(), testRegion)
	staleRegions.Revision--
	for name, test := range map[string]struct {
		req  *resourcev1.UpdateResourceRequest
		want error
	}{
		"stale run settings":   {staleRun, errRunRevisionMoved},
		"stale regions":        {staleRegions, errResourceRevisionMoved},
		"the wrong region":     {f.attachRequest(t, f.mount(), secondRegion), errVolumeRegion},
		"regions with no move": {f.attachRequest(t, nil, testRegion), nil},
	} {
		err := f.update(t, test.req)
		if err == nil || test.want != nil && !errors.Is(err, test.want) {
			t.Errorf("%s = %v, want it refused with %v", name, err, test.want)
		}
		if after := f.stored(t); after != before {
			t.Errorf("%s changed the service from\n%s\nto\n%s", name, before, after)
		}
	}
	f.exec(t, "INSERT INTO volume_mounts (resource_id, environment_id, volume_id) VALUES ($1, $2, $3)",
		rival, f.envID, f.volumeID)
	before = f.stored(t)
	if err := f.update(t, f.attachRequest(t, f.mount(), testRegion)); !errors.Is(err, errVolumeTaken) {
		t.Errorf("attach a volume in use = %v, want %v", err, errVolumeTaken)
	}
	if after := f.stored(t); after != before {
		t.Errorf("attaching a volume in use changed the service from\n%s\nto\n%s", before, after)
	}
	f.exec(t, "DELETE FROM volume_mounts WHERE resource_id = $1", rival)

	deployments := f.count(t, resourceDeploymentsQuery)
	if err := f.update(t, f.attachRequest(t, f.mount(), testRegion)); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if made := f.count(t, resourceDeploymentsQuery) - deployments; made != 1 {
		t.Errorf("the attach made %d deployments, want 1", made)
	}
	f.runsOnlyIn(t, f.clusterID, f.volumeID)
	targets, _ := regionTargets(t, f.deployFixture)
	if len(targets) != 1 || targets[testRegion].GetMaxReplicas() != 1 {
		t.Errorf("stored regions = %v, want one replica in %s", targets, testRegion)
	}
}

func TestAServiceSwitchesVolumesInOneSave(t *testing.T) {
	t.Parallel()
	for name, region := range map[string]string{"same region": testRegion, "other region": secondRegion} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newTwoRegionVolumeFixture(t)
			seedDeployment(t, f.deployFixture, sameRegionSpec)
			if _, err := f.deployMount(t, f.mount()); err != nil {
				t.Fatal(err)
			}
			f.finishRollouts(t)
			created, err := f.resources.CreateResource(f.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
				WorkspaceId: f.workspaceID(t).String(), Name: "new-files", EnvironmentId: f.envID.String(),
				Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
				Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{
					Volume: &deploymentv1.VolumeSpec{Region: region, SizeGib: testVolumeSize},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			second := uuid.MustParse(created.GetResourceId())
			mount := f.mount()
			mount.VolumeId = second.String()
			if region != testRegion {
				before := f.stored(t)
				req := f.attachRequest(t, mount, region)
				req.Regions = nil
				if err = f.update(t, req, second); !errors.Is(err, errVolumeRegion) {
					t.Errorf("switch without the move = %v, want %v", err, errVolumeRegion)
				}
				if after := f.stored(t); after != before {
					t.Errorf("the refused switch changed the service from\n%s\nto\n%s", before, after)
				}
			}
			if err = f.update(t, f.attachRequest(t, mount, region), second); err != nil {
				t.Fatalf("switch volumes: %v", err)
			}
			cluster := f.clusterID
			if region == secondRegion {
				cluster = f.otherCluster
			}
			f.runsOnlyIn(t, cluster, second)
			if user := f.attachedTo(t); user != "" {
				t.Errorf("the first volume is still used by %q", user)
			}
		})
	}
}

func TestAttachingMovesAJobToTheVolumeInOneVersion(t *testing.T) {
	t.Parallel()
	f := newTwoRegionVolumeFixture(t)
	spec := testJobSpec()
	spec.Regions = map[string]*resourcev1.RegionTarget{secondRegion: spec.GetRegions()[testRegion]}
	created, err := f.resources.CreateResource(f.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: f.workspaceID(t).String(), Name: "backup", Type: resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		EnvironmentId: f.envID.String(),
		Spec:          &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Job{Job: spec}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.resourceID = uuid.MustParse(created.GetResourceId())
	if _, err = deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{Job: &deploymentv1.JobDeploymentSpec{
			Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	request := func() *resourcev1.UpdateResourceRequest {
		req := f.attachRequest(t, f.mount(), testRegion)
		req.Regions, req.Job = nil, testJobSpec()
		return req
	}
	before := f.stored(t)
	stale := request()
	stale.RunRevision--
	if err = f.update(t, stale); !errors.Is(err, errRunRevisionMoved) {
		t.Errorf("attach with stale run settings = %v, want %v", err, errRunRevisionMoved)
	}
	if after := f.stored(t); after != before {
		t.Errorf("the refused attach changed the job from\n%s\nto\n%s", before, after)
	}
	if err = f.update(t, request()); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if count := f.count(t, resourceDeploymentsQuery); count != 2 {
		t.Errorf("the job has %d versions, want the first and one with the volume", count)
	}
	f.runsOnlyIn(t, f.clusterID, f.volumeID)
}

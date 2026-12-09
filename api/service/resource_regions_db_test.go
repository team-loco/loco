package service

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/workloadplatform"
	"google.golang.org/protobuf/proto"
)

const (
	regionResize = "resize"
	regionClear  = "clear"
)

func regionTargets(t *testing.T, f *deployFixture) (map[string]*resourcev1.RegionTarget, int64) {
	t.Helper()
	res, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := converter.DeserializeResourceSpec(
		testResourceConfiguration(t, f.queries, res.ID, f.envID).Spec,
		res.Type,
	)
	if err != nil {
		t.Fatal(err)
	}
	return spec.GetService().GetRegions(), testResourceConfiguration(t, f.queries, res.ID, f.envID).Revision
}

func updateResourceRegions(
	t *testing.T,
	f *deployFixture,
	targets map[string]*resourcev1.RegionTarget,
	revision int64,
) error {
	t.Helper()
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		BucketConfig{},
	)
	ctx := reqctx.WithPrincipal(
		t.Context(),
		reqctx.Principal{ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
			Scopes: []genDb.EntityScope{
				{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite},
			},
		},
	)
	_, err := server.UpdateResource(
		ctx,
		&resourcev1.UpdateResourceRequest{
			ResourceId:    f.resourceID.String(),
			EnvironmentId: f.envID.String(),
			Regions:       &resourcev1.RegionTargets{Targets: targets},
			Revision:      revision,
		},
	)
	return err
}

func prepareRegionUpdate(t *testing.T) *deployFixture {
	t.Helper()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatal(err)
	}
	dbtest.SeedRegion(t, f.pool, otherRegion)
	f.finishRollouts(t)
	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE clusters SET region=$2 WHERE id=$1`,
		f.otherCluster,
		otherRegion,
	); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestUpdateResourceRegionsAppliesAddChangeDisableAndRemove(t *testing.T) {
	t.Parallel()
	for _, action := range []string{regionResize, "off", "omit", regionClear} {
		t.Run(action, func(t *testing.T) {
			f := prepareRegionUpdate(t)
			identityBefore, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
			if err != nil {
				t.Fatal(err)
			}
			targets, revision := regionTargets(t, f)
			targets[otherRegion] = proto.CloneOf(targets[testRegion])
			if err := updateResourceRegions(t, f, targets, revision); err != nil {
				t.Fatal(err)
			}
			active := f.activeDeployments(t, f.envID)
			if len(active) != 2 {
				t.Fatalf("added deployments = %v", active)
			}
			if identityAfter, err := f.queries.GetResourceByID(
				t.Context(),
				f.resourceID,
			); err != nil ||
				!reflect.DeepEqual(identityAfter, identityBefore) {
				t.Fatalf("region edit changed shared identity: %v", err)
			}
			f.finishRollouts(t)
			targets, revision = regionTargets(t, f)
			switch action {
			case regionResize:
				targets[otherRegion].Cpu = biggerCPU
			case "off":
				targets[otherRegion].Enabled = false
			case "omit":
				delete(targets, otherRegion)
			case regionClear:
				targets = map[string]*resourcev1.RegionTarget{}
			}
			if err := updateResourceRegions(t, f, targets, revision); err != nil {
				t.Fatal(err)
			}
			stored, nextRevision := regionTargets(t, f)
			if nextRevision <= revision {
				t.Fatalf("revision = %d, previous %d", nextRevision, revision)
			}
			if len(stored) != len(targets) {
				t.Fatalf("stored regions = %v, want %v", stored, targets)
			}
			for name, target := range targets {
				if !proto.Equal(stored[name], target) {
					t.Fatalf("stored region %s = %v", name, stored[name])
				}
			}
			active = f.activeDeployments(t, f.envID)
			if action == regionResize {
				if len(active) != 2 {
					t.Fatalf("changed deployments = %v", active)
				}
				for _, d := range active {
					if d.Region == otherRegion {
						spec, err := converter.DeserializeDeploymentSpec(d.Spec, genDb.ResourceTypeService)
						if err != nil {
							t.Fatal(err)
						}
						if cpu := spec.GetService().GetRegions()[otherRegion].GetCpu(); cpu != biggerCPU {
							t.Fatalf("CPU = %s", cpu)
						}
					}
				}
			} else {
				want := 1
				if action == regionClear {
					want = 0
				}
				if len(active) != want {
					t.Fatalf("active deployments after %s = %v", action, active)
				}
				placement := f.placement(t, f.otherCluster)
				if !placement.DesiredDeleted {
					t.Fatal("removed region placement is still live")
				}
			}
			wantCode(t, updateResourceRegions(t, f, targets, revision), connect.CodeFailedPrecondition)
		})
	}
}

func TestUpdateResourceRegionsRefusesPartialAndInvalidSizing(t *testing.T) {
	t.Parallel()
	for _, test := range []string{"partial", "unknown", "offline"} {
		t.Run(test, func(t *testing.T) {
			f := prepareRegionUpdate(t)
			targets, revision := regionTargets(t, f)
			switch test {
			case "partial":
				if err := f.queries.SetResourcePartial(
					t.Context(),
					genDb.SetResourcePartialParams{ID: f.resourceID, Partial: new(planPartial)},
				); err != nil {
					t.Fatal(err)
				}
			case "unknown":
				targets["unknown"] = proto.CloneOf(targets[testRegion])
			case "offline":
				if _, err := f.pool.Exec(
					t.Context(),
					"UPDATE cluster_heartbeats SET health_status = 'unhealthy'",
				); err != nil {
					t.Fatal(err)
				}
			}
			wantCode(t, updateResourceRegions(t, f, targets, revision), connect.CodeFailedPrecondition)
			_, after := regionTargets(t, f)
			if after != revision {
				t.Fatalf("rejected update changed revision: %d", after)
			}
		})
	}
}

func TestUpdateResourceRegionsRejectsInvalidSizeOnAnyTarget(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		enabled bool
		mutate  func(*resourcev1.RegionTarget)
		want    error
	}{
		{"enabled cpu", true, func(r *resourcev1.RegionTarget) { r.Cpu = "bad-cpu" }, servicedefaults.ErrInvalidCPU},
		{"disabled cpu", false, func(r *resourcev1.RegionTarget) { r.Cpu = "bad-cpu" }, servicedefaults.ErrInvalidCPU},
		{
			"disabled memory", false,
			func(r *resourcev1.RegionTarget) { r.Memory = "bad-memory" }, servicedefaults.ErrInvalidMemory,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := prepareRegionUpdate(t)
			targets, revision := regionTargets(t, f)
			targets[testRegion].Enabled = test.enabled
			test.mutate(targets[testRegion])
			err := updateResourceRegions(t, f, targets, revision)
			wantCode(t, err, connect.CodeInvalidArgument)
			if !errors.Is(err, test.want) {
				t.Fatalf("err = %v, want %v", err, test.want)
			}
			_, after := regionTargets(t, f)
			if after != revision {
				t.Fatalf("rejected update changed revision: %d", after)
			}
		})
	}
}

func TestUpdateResourceRegionsAcceptsDisabledTargetWithoutSize(t *testing.T) {
	t.Parallel()
	f := prepareRegionUpdate(t)
	targets, revision := regionTargets(t, f)
	targets[otherRegion] = &resourcev1.RegionTarget{Enabled: false}
	if err := updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatalf("update with a disabled target without a size: %v", err)
	}
}

func TestUpdateResourceRegionsValidatesAndChangesOnlyTheRequestedEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	staging := f.deployToProductionAndStaging(t)
	stagingBefore := testResourceConfiguration(t, f.queries, f.resourceID, staging)
	f.finishRollouts(t)
	targets, revision := regionTargets(t, f)
	targets[otherRegion] = proto.CloneOf(targets[testRegion])
	dbtest.SeedRegion(t, f.pool, otherRegion)
	insert := `
INSERT INTO clusters(platforms, name,region,provider,is_active,is_default)
VALUES(ARRAY['linux/amd64'], 'extra',$1,'kind',true,false) RETURNING id`
	var extra uuid.UUID
	if err := f.pool.QueryRow(t.Context(), insert, otherRegion).Scan(&extra); err != nil {
		t.Fatal(err)
	}
	setHeartbeats(t, f.pool, time.Now(), clusterHealthUnhealthy, extra)
	before := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id=$1`)
	wantCode(t, updateResourceRegions(t, f, targets, revision), connect.CodeFailedPrecondition)
	if after := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id=$1`); after != before {
		t.Fatal("invalid region update deployed partially")
	}
	setHeartbeats(t, f.pool, time.Now(), clusterHealthHealthy, extra)
	if err := updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}
	if after := f.count(t, `SELECT count(*) FROM live_regions WHERE resource_id=$1`); after != 3 {
		t.Fatalf("active deployments = %d", after)
	}
	if after := testResourceConfiguration(
		t,
		f.queries,
		f.resourceID,
		staging,
	); !reflect.DeepEqual(
		after,
		stagingBefore,
	) {
		t.Fatal("production region update changed staging configuration")
	}
}

func TestUpdateResourceMetadataDoesNotNeedSpecRevision(t *testing.T) {
	t.Parallel()
	f := prepareRegionUpdate(t)
	if err := f.queries.SetResourcePartial(
		t.Context(),
		genDb.SetResourcePartialParams{ID: f.resourceID, Partial: new(planPartial)},
	); err != nil {
		t.Fatal(err)
	}
	if err := updateKeys(t, f, &resourcev1.UpdateResourceRequest{Name: new("Shopping Cart")}); err != nil {
		t.Fatal(err)
	}
}

func TestScaleResourceInvalidatesLoadedRegionRevision(t *testing.T) {
	t.Parallel()
	f := prepareRegionUpdate(t)
	targets, revision := regionTargets(t, f)
	if err := scaleResource(t, f, 2); err != nil {
		t.Fatal(err)
	}
	wantCode(t, updateResourceRegions(t, f, targets, revision), connect.CodeFailedPrecondition)
}

func TestApplyBumpsResourceSpecRevision(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	applyOK(t, f, planFileHeader+applyFileWorker, applyOptions{})
	resource, _ := f.resourceByName(t, applyWorker)
	before := testResourceConfiguration(t, f.queries, resource.ID, f.envID)
	f.finishRollouts(t)
	applyOK(t, f, planFileHeader+applyFileWorkerMoreReplicas, applyOptions{})
	after := testResourceConfiguration(t, f.queries, resource.ID, f.envID)
	if after.Revision <= before.Revision {
		t.Fatalf("apply revision = %d, previous %d", after.Revision, before.Revision)
	}
}

func TestRegionUpdateUsesActiveRuntimeAndPreservesItsCommit(t *testing.T) {
	t.Parallel()
	f := prepareRegionUpdate(t)
	targets, revision := regionTargets(t, f)
	targets[otherRegion] = proto.CloneOf(targets[testRegion])
	if err := updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	targets, revision = regionTargets(t, f)
	delete(targets, otherRegion)
	if err := updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}
	before := f.activeDeployment(t, f.envID)
	original, err := converter.DeserializeDeploymentSpec(before.Spec, genDb.ResourceTypeService)
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	retire := `UPDATE deployment_requests SET image_repository = 'stale.example.com/retired:old', image_digest = ''
WHERE resource_id = $1 AND id NOT IN (SELECT deployment_id FROM live_regions WHERE resource_id = $1)`
	if _, err = f.pool.Exec(t.Context(), retire, f.resourceID); err != nil {
		t.Fatal(err)
	}
	commit := `UPDATE deployment_requests SET commit_sha = $2, commit_dirty = true WHERE id = $1`
	if _, err = f.pool.Exec(t.Context(), commit, before.ID, sha); err != nil {
		t.Fatal(err)
	}
	targets, revision = regionTargets(t, f)
	targets[testRegion].Cpu = biggerCPU
	if err = updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}
	after := f.activeDeployment(t, f.envID)
	deployed, err := converter.DeserializeDeploymentSpec(after.Spec, genDb.ResourceTypeService)
	if err != nil {
		t.Fatal(err)
	}
	if deployed.GetService().GetBuild().GetImage() != original.GetService().GetBuild().GetImage() {
		t.Fatalf("region update used retired image: %s", deployed.GetService().GetBuild().GetImage())
	}
	if after.CommitSha == nil || *after.CommitSha != sha || !after.CommitDirty {
		t.Fatalf("source commit = %v, dirty %v", after.CommitSha, after.CommitDirty)
	}
}

func TestUpdateResourceRegionsDeploysAutoscaling(t *testing.T) {
	t.Parallel()
	f := prepareRegionUpdate(t)
	targets, revision := regionTargets(t, f)
	autoscaled := proto.CloneOf(targets[testRegion])
	autoscaled.MinReplicas = 1
	autoscaled.MaxReplicas = 3
	autoscaled.Scalers = &deploymentv1.Scalers{Enabled: true, CpuTarget: new(int32(70))}
	targets[otherRegion] = autoscaled
	if err := updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}
	for _, d := range f.activeDeployments(t, f.envID) {
		if d.Region != otherRegion {
			continue
		}
		spec, err := converter.DeserializeDeploymentSpec(d.Spec, genDb.ResourceTypeService)
		if err != nil {
			t.Fatal(err)
		}
		service := spec.GetService().GetRegions()[otherRegion]
		if service.GetMaxReplicas() != 3 || service.GetScalers().GetCpuTarget() != 70 {
			t.Fatalf("autoscaled deployment = %v", service)
		}
		return
	}
	t.Fatal("autoscaled region was not deployed")
}

func TestRegionUpdatesRetainDeploymentPlatformAfterTargetChanges(t *testing.T) {
	t.Parallel()
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed=%v", mixed), func(t *testing.T) {
			f := prepareRegionUpdate(t)
			if mixed {
				if _, err := f.pool.Exec(
					t.Context(),
					"UPDATE clusters SET platforms = ARRAY['linux/amd64','linux/arm64'] WHERE id IN ($1, $2)",
					f.clusterID, f.otherCluster,
				); err != nil {
					t.Fatal(err)
				}
			}
			targets, revision := regionTargets(t, f)
			targets[otherRegion] = proto.CloneOf(targets[testRegion])
			defaults := testServiceDefaults()
			defaults.TargetPlatform = workloadplatform.ARM64
			server := NewResourceServer(
				f.pool,
				f.queries,
				defaults,
				testClusterSilentAfter,
				limits.Defaults(),
				nil,
				nil,
				nil,
				BucketConfig{},
			)
			ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
				ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
				Scopes: []genDb.EntityScope{{
					EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite,
				}},
			})
			_, err := server.UpdateResource(ctx, &resourcev1.UpdateResourceRequest{
				ResourceId:    f.resourceID.String(),
				EnvironmentId: f.envID.String(),
				Regions:       &resourcev1.RegionTargets{Targets: targets},
				Revision:      revision,
			})
			if err != nil {
				t.Fatal(err)
			}
			active := f.activeDeployments(t, f.envID)
			if len(active) != 2 {
				t.Fatalf("added deployments = %v", active)
			}
			for _, deployment := range active {
				spec, err := currentServiceSpec(deployment.Deployment, genDb.ResourceTypeService)
				if err != nil {
					t.Fatal(err)
				}
				if spec.GetPlatform() != string(testPlatform) {
					t.Fatalf("%s deployment target = %s, want %s", deployment.Region, spec.GetPlatform(), testPlatform)
				}
			}
		})
	}
}

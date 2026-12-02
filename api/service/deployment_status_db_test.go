package service

import (
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
)

func TestDeploymentStatusAggregatesRegionsOnRead(t *testing.T) {
	t.Parallel()
	const (
		pending    = genDb.PlacementStatusPending
		deploying  = genDb.PlacementStatusDeploying
		running    = genDb.PlacementStatusRunning
		degraded   = genDb.PlacementStatusDegraded
		crashed    = genDb.PlacementStatusCrashed
		failed     = genDb.PlacementStatusFailed
		canceled   = genDb.PlacementStatusCanceled
		superseded = genDb.PlacementStatusSuperseded
	)
	for _, tt := range []struct {
		name       string
		placements [2]genDb.PlacementStatus
		canceledBy bool
		want       genDb.DeploymentStatus
	}{
		{"waiting for the build", [2]genDb.PlacementStatus{pending, pending}, false, genDb.DeploymentStatusBuilding},
		{"rolling out", [2]genDb.PlacementStatus{deploying, running}, false, genDb.DeploymentStatusDeploying},
		{"one region failed", [2]genDb.PlacementStatus{failed, running}, false, genDb.DeploymentStatusFailed},
		{"failed beats crashed", [2]genDb.PlacementStatus{failed, crashed}, false, genDb.DeploymentStatusFailed},
		{"one region crashed", [2]genDb.PlacementStatus{crashed, deploying}, false, genDb.DeploymentStatusCrashed},
		{"one region degraded", [2]genDb.PlacementStatus{degraded, running}, false, genDb.DeploymentStatusDegraded},
		{"running everywhere", [2]genDb.PlacementStatus{running, running}, false, genDb.DeploymentStatusRunning},
		{"partly replaced", [2]genDb.PlacementStatus{running, superseded}, false, genDb.DeploymentStatusRunning},
		{"replaced everywhere", [2]genDb.PlacementStatus{superseded, superseded}, false,
			genDb.DeploymentStatusSuperseded},
		{"a retired region is ignored", [2]genDb.PlacementStatus{canceled, running}, false,
			genDb.DeploymentStatusRunning},
		{"replaced before it ran", [2]genDb.PlacementStatus{canceled, canceled}, false,
			genDb.DeploymentStatusCanceled},
		{"cancel requested", [2]genDb.PlacementStatus{running, deploying}, true, genDb.DeploymentStatusCanceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			params := f.paramsFor(f.clusterID).CreateDeploymentParams
			id, err := f.queries.CreateDeployment(t.Context(), params)
			if err != nil {
				t.Fatal(err)
			}
			for i, cluster := range []uuid.UUID{f.clusterID, f.otherCluster} {
				region := []string{testRegion, otherRegion}[i]
				seedDeploymentRegion(t, f, id, cluster, region, tt.placements[i])
			}
			if tt.canceledBy {
				if err = f.queries.SetDeploymentCanceledBy(t.Context(), genDb.SetDeploymentCanceledByParams{
					ID: id, CanceledByAuditID: f.requestedBy,
				}); err != nil {
					t.Fatal(err)
				}
			}
			row, err := f.queries.GetDeploymentByID(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if row.Status != tt.want {
				t.Fatalf("read status = %s, want %s", row.Status, tt.want)
			}
		})
	}
}

func TestConcurrentRegionReportsAggregateBothPlacements(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id, err := f.queries.CreateDeployment(t.Context(), f.paramsFor(f.clusterID).CreateDeploymentParams)
	if err != nil {
		t.Fatal(err)
	}
	clusters := []uuid.UUID{f.clusterID, f.otherCluster}
	regions := map[uuid.UUID]string{f.clusterID: testRegion, f.otherCluster: statusSecondRegion}
	for _, cluster := range clusters {
		seedDeploymentRegion(t, f, id, cluster, regions[cluster], genDb.PlacementStatusDeploying)
	}
	var updated, wg sync.WaitGroup
	updated.Add(len(clusters))
	errs := make(chan error, len(clusters))
	for _, cluster := range clusters {
		wg.Go(func() {
			errs <- pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
				qtx := genDb.New(tx)
				_, err := qtx.SetPlacementPhase(t.Context(), genDb.SetPlacementPhaseParams{
					Status: genDb.PlacementStatusRunning, DeploymentID: id, ClusterID: cluster,
					FromStatuses: placementStatusNames(genDb.PlacementStatusDeploying),
				})
				updated.Done()
				updated.Wait()
				if err != nil {
					return err
				}
				return nil
			})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusRunning {
		t.Fatalf("status = %s after both regions ran, want running", got)
	}
}

// seedDeploymentRegion supplies the current facts or a finished outcome for aggregate truth tables.
func seedDeploymentRegion(
	t *testing.T,
	f *deployFixture,
	deploymentID, clusterID uuid.UUID,
	region string,
	status genDb.PlacementStatus,
) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), `UPDATE deployment_requests SET spec = jsonb_set(spec,'{regions}',
		COALESCE(spec->'regions','{}') || jsonb_build_object($2::text,jsonb_build_object('minReplicas',1))) WHERE id=$1
`, deploymentID, region); err != nil {
		t.Fatal(err)
	}
	if status == genDb.PlacementStatusPending {
		if err := f.queries.ReserveBuildPlacement(
			t.Context(),
			genDb.ReserveBuildPlacementParams{DeploymentID: deploymentID, ClusterID: clusterID, Region: region},
		); err != nil {
			t.Fatal(err)
		}
		return
	}
	if status == genDb.PlacementStatusCanceled || status == genDb.PlacementStatusSuperseded {
		if _, err := f.pool.Exec(
			t.Context(),
			`INSERT INTO deployment_region_results(deployment_id,region,cluster_id,outcome,deployed,revision,snapshot,
    completed_at)
		VALUES ($1,$2,$3,$4,false,1,'{}',NOW())`,
			deploymentID,
			region,
			clusterID,
			status,
		); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := f.queries.UpsertPlacement(
		t.Context(),
		genDb.UpsertPlacementParams{
			ResourceID:    f.resourceID,
			EnvironmentID: f.envID,
			ClusterID:     clusterID,
			Region:        region,
			DeploymentID:  &deploymentID,
			SecretEnv:     map[string]string{},
			DesiredSpec:   []byte(`{"app_spec":{}}`),
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.queries.SetPlacementPhase(
		t.Context(),
		genDb.SetPlacementPhaseParams{
			DeploymentID: deploymentID,
			ClusterID:    clusterID,
			Status:       status,
			FromStatuses: placementStatusNames(placementLiveStatuses...),
		},
	); err != nil {
		t.Fatal(err)
	}
}

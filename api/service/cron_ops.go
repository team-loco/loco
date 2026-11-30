package service

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

// maxQueuedCronRuns is how many Run now requests may wait in one region of a cron job.
const maxQueuedCronRuns = 10

var (
	errCronPaused = rpcerr.NewCoded(connect.CodeFailedPrecondition, "the cron job is paused; resume it to run it")
	errCronQueue  = rpcerr.NewCoded(
		connect.CodeResourceExhausted,
		fmt.Sprintf("%d runs already wait in this region", maxQueuedCronRuns),
	)
)

// TriggerCronRun queues a run of the cron job's live version in each region it runs in, or in one.
func (s *ResourceServer) TriggerCronRun(
	ctx context.Context,
	req *resourcev1.TriggerCronRunRequest,
) (*resourcev1.TriggerCronRunResponse, error) {
	res, env, err := s.writableCron(ctx, actions.TriggerCronRun, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	var runs []*deploymentv1.CronRun
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		spec, lockErr := lockCron(ctx, qtx, res, env.ID)
		if lockErr != nil {
			return lockErr
		}
		if spec.GetPaused() {
			return errCronPaused
		}
		regions, regionErr := placedCronRegions(ctx, qtx, res.ID, env.ID, req.GetRegion())
		if regionErr != nil {
			return regionErr
		}
		requested := uuid.Must(uuid.NewV7())
		rows := make([]genDb.CronRun, 0, len(regions))
		for _, region := range regions {
			queued, countErr := qtx.CountUnfinishedManualCronRuns(ctx, genDb.CountUnfinishedManualCronRunsParams{
				ResourceID: res.ID, EnvironmentID: env.ID, Region: region.Region,
			})
			if countErr != nil {
				return fmt.Errorf("count queued runs: %w", countErr)
			}
			if queued >= maxQueuedCronRuns {
				return errCronQueue.Detail("%s", region.Region)
			}
			row, createErr := qtx.CreateManualCronRun(ctx, genDb.CreateManualCronRunParams{
				ResourceID: res.ID, EnvironmentID: env.ID, ClusterID: region.ClusterID, Region: region.Region,
				RequestedByAuditID: &requested,
			})
			if createErr != nil {
				return fmt.Errorf("queue cron run: %w", createErr)
			}
			rows = append(rows, row)
		}
		if renderErr := rerenderCronPlacements(ctx, qtx, res, env.ID, s.defaults); renderErr != nil {
			return renderErr
		}
		if pruneErr := pruneCronRunHistory(ctx, qtx, s.counts, res.ID, env.ID); pruneErr != nil {
			return pruneErr
		}
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID.String())
		}
		if auditErr := audit.Record(ctx, qtx, audit.Action{
			ID: requested, Name: audit.ResourceRunTriggered, WorkspaceID: &res.WorkspaceID, EnvironmentID: &env.ID,
			Target: audit.Target{Type: events.SubjectResource, ID: &res.ID, Name: res.Name},
			Data:   map[string]any{events.FieldEnvironmentID: env.ID.String(), fieldRunIDs: ids},
		}); auditErr != nil {
			return auditErr
		}
		var protoErr error
		runs, protoErr = cronRunsProto(ctx, qtx, rows, false)
		return protoErr
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.TriggerCronRunResponse{Runs: runs}, nil
}

// fieldRunIDs names the runs resource.run_triggered queued.
const fieldRunIDs = "runIds"

// CancelCronRun asks the run's cluster to stop a pending or running run, which then reports it
// canceled, or finished when it ended first; a finished run is returned as it is.
func (s *ResourceServer) CancelCronRun(
	ctx context.Context,
	req *resourcev1.CancelCronRunRequest,
) (*resourcev1.CancelCronRunResponse, error) {
	runID := uuid.MustParse(req.GetRunId())
	found, err := s.queries.GetCronRun(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errCronRunNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get cron run: %w", err)
	}
	required := actions.New(actions.CancelCronRun, found.ResourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, errCronRunNotFound); authErr != nil {
		return nil, authErr
	}
	res, err := s.queries.GetResourceByID(ctx, found.ResourceID)
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	var run *deploymentv1.CronRun
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if _, lockErr := lockCron(ctx, qtx, res, found.EnvironmentID); lockErr != nil {
			return lockErr
		}
		canceledBy := uuid.Must(uuid.NewV7())
		row, cancelErr := qtx.CancelCronRun(ctx, genDb.CancelCronRunParams{ID: runID, CanceledByAuditID: &canceledBy})
		if errors.Is(cancelErr, pgx.ErrNoRows) {
			row, cancelErr = qtx.GetCronRun(ctx, runID)
			if cancelErr != nil {
				return fmt.Errorf("get cron run: %w", cancelErr)
			}
			runs, protoErr := cronRunsProto(ctx, qtx, []genDb.CronRun{row}, true)
			run = runs[0]
			return protoErr
		}
		if cancelErr != nil {
			return fmt.Errorf("cancel cron run: %w", cancelErr)
		}
		if renderErr := rerenderCronPlacements(ctx, qtx, res, row.EnvironmentID, s.defaults); renderErr != nil {
			return renderErr
		}
		if auditErr := audit.Record(ctx, qtx, audit.Action{
			ID: canceledBy, Name: audit.CronRunCancelRequested, WorkspaceID: &res.WorkspaceID,
			EnvironmentID: &row.EnvironmentID, ResourceID: &res.ID,
			Target: audit.Target{Type: events.SubjectCronRun, ID: &row.ID},
			Data:   map[string]any{events.FieldResourceID: res.ID.String(), events.FieldRegion: row.Region},
		}); auditErr != nil {
			return auditErr
		}
		runs, protoErr := cronRunsProto(ctx, qtx, []genDb.CronRun{row}, true)
		if protoErr != nil {
			return protoErr
		}
		run = runs[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.CancelCronRunResponse{Run: run}, nil
}

// SetCronPaused writes the environment's paused setting and sends it to every placed region.
// Pausing also cancels the Run now requests that have not started.
func (s *ResourceServer) SetCronPaused(
	ctx context.Context,
	req *resourcev1.SetCronPausedRequest,
) (*resourcev1.SetCronPausedResponse, error) {
	res, env, err := s.writableCron(ctx, actions.PauseCron, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		spec, lockErr := lockCron(ctx, qtx, res, env.ID)
		if lockErr != nil {
			return lockErr
		}
		if spec.GetPaused() == req.GetPaused() {
			return nil
		}
		spec.Paused = req.GetPaused()
		data, marshalErr := protojson.Marshal(spec)
		if marshalErr != nil {
			return fmt.Errorf("marshal cron configuration: %w", marshalErr)
		}
		if _, updateErr := qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
			ResourceID: res.ID, EnvironmentID: env.ID, Spec: data,
		}); updateErr != nil {
			return fmt.Errorf("save cron pause: %w", updateErr)
		}
		if bumpErr := bumpEnvironmentRevision(ctx, qtx, env.ID); bumpErr != nil {
			return bumpErr
		}
		actionID := uuid.Must(uuid.NewV7())
		if req.GetPaused() {
			if cancelErr := qtx.CancelQueuedCronRuns(ctx, genDb.CancelQueuedCronRunsParams{
				ResourceID: res.ID, EnvironmentID: env.ID, CanceledByAuditID: &actionID,
			}); cancelErr != nil {
				return fmt.Errorf("cancel queued runs: %w", cancelErr)
			}
		}
		if renderErr := rerenderCronPlacements(ctx, qtx, res, env.ID, s.defaults); renderErr != nil {
			return renderErr
		}
		if statusErr := recordRegionStatuses(ctx, qtx, res.ID, s.clusterSilentAfter); statusErr != nil {
			return statusErr
		}
		name := audit.ResourceResumed
		if req.GetPaused() {
			name = audit.ResourcePaused
		}
		return audit.Record(ctx, qtx, audit.Action{
			ID: actionID, Name: name, WorkspaceID: &res.WorkspaceID, EnvironmentID: &env.ID,
			Target: audit.Target{Type: events.SubjectResource, ID: &res.ID, Name: res.Name},
			Data:   map[string]any{events.FieldEnvironmentID: env.ID.String()},
		})
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.SetCronPausedResponse{}, nil
}

// writableCron reads a cron job the caller may operate and one environment of its workspace.
func (s *ResourceServer) writableCron(
	ctx context.Context,
	action actions.Action,
	rawResourceID, rawEnvironmentID string,
) (genDb.Resource, genDb.Environment, error) {
	resourceID := uuid.MustParse(rawResourceID)
	if err := authorizeVisible(ctx, s.authz, actions.New(action, resourceID), ErrResourceNotFound); err != nil {
		return genDb.Resource{}, genDb.Environment{}, err
	}
	return s.cronEnvironment(ctx, resourceID, rawEnvironmentID)
}

// lockCron takes a cron job's operation locks and returns its configuration in the environment.
func lockCron(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
) (*resourcev1.CronSpec, error) {
	if err := ensureOrganizationActive(ctx, qtx, res.ID); err != nil {
		return nil, err
	}
	if _, err := lockEnvironment(ctx, qtx, environmentID); err != nil {
		return nil, err
	}
	if err := lockResource(ctx, qtx, res.ID); err != nil {
		return nil, err
	}
	config, err := resourceEnvironment(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return nil, err
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("decode cron configuration: %w", err)
	}
	return spec.GetCron(), nil
}

// placedCronRegions lists the regions where a cron job's version is placed, or the one asked for.
func placedCronRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
	region string,
) ([]liveDeployment, error) {
	live, err := listLiveDeploymentsForEnvironment(ctx, qtx, resourceID, environmentID)
	if err != nil {
		return nil, err
	}
	var placed []liveDeployment
	for _, deployment := range live {
		if deployment.PlacementStatus == genDb.PlacementStatusPending {
			continue
		}
		if region == "" || deployment.Region == region {
			placed = append(placed, deployment)
		}
	}
	if len(placed) > 0 {
		return placed, nil
	}
	if region != "" {
		return nil, errNoDeploymentInRegion.Detail("%s", region)
	}
	return nil, errNoActiveDeployment
}

// scaleCronDeployments records, for each version live in the scaled regions, a copy that runs
// with the new CPU and memory, and keeps the environment's configuration in step.
func (s *ResourceServer) scaleCronDeployments(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.ScaleResourceRequest,
) error {
	if req.Replicas != nil {
		return errCronReplicas
	}
	groups, err := liveDeploymentsByRegion(ctx, qtx, res.ID, environmentID, req.GetRegion())
	if err != nil {
		return err
	}
	config, err := resourceEnvironment(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return err
	}
	desired, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return fmt.Errorf("decode cron configuration: %w", err)
	}
	plans := make([]regionRedeploy, 0, len(groups))
	for _, group := range groups {
		spec, specErr := converter.DeserializeDeploymentSpec(group[0].Spec, res.Type)
		if specErr != nil {
			return fmt.Errorf("decode deployment %s: %w", group[0].ID, specErr)
		}
		cron := proto.CloneOf(spec.GetCron())
		cron.Regions = map[string]*deploymentv1.RegionDeploymentTarget{}
		changed := false
		for _, region := range group {
			target := proto.CloneOf(spec.GetCron().GetRegions()[region.Region])
			changed = changed || scaleChangesDeployment(req, target, 0)
			applyScale(req, target)
			cron.Regions[region.Region] = target
			if configured := desired.GetCron().GetRegions()[region.Region]; configured != nil {
				configured.Cpu, configured.Memory = target.GetCpu(), target.GetMemory()
			}
		}
		if changed {
			plans = append(plans, regionRedeploy{source: group, cron: cron})
		}
	}
	if len(plans) == 0 {
		return errScaleUnchanged
	}
	scaledBy := uuid.Must(uuid.NewV7())
	if err = s.redeployRegions(ctx, qtx, res, environmentID, plans, scaledBy); err != nil {
		return err
	}
	data, err := protojson.Marshal(desired.GetCron())
	if err != nil {
		return fmt.Errorf("marshal scaled cron configuration: %w", err)
	}
	if _, err = qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: res.ID, EnvironmentID: environmentID, Spec: data,
	}); err != nil {
		return fmt.Errorf("save scaled cron configuration: %w", err)
	}
	scaled := map[string]any{events.FieldEnvironmentID: environmentID.String()}
	if req.Cpu != nil {
		scaled[events.FieldCPU] = req.GetCpu()
	}
	if req.Memory != nil {
		scaled[events.FieldMemory] = req.GetMemory()
	}
	if req.Region != nil {
		scaled[events.FieldRegion] = req.GetRegion()
	}
	return audit.Record(ctx, qtx, audit.Action{
		ID: scaledBy, Name: audit.ResourceScaled, EnvironmentID: &environmentID, WorkspaceID: &res.WorkspaceID,
		Target: audit.Target{Type: events.SubjectResource, ID: &res.ID, Name: res.Name}, Data: scaled,
	})
}

package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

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

// maxQueuedJobRuns is how many Run now requests may wait in one region of a job.
const maxQueuedJobRuns = 10

var (
	errJobQueue = rpcerr.NewCoded(
		connect.CodeResourceExhausted,
		fmt.Sprintf("%d runs already wait in this region", maxQueuedJobRuns),
	)
)

// TriggerJobRun queues a run of the job's placed version in each region that holds one, or in one.
func (s *ResourceServer) TriggerJobRun(
	ctx context.Context,
	req *resourcev1.TriggerJobRunRequest,
) (*resourcev1.TriggerJobRunResponse, error) {
	res, env, err := s.writableJob(ctx, actions.TriggerJobRun, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	var runs []*deploymentv1.JobRun
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if _, lockErr := lockJob(ctx, qtx, res, env.ID); lockErr != nil {
			return lockErr
		}
		regions, regionErr := placedJobRegions(ctx, qtx, res.ID, env.ID, req.GetRegion())
		if regionErr != nil {
			return regionErr
		}
		requested := uuid.Must(uuid.NewV7())
		rows := make([]genDb.JobRun, 0, len(regions))
		for _, region := range regions {
			queued, countErr := qtx.CountUnfinishedManualJobRuns(ctx, genDb.CountUnfinishedManualJobRunsParams{
				ResourceID: res.ID, EnvironmentID: env.ID, Region: region.Region,
			})
			if countErr != nil {
				return fmt.Errorf("count queued runs: %w", countErr)
			}
			if queued >= maxQueuedJobRuns {
				return errJobQueue.Detail("%s", region.Region)
			}
			row, createErr := qtx.CreateManualJobRun(ctx, genDb.CreateManualJobRunParams{
				ResourceID: res.ID, EnvironmentID: env.ID, ClusterID: region.ClusterID, Region: region.Region,
				RequestedByAuditID: &requested,
			})
			if createErr != nil {
				return fmt.Errorf("queue job run: %w", createErr)
			}
			rows = append(rows, row)
		}
		if renderErr := rerenderJobPlacements(ctx, qtx, res, env.ID, s.defaults); renderErr != nil {
			return renderErr
		}
		if pruneErr := pruneJobRunHistory(ctx, qtx, s.counts, res.ID, env.ID); pruneErr != nil {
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
		runs, protoErr = jobRunsProto(ctx, qtx, rows, false)
		return protoErr
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.TriggerJobRunResponse{Runs: runs}, nil
}

// fieldRunIDs names the runs resource.run_triggered queued.
const fieldRunIDs = "runIds"

// CancelJobRun asks the run's cluster to stop a pending or running run, which then reports it
// canceled, or finished when it ended first; a finished run is returned as it is.
func (s *ResourceServer) CancelJobRun(
	ctx context.Context,
	req *resourcev1.CancelJobRunRequest,
) (*resourcev1.CancelJobRunResponse, error) {
	runID := uuid.MustParse(req.GetRunId())
	found, err := s.queries.GetJobRun(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errJobRunNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get job run: %w", err)
	}
	required := actions.New(actions.CancelJobRun, found.ResourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, errJobRunNotFound); authErr != nil {
		return nil, authErr
	}
	res, err := s.queries.GetResourceByID(ctx, found.ResourceID)
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	var run *deploymentv1.JobRun
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if _, lockErr := lockJob(ctx, qtx, res, found.EnvironmentID); lockErr != nil {
			return lockErr
		}
		canceledBy := uuid.Must(uuid.NewV7())
		row, cancelErr := qtx.CancelJobRun(ctx, genDb.CancelJobRunParams{ID: runID, CanceledByAuditID: &canceledBy})
		if errors.Is(cancelErr, pgx.ErrNoRows) {
			row, cancelErr = qtx.GetJobRun(ctx, runID)
			if cancelErr != nil {
				return fmt.Errorf("get job run: %w", cancelErr)
			}
			runs, protoErr := jobRunsProto(ctx, qtx, []genDb.JobRun{row}, true)
			run = runs[0]
			return protoErr
		}
		if cancelErr != nil {
			return fmt.Errorf("cancel job run: %w", cancelErr)
		}
		if renderErr := rerenderJobPlacements(ctx, qtx, res, row.EnvironmentID, s.defaults); renderErr != nil {
			return renderErr
		}
		if auditErr := audit.Record(ctx, qtx, audit.Action{
			ID: canceledBy, Name: audit.JobRunCancelRequested, WorkspaceID: &res.WorkspaceID,
			EnvironmentID: &row.EnvironmentID, ResourceID: &res.ID,
			Target: audit.Target{Type: events.SubjectJobRun, ID: &row.ID},
			Data:   map[string]any{events.FieldResourceID: res.ID.String(), events.FieldRegion: row.Region},
		}); auditErr != nil {
			return auditErr
		}
		runs, protoErr := jobRunsProto(ctx, qtx, []genDb.JobRun{row}, true)
		if protoErr != nil {
			return protoErr
		}
		run = runs[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.CancelJobRunResponse{Run: run}, nil
}

// SetJobPaused writes the environment's paused setting and sends it to every placed region.
// Pausing also cancels the Run now requests that have not started.
func (s *ResourceServer) SetJobPaused(
	ctx context.Context,
	req *resourcev1.SetJobPausedRequest,
) (*resourcev1.SetJobPausedResponse, error) {
	res, env, err := s.writableJob(ctx, actions.PauseJob, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		spec, lockErr := lockJob(ctx, qtx, res, env.ID)
		if lockErr != nil {
			return lockErr
		}
		if spec.GetPaused() == req.GetPaused() {
			return nil
		}
		spec.Paused = req.GetPaused()
		data, marshalErr := protojson.Marshal(spec)
		if marshalErr != nil {
			return fmt.Errorf("marshal job configuration: %w", marshalErr)
		}
		actionID := uuid.Must(uuid.NewV7())
		if _, updateErr := qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
			ResourceID: res.ID, EnvironmentID: env.ID, Spec: data, PausedByAuditID: &actionID,
		}); updateErr != nil {
			return fmt.Errorf("save job pause: %w", updateErr)
		}
		if bumpErr := bumpEnvironmentRevision(ctx, qtx, env.ID); bumpErr != nil {
			return bumpErr
		}
		if req.GetPaused() {
			if cancelErr := qtx.CancelQueuedJobRuns(ctx, genDb.CancelQueuedJobRunsParams{
				ResourceID: res.ID, EnvironmentID: env.ID, CanceledByAuditID: &actionID,
			}); cancelErr != nil {
				return fmt.Errorf("cancel queued runs: %w", cancelErr)
			}
		}
		if renderErr := rerenderJobPlacements(ctx, qtx, res, env.ID, s.defaults); renderErr != nil {
			return renderErr
		}
		if statusErr := recordRegionStatuses(ctx, tx, res.ID, s.clusterSilentAfter); statusErr != nil {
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
	return &resourcev1.SetJobPausedResponse{}, nil
}

// writableJob reads a job the caller may operate and one environment of its workspace.
func (s *ResourceServer) writableJob(
	ctx context.Context,
	action actions.Action,
	rawResourceID, rawEnvironmentID string,
) (genDb.Resource, genDb.Environment, error) {
	resourceID := uuid.MustParse(rawResourceID)
	if err := authorizeVisible(ctx, s.authz, actions.New(action, resourceID), ErrResourceNotFound); err != nil {
		return genDb.Resource{}, genDb.Environment{}, err
	}
	return s.jobEnvironment(ctx, resourceID, rawEnvironmentID)
}

// lockJob takes a job's operation locks and returns its configuration in the environment.
func lockJob(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
) (*resourcev1.JobSpec, error) {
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
		return nil, fmt.Errorf("decode job configuration: %w", err)
	}
	return spec.GetJob(), nil
}

// placedJobRegions lists the job's placements that hold a version, in every region or the one
// asked for. A version waiting for its build leaves the placed one in place.
func placedJobRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
	region string,
) ([]genDb.Placement, error) {
	placements, err := qtx.ListResourceEnvironmentPlacements(ctx, genDb.ListResourceEnvironmentPlacementsParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
	})
	if err != nil {
		return nil, fmt.Errorf("list job placements: %w", err)
	}
	placed := slices.DeleteFunc(placements, func(p genDb.Placement) bool {
		return p.DeploymentID == nil || region != "" && p.Region != region
	})
	if len(placed) > 0 {
		return placed, nil
	}
	if region != "" {
		return nil, errNoDeploymentInRegion.Detail("%s", region)
	}
	return nil, errNoActiveDeployment
}

// scaleJobDeployments records, for each version live in the scaled regions, a copy that runs
// with the new CPU and memory, and keeps the environment's configuration in step.
func (s *ResourceServer) scaleJobDeployments(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.ScaleResourceRequest,
) error {
	if req.Replicas != nil {
		return errJobReplicas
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
		return fmt.Errorf("decode job configuration: %w", err)
	}
	plans := make([]regionRedeploy, 0, len(groups))
	for _, group := range groups {
		spec, specErr := converter.StoredDeploymentSpec(group[0].Deployment, res.Type)
		if specErr != nil {
			return fmt.Errorf("decode deployment %s: %w", group[0].ID, specErr)
		}
		job := proto.CloneOf(spec.GetJob())
		job.Regions = map[string]*deploymentv1.RegionDeploymentTarget{}
		changed := false
		for _, region := range group {
			target := proto.CloneOf(spec.GetJob().GetRegions()[region.Region])
			changed = changed || scaleChangesDeployment(req, target, 0)
			applyScale(req, target)
			job.Regions[region.Region] = target
			if configured := desired.GetJob().GetRegions()[region.Region]; configured != nil {
				configured.Cpu, configured.Memory = target.GetCpu(), target.GetMemory()
			}
		}
		if changed {
			plans = append(plans, regionRedeploy{source: group, job: job})
		}
	}
	if len(plans) == 0 {
		return errScaleUnchanged
	}
	scaledBy := uuid.Must(uuid.NewV7())
	if err = s.redeployRegions(ctx, qtx, res, environmentID, plans, scaledBy); err != nil {
		return err
	}
	data, err := protojson.Marshal(desired.GetJob())
	if err != nil {
		return fmt.Errorf("marshal scaled job configuration: %w", err)
	}
	if _, err = qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: res.ID, EnvironmentID: environmentID, Spec: data,
	}); err != nil {
		return fmt.Errorf("save scaled job configuration: %w", err)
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

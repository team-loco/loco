package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/pkg/varref"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/regiontarget"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/tracespan"
	"github.com/team-loco/loco/internal/workloadplatform"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var (
	errJobSpecRequired = rpcerr.NewCoded(connect.CodeInvalidArgument, "a job deploys a job spec")
	errJobReplicas     = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a job runs one replica at a time: set only cpu and memory for its regions",
	)
	errJobDomain  = rpcerr.NewCoded(connect.CodeInvalidArgument, "jobs take no domain: they receive no traffic")
	errJobRestart = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a job has no replicas to restart; use Run now to start a run",
	)
	errJobFailurePolicy = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a job has no failure policy; set its retries and timeout",
	)
	errJobRegions = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a job's regions change through a deploy or loco.yaml",
	)
)

// jobDesired is what one region's placement of a job carries besides its version: the
// Run now requests to start, and the runs to stop, by run ID for Run now requests and by Job UID
// for scheduled runs.
type jobDesired struct {
	manualRuns    []string
	cancelRunIDs  []string
	cancelJobUIDs []string
}

// loadJobDesired reads whether a job is paused in the environment and, by region, the runs
// its placements carry.
func loadJobDesired(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
) (bool, map[string]jobDesired, error) {
	paused := false
	config, err := qtx.GetResourceEnvironment(ctx, genDb.GetResourceEnvironmentParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return false, nil, fmt.Errorf("get job configuration: %w", err)
	default:
		spec, specErr := converter.DeserializeResourceSpec(config.Spec, resource.Type)
		if specErr != nil {
			return false, nil, fmt.Errorf("decode job configuration: %w", specErr)
		}
		paused = spec.GetJob().GetPaused()
	}
	rows, err := qtx.ListJobDesiredRuns(ctx, genDb.ListJobDesiredRunsParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
	})
	if err != nil {
		return false, nil, fmt.Errorf("list the runs job placements carry: %w", err)
	}
	desired := map[string]jobDesired{}
	for _, row := range rows {
		region := desired[row.Region]
		canceled := row.CanceledByAuditID != nil
		switch {
		case row.Trigger == genDb.JobRunTriggerManual:
			region.manualRuns = append(region.manualRuns, row.ID.String())
			if canceled {
				region.cancelRunIDs = append(region.cancelRunIDs, row.ID.String())
			}
		case canceled:
			region.cancelJobUIDs = append(region.cancelJobUIDs, *row.JobUid)
		}
		desired[row.Region] = region
	}
	return paused, desired, nil
}

// rerenderJobPlacements sends every placed region of a job in the environment its current
// pause and runs, keeping the version each region's placement holds.
func rerenderJobPlacements(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	defaults servicedefaults.Defaults,
) error {
	render, err := newPlacementRenderer(ctx, qtx, resource, environmentID, defaults)
	if err != nil {
		return err
	}
	placements, err := qtx.ListResourceEnvironmentPlacements(ctx, genDb.ListResourceEnvironmentPlacementsParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
	})
	if err != nil {
		return fmt.Errorf("list job placements: %w", err)
	}
	for _, placement := range placements {
		if placement.DeploymentID == nil {
			continue
		}
		deployment, getErr := qtx.GetDeploymentByID(ctx, *placement.DeploymentID)
		if getErr != nil {
			return fmt.Errorf("get placed deployment: %w", getErr)
		}
		spec, specErr := converter.StoredDeploymentSpec(deployment, resource.Type)
		if specErr != nil {
			return fmt.Errorf("decode deployment %s: %w", deployment.ID, specErr)
		}
		_, span := tracing.Start(ctx, deploymentRenderSpan)
		payload, renderErr := render.payload(withPlainEnv(spec, deployment.PlainEnv), deployment.ID, placement.Region)
		tracespan.End(span, renderErr)
		if renderErr != nil {
			return renderErr
		}
		if writeErr := storePlacementSpec(ctx, qtx, placement, payload); writeErr != nil {
			return writeErr
		}
	}
	return nil
}

// validateJobSpec checks a job's configuration in one environment.
func validateJobSpec(spec *resourcev1.JobSpec, defaults servicedefaults.Defaults) error {
	for _, target := range spec.GetRegions() {
		if jobRegionSetsReplicas(target) {
			return errJobReplicas
		}
		size := defaults.Fill(target, nil)
		if err := validateSize(size.CPU, size.Memory); err != nil {
			return &invalidInputError{public: publicInvalidRequest, err: err}
		}
	}
	return validateJobSchedule(spec.GetSchedule(), spec.GetTimeZone(), defaults.JobMinInterval)
}

// validateJobSchedule checks that a schedule parses in its time zone and leaves at least
// minInterval seconds between runs.
func validateJobSchedule(schedule, timeZone string, minInterval int32) error {
	err := locoControllerV1.ValidateCronSchedule(schedule, timeZone, time.Duration(minInterval)*time.Second, time.Now())
	if err != nil {
		return rpcerr.New(connect.CodeInvalidArgument, err)
	}
	return nil
}

// deploymentBuild is the build a deployment spec of any resource type runs.
func deploymentBuild(spec *deploymentv1.DeploymentSpec) *deploymentv1.BuildSource {
	if job := spec.GetJob(); job != nil {
		return job.GetBuild()
	}
	return spec.GetService().GetBuild()
}

// deployJob records a version of a job in the environment: a new deploy merges the request with
// the environment's configuration; a redeploy or rollback copies its source.
func (s *DeploymentServer) deployJob(ctx context.Context, qtx *genDb.Queries, d deploymentRequest) (uuid.UUID, error) {
	req, source, input, env := d.req, d.source, d.input, d.env
	clusters, err := eligibleClusters(ctx, qtx, s.silentAfter, input.platform)
	if err != nil {
		return uuid.Nil, fmt.Errorf("get active clusters: %w", err)
	}
	_, counts, err := workspaceLimits(ctx, qtx, s.counts, d.resource.WorkspaceID)
	if err != nil {
		return uuid.Nil, err
	}
	request := input.spec.GetJob()
	locked, err := lockDeploymentInput(ctx, qtx, d.resource, env.ID, input)
	if err != nil {
		return uuid.Nil, err
	}
	d.resource = locked
	regions := req.GetRegions()
	if source != nil && len(regions) == 0 {
		regions = slices.Sorted(maps.Keys(request.GetRegions()))
	}
	config, err := s.jobDeploymentEnvironment(ctx, qtx, locked, env, request, regions)
	if err != nil {
		return uuid.Nil, err
	}
	resourceSpec, err := converter.DeserializeResourceSpec(config.Spec, locked.Type)
	if err != nil {
		return uuid.Nil, fmt.Errorf("decode resource environment spec: %w", err)
	}
	if err = checkRunRevision(config, input.runRevision); err != nil {
		return uuid.Nil, err
	}
	if err = checkBaseDeployment(ctx, qtx, config, req); err != nil {
		return uuid.Nil, err
	}
	if len(regions) == 0 {
		regions = regiontarget.Enabled(resourceSpec.GetJob().GetRegions())
	}
	if err = settleVolume(ctx, authz.New(qtx), config, input.spec, d); err != nil {
		return uuid.Nil, err
	}
	targets, err := deploymentTargets(
		ctx, qtx, clusters, env.ID, request.GetVolume(), regions, string(input.platform), s.silentAfter,
	)
	if err != nil {
		return uuid.Nil, err
	}
	merged, err := jobDeploymentSnapshot(resourceSpec, input.spec, regions, source, s.defaults)
	if err != nil {
		return uuid.Nil, err
	}
	if err = recordJobVersionSettings(ctx, qtx, config, merged); err != nil {
		return uuid.Nil, err
	}
	render, err := newPlacementRenderer(ctx, qtx, locked, env.ID, s.defaults)
	if err != nil {
		return uuid.Nil, err
	}
	resolved, err := s.resolveVariables(ctx, qtx, locked, env.ID, varref.Target{}, merged.GetEnv(), source)
	if err != nil {
		return uuid.Nil, err
	}
	run, err := requestedRun(config, req, merged)
	if err != nil {
		return uuid.Nil, err
	}
	requested := uuid.Must(uuid.NewV7())
	deploymentID, err := createDeployment(ctx, qtx, &counts, newDeployment{
		params: genDb.CreateDeploymentParams{
			ResourceID:         locked.ID,
			EnvironmentID:      env.ID,
			RequestedByAuditID: requested,
			CommitSha:          sourceCommitSHA(input.commit),
			CommitDirty:        input.commit.GetDirty(),
			Trigger:            d.trigger,
			SourceDeploymentID: sourceID(source),
			IdempotencyKey:     d.idem.key,
			RequestHash:        d.idem.hash,
		},
		job:      merged,
		resolved: resolved,
		targets:  targets,
		render:   render.payload,
		run:      run,
	})
	if err != nil {
		return uuid.Nil, err
	}
	if err = checkVolumeSettings(ctx, qtx, locked.ID, env.ID, s.defaults); err != nil {
		return uuid.Nil, err
	}
	if err = bumpEnvironmentRevision(ctx, qtx, env.ID); err != nil {
		return uuid.Nil, err
	}
	if err = recordDeploymentCreated(
		ctx,
		qtx,
		requested,
		locked,
		env.ID,
		deploymentID,
		regions,
		d.trigger,
	); err != nil {
		return uuid.Nil, err
	}
	return deploymentID, nil
}

// loadJobDeploymentInput reads the version a request deploys and pins its image.
func (s *DeploymentServer) loadJobDeploymentInput(
	ctx context.Context,
	q genDb.Querier,
	req *deploymentv1.CreateDeploymentRequest,
	source *genDb.Deployment,
	resource genDb.Resource,
) (deploymentInput, error) {
	input := deploymentInput{spec: req.GetSpec(), commit: req.GetCommit(), platform: s.defaults.TargetPlatform}
	if source != nil {
		if req.GetSpec() != nil || req.GetCommit() != nil {
			return deploymentInput{}, rpcerr.NewCoded(
				connect.CodeInvalidArgument,
				"redeploy and rollback use source_deployment_id without spec or commit",
			)
		}
		var err error
		input.spec, err = converter.StoredDeploymentSpec(*source, resource.Type)
		if err != nil {
			return deploymentInput{}, fmt.Errorf("decode source deployment snapshot: %w", err)
		}
		input.commit = nil
		if source.CommitSha != nil {
			input.commit = &deploymentv1.SourceCommit{Sha: *source.CommitSha, Dirty: source.CommitDirty}
		}
		input.platform = workloadplatform.Platform(input.spec.GetJob().GetPlatform())
	}
	if input.spec.GetJob() == nil {
		return deploymentInput{}, errJobSpecRequired
	}
	build, err := pinBuildSource(
		ctx, q, s.resolver, s.registryHost, resource.ID, input.spec.GetJob().GetBuild(), input.platform,
	)
	if err != nil {
		return deploymentInput{}, err
	}
	input.spec = proto.CloneOf(input.spec)
	input.spec.GetJob().Build = build
	input.spec.GetJob().Platform = string(input.platform)
	return input, nil
}

// jobDeploymentEnvironment returns the job's configuration in the environment, creating it
// from the request's regions and schedule for a first deployment there.
func (s *DeploymentServer) jobDeploymentEnvironment(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	env genDb.Environment,
	request *deploymentv1.JobDeploymentSpec,
	regions []string,
) (genDb.ResourceEnvironment, error) {
	config, err := qtx.GetResourceEnvironment(ctx, genDb.GetResourceEnvironmentParams{
		ResourceID: resource.ID, EnvironmentID: env.ID,
	})
	if err == nil {
		return config, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return genDb.ResourceEnvironment{}, fmt.Errorf("get deployment environment: %w", err)
	}
	if len(regions) == 0 {
		return genDb.ResourceEnvironment{}, rpcerr.NewCoded(
			connect.CodeInvalidArgument,
			"choose regions for the first deployment in this environment",
		)
	}
	targets := make(map[string]*resourcev1.RegionTarget, len(regions))
	for _, region := range regions {
		size := s.defaults.Fill(nil, request.GetRegions()[region])
		targets[region] = &resourcev1.RegionTarget{Enabled: true, Cpu: size.CPU, Memory: size.Memory}
	}
	spec := &resourcev1.JobSpec{
		Regions: targets, Schedule: request.GetSchedule(), TimeZone: request.GetTimeZone(),
		TimeoutSeconds: request.TimeoutSeconds, Retries: request.Retries, Observability: request.GetObservability(),
	}
	if validateErr := validateJobSpec(spec, s.defaults); validateErr != nil {
		return genDb.ResourceEnvironment{}, validateErr
	}
	data, err := protojson.Marshal(spec)
	if err != nil {
		return genDb.ResourceEnvironment{}, fmt.Errorf("marshal initial job configuration: %w", err)
	}
	return qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{ResourceID: resource.ID,
		EnvironmentID: env.ID, WorkspaceID: resource.WorkspaceID, Spec: data, SpecVersion: specVersion})
}

// jobDeploymentSnapshot is the version a job deployment records: the source's, restricted to
// the regions, or the request merged with the configuration, with its sizes and schedule checked.
func jobDeploymentSnapshot(
	resourceSpec *resourcev1.ResourceSpec,
	requestSpec *deploymentv1.DeploymentSpec,
	regions []string,
	source *genDb.Deployment,
	defaults servicedefaults.Defaults,
) (*deploymentv1.JobDeploymentSpec, error) {
	var snapshot *deploymentv1.JobDeploymentSpec
	if source != nil {
		snapshot = proto.CloneOf(requestSpec.GetJob())
		snapshot.Regions = make(map[string]*deploymentv1.RegionDeploymentTarget, len(regions))
		for _, region := range regions {
			target := requestSpec.GetJob().GetRegions()[region]
			if target == nil {
				return nil, &invalidInputError{
					public: publicInvalidRequest, err: fmt.Errorf("%w: %s", converter.ErrRegionNotFound, region),
				}
			}
			snapshot.Regions[region] = target
		}
	} else {
		for _, target := range requestSpec.GetJob().GetRegions() {
			if jobTargetSetsReplicas(target) {
				return nil, errJobReplicas
			}
		}
		merged, err := converter.MergeJobDeploymentSpec(
			resourceSpec.GetJob(),
			requestSpec.GetJob(),
			regions,
			defaults,
		)
		if errors.Is(err, converter.ErrRegionNotFound) || errors.Is(err, converter.ErrRegionDisabled) ||
			errors.Is(err, converter.ErrRegionNotTargeted) {
			return nil, &invalidInputError{public: publicInvalidRequest, err: err}
		}
		if err != nil {
			return nil, fmt.Errorf("%w: merge job deployment spec: %w", errDesiredSpec, err)
		}
		snapshot = merged
	}
	for _, target := range snapshot.GetRegions() {
		if err := validateSize(target.GetCpu(), target.GetMemory()); err != nil {
			return nil, &invalidInputError{public: publicInvalidRequest, err: err}
		}
	}
	if err := validateJobSchedule(
		snapshot.GetSchedule(),
		snapshot.GetTimeZone(),
		defaults.JobMinInterval,
	); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// jobRegionSetsReplicas reports whether a job's region configuration sets what only a service has.
func jobRegionSetsReplicas(target *resourcev1.RegionTarget) bool {
	replicas := target.GetMinReplicas() != 0 || target.GetMaxReplicas() != 0
	return replicas || target.GetScalers() != nil
}

// jobTargetSetsReplicas reports whether a job deployment's region sizing sets what only a service has.
func jobTargetSetsReplicas(target *deploymentv1.RegionDeploymentTarget) bool {
	replicas := target.MinReplicas != nil || target.MaxReplicas != nil
	return replicas || target.GetScalers() != nil
}

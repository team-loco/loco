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

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var (
	errCronSpecRequired = rpcerr.NewCoded(connect.CodeInvalidArgument, "a cron job deploys a cron spec")
	errCronReplicas     = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a cron job runs one replica at a time: set only cpu and memory for its regions",
	)
	errCronDomain  = rpcerr.NewCoded(connect.CodeInvalidArgument, "cron jobs take no domain: they receive no traffic")
	errCronRestart = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a cron job has no replicas to restart; use Run now to start a run",
	)
	errCronFailurePolicy = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a cron job has no failure policy; set its retries and timeout",
	)
	errCronRegions = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a cron job's regions change through a deploy or loco.yaml",
	)
)

// cronDesired is what one region's placement of a cron job carries besides its version: the
// Run now requests to start, and the runs to stop, by run ID for Run now requests and by Job UID
// for scheduled runs.
type cronDesired struct {
	manualRuns    []string
	cancelRunIDs  []string
	cancelJobUIDs []string
}

// loadCronDesired reads whether a cron job is paused in the environment and, by region, the runs
// its placements carry.
func loadCronDesired(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
) (bool, map[string]cronDesired, error) {
	paused := false
	config, err := qtx.GetResourceEnvironment(ctx, genDb.GetResourceEnvironmentParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return false, nil, fmt.Errorf("get cron configuration: %w", err)
	default:
		spec, specErr := converter.DeserializeResourceSpec(config.Spec, resource.Type)
		if specErr != nil {
			return false, nil, fmt.Errorf("decode cron configuration: %w", specErr)
		}
		paused = spec.GetCron().GetPaused()
	}
	rows, err := qtx.ListCronDesiredRuns(ctx, genDb.ListCronDesiredRunsParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
	})
	if err != nil {
		return false, nil, fmt.Errorf("list the runs cron placements carry: %w", err)
	}
	desired := map[string]cronDesired{}
	for _, row := range rows {
		region := desired[row.Region]
		canceled := row.CanceledByAuditID != nil
		switch {
		case row.Trigger == genDb.CronRunTriggerManual:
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

// rerenderCronPlacements sends every placed region of a cron job in the environment its current
// pause and runs, keeping the version each region's placement holds.
func rerenderCronPlacements(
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
		return fmt.Errorf("list cron placements: %w", err)
	}
	for _, placement := range placements {
		if placement.DeploymentID == nil {
			continue
		}
		deployment, getErr := qtx.GetDeploymentByID(ctx, *placement.DeploymentID)
		if getErr != nil {
			return fmt.Errorf("get placed deployment: %w", getErr)
		}
		spec, specErr := converter.DeserializeDeploymentSpec(deployment.Spec, resource.Type)
		if specErr != nil {
			return fmt.Errorf("decode deployment %s: %w", deployment.ID, specErr)
		}
		target := placementTarget{region: placement.Region, clusterID: placement.ClusterID}
		if placeErr := placeDeployment(ctx, qtx, render, deployment, target, spec); placeErr != nil {
			return placeErr
		}
	}
	return nil
}

// validateCronSpec checks a cron job's configuration in one environment.
func validateCronSpec(spec *resourcev1.CronSpec, defaults servicedefaults.Defaults) error {
	for _, target := range spec.GetRegions() {
		if cronRegionSetsReplicas(target) {
			return errCronReplicas
		}
		size := defaults.Fill(target, nil)
		if err := validateSize(size.CPU, size.Memory); err != nil {
			return &invalidInputError{public: publicInvalidRequest, err: err}
		}
	}
	return validateCronSchedule(spec.GetSchedule(), spec.GetTimeZone(), defaults.CronMinInterval)
}

// validateCronSchedule checks that a schedule parses in its time zone and leaves at least
// minInterval seconds between runs.
func validateCronSchedule(schedule, timeZone string, minInterval int32) error {
	err := locoControllerV1.ValidateCronSchedule(schedule, timeZone, time.Duration(minInterval)*time.Second, time.Now())
	if err != nil {
		return rpcerr.New(connect.CodeInvalidArgument, err)
	}
	return nil
}

// snapshotCronSecrets records the secret values a cron version reads. A rollback, and a copy that
// changes only its size or settings, keeps the values of the version it copies; a deploy or a
// redeploy reads the environment's current values.
func snapshotCronSecrets(
	ctx context.Context,
	qtx *genDb.Queries,
	deploymentID uuid.UUID,
	params genDb.CreateDeploymentParams,
	secretEnv map[string]string,
) error {
	keepsValues := params.Trigger == genDb.DeploymentTriggerRollback || params.Trigger == genDb.DeploymentTriggerScale
	if keepsValues {
		if err := qtx.CopyDeploymentSecretSnapshot(ctx, genDb.CopyDeploymentSecretSnapshotParams{
			DeploymentID: deploymentID, SourceID: *params.SourceDeploymentID,
		}); err != nil {
			return fmt.Errorf("copy cron secrets: %w", err)
		}
		return nil
	}
	if err := qtx.SnapshotDeploymentSecrets(ctx, genDb.SnapshotDeploymentSecretsParams{
		DeploymentID: deploymentID, EnvironmentID: params.EnvironmentID, Names: varref.SecretNames(secretEnv),
	}); err != nil {
		return fmt.Errorf("snapshot cron secrets: %w", err)
	}
	return nil
}

// deploymentBuild is the build a deployment spec of any resource type runs.
func deploymentBuild(spec *deploymentv1.DeploymentSpec) *deploymentv1.BuildSource {
	if cron := spec.GetCron(); cron != nil {
		return cron.GetBuild()
	}
	return spec.GetService().GetBuild()
}

// createCronDeployment records a version of a cron job in the environment: a new deploy merges
// the request with the environment's configuration; a redeploy or rollback copies its source.
func (s *DeploymentServer) createCronDeployment(
	ctx context.Context,
	req *deploymentv1.CreateDeploymentRequest,
	resource genDb.Resource,
	env genDb.Environment,
	trigger genDb.DeploymentTrigger,
	source *genDb.Deployment,
) (*deploymentv1.CreateDeploymentResponse, error) {
	input, err := s.loadCronDeploymentInput(ctx, req, source, resource)
	if err != nil {
		return nil, err
	}
	clusters, err := eligibleClusters(ctx, s.queries, s.silentAfter, input.platform)
	if err != nil {
		return nil, fmt.Errorf("get active clusters: %w", err)
	}
	_, counts, err := workspaceLimits(ctx, s.queries, s.counts, resource.WorkspaceID)
	if err != nil {
		return nil, err
	}
	request := input.spec.GetCron()
	var deploymentID uuid.UUID
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		locked, lockErr := lockDeploymentInput(ctx, qtx, resource, env.ID, input)
		if lockErr != nil {
			return lockErr
		}
		regions := req.GetRegions()
		if source != nil && len(regions) == 0 {
			regions = slices.Sorted(maps.Keys(request.GetRegions()))
		}
		config, configErr := s.cronDeploymentEnvironment(ctx, qtx, locked, env, request, regions)
		if configErr != nil {
			return configErr
		}
		resourceSpec, specErr := converter.DeserializeResourceSpec(config.Spec, locked.Type)
		if specErr != nil {
			return fmt.Errorf("decode resource environment spec: %w", specErr)
		}
		if len(regions) == 0 {
			regions = enabledRegions(resourceSpec.GetCron().GetRegions())
		}
		targets, targetErr := placementTargets(clusters, regions, string(input.platform))
		if targetErr != nil {
			return targetErr
		}
		merged, mergeErr := cronDeploymentSnapshot(resourceSpec, input.spec, regions, source, s.defaults)
		if mergeErr != nil {
			return mergeErr
		}
		if settingsErr := recordCronVersionSettings(ctx, qtx, config, merged); settingsErr != nil {
			return settingsErr
		}
		render, renderErr := newPlacementRenderer(ctx, qtx, locked, env.ID, s.defaults)
		if renderErr != nil {
			return renderErr
		}
		resolved, resolveErr := s.resolveVariables(ctx, qtx, locked, env.ID, varref.Target{}, merged.GetEnv(), source)
		if resolveErr != nil {
			return resolveErr
		}
		requested := uuid.Must(uuid.NewV7())
		var createErr error
		deploymentID, createErr = createDeployment(ctx, qtx, &counts, newDeployment{
			params: genDb.CreateDeploymentParams{
				ResourceID:         locked.ID,
				EnvironmentID:      env.ID,
				RequestedByAuditID: requested,
				CommitSha:          sourceCommitSHA(input.commit),
				CommitDirty:        input.commit.GetDirty(),
				Trigger:            trigger,
				SourceDeploymentID: sourceID(source),
			},
			cron:     merged,
			resolved: resolved,
			targets:  targets,
			render:   render.payload,
		})
		if createErr != nil {
			return createErr
		}
		if bumpErr := bumpEnvironmentRevision(ctx, qtx, env.ID); bumpErr != nil {
			return bumpErr
		}
		return recordDeploymentCreated(ctx, qtx, requested, locked, env.ID, deploymentID, regions, trigger)
	})
	if err != nil {
		return nil, err
	}
	return &deploymentv1.CreateDeploymentResponse{DeploymentId: deploymentID.String(), Build: request.GetBuild()}, nil
}

// loadCronDeploymentInput reads the version a request deploys and pins its image.
func (s *DeploymentServer) loadCronDeploymentInput(
	ctx context.Context,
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
		input.spec, err = converter.DeserializeDeploymentSpec(source.Spec, resource.Type)
		if err != nil {
			return deploymentInput{}, fmt.Errorf("decode source deployment snapshot: %w", err)
		}
		input.commit = nil
		if source.CommitSha != nil {
			input.commit = &deploymentv1.SourceCommit{Sha: *source.CommitSha, Dirty: source.CommitDirty}
		}
		input.platform = workloadplatform.Platform(input.spec.GetCron().GetPlatform())
	}
	if input.spec.GetCron() == nil {
		return deploymentInput{}, errCronSpecRequired
	}
	build, err := pinBuildSource(
		ctx, s.queries, s.resolver, s.registryHost, resource.ID, input.spec.GetCron().GetBuild(), input.platform,
	)
	if err != nil {
		return deploymentInput{}, err
	}
	input.spec = proto.CloneOf(input.spec)
	input.spec.GetCron().Build = build
	input.spec.GetCron().Platform = string(input.platform)
	return input, nil
}

// cronDeploymentEnvironment returns the cron job's configuration in the environment, creating it
// from the request's regions and schedule for a first deployment there.
func (s *DeploymentServer) cronDeploymentEnvironment(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	env genDb.Environment,
	request *deploymentv1.CronDeploymentSpec,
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
	spec := &resourcev1.CronSpec{
		Regions: targets, Schedule: request.GetSchedule(), TimeZone: request.GetTimeZone(),
		TimeoutSeconds: request.TimeoutSeconds, Retries: request.Retries, Observability: request.GetObservability(),
	}
	if validateErr := validateCronSpec(spec, s.defaults); validateErr != nil {
		return genDb.ResourceEnvironment{}, validateErr
	}
	data, err := protojson.Marshal(spec)
	if err != nil {
		return genDb.ResourceEnvironment{}, fmt.Errorf("marshal initial cron configuration: %w", err)
	}
	return qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{ResourceID: resource.ID,
		EnvironmentID: env.ID, WorkspaceID: resource.WorkspaceID, Spec: data, SpecVersion: specVersion})
}

// cronDeploymentSnapshot is the version a cron deployment records: the source's, restricted to
// the regions, or the request merged with the configuration, with its sizes and schedule checked.
func cronDeploymentSnapshot(
	resourceSpec *resourcev1.ResourceSpec,
	requestSpec *deploymentv1.DeploymentSpec,
	regions []string,
	source *genDb.Deployment,
	defaults servicedefaults.Defaults,
) (*deploymentv1.CronDeploymentSpec, error) {
	var snapshot *deploymentv1.CronDeploymentSpec
	if source != nil {
		snapshot = proto.CloneOf(requestSpec.GetCron())
		snapshot.Regions = make(map[string]*deploymentv1.RegionDeploymentTarget, len(regions))
		for _, region := range regions {
			target := requestSpec.GetCron().GetRegions()[region]
			if target == nil {
				return nil, &invalidInputError{
					public: publicInvalidRequest, err: fmt.Errorf("%w: %s", converter.ErrRegionNotFound, region),
				}
			}
			snapshot.Regions[region] = target
		}
	} else {
		for _, target := range requestSpec.GetCron().GetRegions() {
			if cronTargetSetsReplicas(target) {
				return nil, errCronReplicas
			}
		}
		merged, err := converter.MergeCronDeploymentSpec(
			resourceSpec.GetCron(),
			requestSpec.GetCron(),
			regions,
			defaults,
		)
		if errors.Is(err, converter.ErrRegionNotFound) || errors.Is(err, converter.ErrRegionDisabled) ||
			errors.Is(err, converter.ErrRegionNotTargeted) {
			return nil, &invalidInputError{public: publicInvalidRequest, err: err}
		}
		if err != nil {
			return nil, fmt.Errorf("%w: merge cron deployment spec: %w", errDesiredSpec, err)
		}
		snapshot = merged
	}
	for _, target := range snapshot.GetRegions() {
		if err := validateSize(target.GetCpu(), target.GetMemory()); err != nil {
			return nil, &invalidInputError{public: publicInvalidRequest, err: err}
		}
	}
	if err := validateCronSchedule(
		snapshot.GetSchedule(),
		snapshot.GetTimeZone(),
		defaults.CronMinInterval,
	); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// cronRegionSetsReplicas reports whether a cron job's region configuration sets what only a service has.
func cronRegionSetsReplicas(target *resourcev1.RegionTarget) bool {
	replicas := target.GetMinReplicas() != 0 || target.GetMaxReplicas() != 0
	return replicas || target.GetScalers() != nil
}

// cronTargetSetsReplicas reports whether a cron deployment's region sizing sets what only a service has.
func cronTargetSetsReplicas(target *deploymentv1.RegionDeploymentTarget) bool {
	replicas := target.MinReplicas != nil || target.MaxReplicas != nil
	return replicas || target.GetScalers() != nil
}

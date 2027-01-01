package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/imagepath"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/pkg/varref"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/tracespan"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// placementTarget is one region a deployment rolls out to and the cluster that runs it there.
type placementTarget struct {
	region    string
	clusterID uuid.UUID
}

// newDeployment is one deployment to record: its row, its merged service spec with the
// variables as written, those variables resolved, and the regions it targets. restores marks
// the rollback a cancel starts to what its regions ran before.
type newDeployment struct {
	params  genDb.CreateDeploymentParams
	service *deploymentv1.ServiceDeploymentSpec
	// job is set in place of service for a job.
	job *deploymentv1.JobDeploymentSpec
	// storage is set in place of service for a bucket or volume, which runs on storagePlatform.
	storage         *deploymentv1.DeploymentSpec
	storagePlatform string
	resolved        varref.Resolved
	targets         []placementTarget
	render          func(spec *deploymentv1.DeploymentSpec, deploymentID uuid.UUID, region string) ([]byte, error)
	restores        bool
	// run is what the deployment stores as the resource's run settings. A deployment someone asked
	// for, by a deploy, redeploy, rollback, push or apply, sets it. A region rollout, a scale and a
	// cancel leave it nil and the stored settings as they are.
	run *resourcev1.RunSettings
	// placed marks targets that already hold the resource, such as a bucket's or volume's cluster, which takes
	// the new placement even while paused.
	placed bool
}

const deploymentRenderSpan = "deployment.render"

// lockTargetCluster refuses a target cluster that is paused or removed, unless it already holds
// the resource.
func lockTargetCluster(ctx context.Context, qtx *genDb.Queries, d newDeployment, target placementTarget) error {
	if d.placed {
		return nil
	}
	return lockAssignableCluster(ctx, qtx, target.clusterID, d.platform())
}

// createDeployment records one deployment with a placement per target region, places each
// region (or waits for the build), cancels older placements that never ran there, and prunes
// history when counts are given. The caller holds the resource's lock.
func createDeployment(
	ctx context.Context,
	qtx *genDb.Queries,
	counts *limits.Effective,
	d newDeployment,
) (uuid.UUID, error) {
	params := d.params
	if err := checkOrganizationActive(ctx, qtx, params.ResourceID); err != nil {
		return uuid.UUID{}, err
	}
	for _, target := range d.targets {
		if err := lockTargetCluster(ctx, qtx, d, target); err != nil {
			return uuid.UUID{}, err
		}
	}
	if d.run != nil {
		if err := recordRunSettings(ctx, qtx, params.ResourceID, params.EnvironmentID, d.run); err != nil {
			return uuid.UUID{}, err
		}
	}
	if d.storage == nil {
		if err := checkVolumeVersion(
			ctx, qtx, params.ResourceID, params.EnvironmentID, d.spec(), d.targets,
		); err != nil {
			return uuid.UUID{}, err
		}
	}
	admitted, admitErr := admitDeployment(ctx, qtx, d)
	if admitErr != nil {
		return uuid.UUID{}, admitErr
	}

	placementStatus := genDb.PlacementStatusDeploying
	var pendingBuild genDb.Build
	if rawBuildID := d.build().GetBuildId(); rawBuildID != "" {
		build, err := qtx.GetBuildByID(ctx, uuid.MustParse(rawBuildID))
		if err != nil {
			return uuid.Nil, err
		}
		params.BuildID = &build.ID
		// A repository build's commit is its source; a request's commit describes the caller's checkout.
		if build.SourceType == buildSourceTypeGitHub && build.GitCommit != nil {
			params.CommitSha, params.CommitDirty = build.GitCommit, false
		}
		pendingBuild = build
		if !buildStatusFinished(build.Status) {
			placementStatus = genDb.PlacementStatusPending
		}
	}
	specJSON, err := d.specJSON()
	if err != nil {
		return uuid.UUID{}, err
	}
	params.ImageRepository, params.ImageTag, params.ImageDigest = imagepath.SplitImage(d.build().GetImage())
	params.Spec = specJSON
	params.SpecVersion = specVersion
	params.PlainEnv = d.resolved.Plain
	params.SecretEnv = d.resolved.Secret
	params.Traceparent = tracing.Origin(ctx)
	deploymentID, err := qtx.CreateDeployment(ctx, params)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("failed to create deployment: %w", err)
	}

	spec := withPlainEnv(d.spec(), d.resolved.Plain)
	for _, target := range d.targets {
		if placementStatus == genDb.PlacementStatusPending {
			previous, readErr := qtx.ListDisplacedDeployments(ctx, genDb.ListDisplacedDeploymentsParams{
				ResourceID:       params.ResourceID,
				EnvironmentID:    params.EnvironmentID,
				Region:           target.region,
				NextDeploymentID: &deploymentID,
			})
			if readErr != nil {
				return uuid.Nil, readErr
			}
			if err := qtx.ReserveBuildPlacement(ctx, genDb.ReserveBuildPlacementParams{
				DeploymentID: deploymentID, ClusterID: target.clusterID, Region: target.region,
			}); err != nil {
				return uuid.Nil, fmt.Errorf("reserve build placement: %w", err)
			}
			if finishErr := finishDisplaced(ctx, qtx, previous, &deploymentID); finishErr != nil {
				return uuid.Nil, finishErr
			}
		}
		if placementStatus == genDb.PlacementStatusDeploying {
			_, renderSpan := tracing.Start(ctx, deploymentRenderSpan)
			payload, renderErr := d.render(spec, deploymentID, target.region)
			tracespan.End(renderSpan, renderErr)
			if renderErr != nil {
				return uuid.UUID{}, fmt.Errorf("%w: %w", errDesiredSpec, renderErr)
			}
			if placeErr := placePlacement(ctx, qtx, genDb.UpsertPlacementParams{
				ResourceID:    params.ResourceID,
				ClusterID:     target.clusterID,
				Region:        target.region,
				DeploymentID:  &deploymentID,
				DesiredSpec:   payload,
				EnvironmentID: params.EnvironmentID,
				SecretEnv:     d.resolved.Secret,
			}); placeErr != nil {
				return uuid.UUID{}, placeErr
			}
		}
		if err := qtx.AdmitPlacement(ctx, genDb.AdmitPlacementParams{
			DeploymentID: deploymentID, ClusterID: target.clusterID,
			AdmittedReplicas:      int32(admitted[target.clusterID].Count),
			AdmittedCpuMillicores: admitted[target.clusterID].Replica.CPU,
			AdmittedMemoryBytes:   admitted[target.clusterID].Replica.Memory,
			AdmittedNode:          admitted[target.clusterID].Node,
		}); err != nil {
			return uuid.Nil, fmt.Errorf("admit placement: %w", err)
		}
	}

	if supersedeErr := finalizeSupersededDeployments(ctx, qtx, deploymentID); supersedeErr != nil {
		return uuid.UUID{}, supersedeErr
	}

	if placementStatus == genDb.PlacementStatusPending {
		if activityErr := writeDeploymentActivity(
			ctx,
			qtx,
			deploymentID,
			activityScope{},
			buildActivity(genDb.Build{}, pendingBuild, time.Time{}),
		); activityErr != nil {
			return uuid.Nil, activityErr
		}
	}

	if counts != nil {
		if pruneErr := pruneDeploymentHistory(ctx, qtx, *counts, params); pruneErr != nil {
			return uuid.UUID{}, pruneErr
		}
	}

	slog.InfoContext(ctx, "deployment created",
		"deployment_id", deploymentID,
		"resourceId", params.ResourceID,
		"regions", targetRegions(d.targets))

	return deploymentID, nil
}

func (d newDeployment) spec() *deploymentv1.DeploymentSpec {
	if d.storage != nil {
		return d.storage
	}
	if d.job != nil {
		return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{Job: d.job}}
	}
	return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: d.service}}
}

func (d newDeployment) specJSON() ([]byte, error) {
	if volume := d.storage.GetVolume(); volume != nil {
		return deploymentSpecJSON(volume)
	}
	if bucket := d.storage.GetBucket(); bucket != nil {
		return deploymentSpecJSON(bucket)
	}
	if d.job != nil {
		return deploymentSpecJSON(d.job)
	}
	return deploymentSpecJSON(d.service)
}

// runSettings is what a service or job deployment runs, as its resource's run settings store it.
func (d newDeployment) runSettings() *resourcev1.RunSettings {
	if d.job != nil {
		return snapshotRun(d.job)
	}
	return snapshotRun(d.service)
}

func (d newDeployment) build() *deploymentv1.BuildSource {
	if d.job != nil {
		return d.job.GetBuild()
	}
	return d.service.GetBuild()
}

func (d newDeployment) platform() string {
	if d.storage != nil {
		return d.storagePlatform
	}
	if d.job != nil {
		return d.job.GetPlatform()
	}
	return d.service.GetPlatform()
}

// region is the sizing a region of the deployment runs with; a job runs one replica at a time.
func (d newDeployment) region(name string) *deploymentv1.RegionDeploymentTarget {
	if d.job == nil {
		return d.service.GetRegions()[name]
	}
	target := d.job.GetRegions()[name]
	one := int32(1)
	return &deploymentv1.RegionDeploymentTarget{
		Cpu: target.Cpu, Memory: target.Memory, MinReplicas: &one, MaxReplicas: &one,
	}
}

// placementTargets picks the cluster each region deploys to from eligibleClusters' listing.
func placementTargets(
	clusters []genDb.ListEligibleClustersRow,
	regions []string,
	platform string,
) ([]placementTarget, error) {
	targets := make([]placementTarget, 0, len(regions))
	for _, region := range regions {
		cluster, found := clusterForRegion(clusters, region)
		if !found {
			return nil, errNoActiveCluster.Detail("%s, requires %s", region, platform)
		}
		targets = append(targets, placementTarget{region: region, clusterID: cluster.ID})
	}
	return targets, nil
}

func targetRegions(targets []placementTarget) []string {
	regions := make([]string, 0, len(targets))
	for _, target := range targets {
		regions = append(regions, target.region)
	}
	return regions
}

// finalizeSupersededDeployments saves regional finish facts and their aggregate transition events.
func finalizeSupersededDeployments(
	ctx context.Context,
	qtx *genDb.Queries,
	deploymentID uuid.UUID,
) error {
	finished, err := qtx.FinishReplacedRegions(ctx, deploymentID)
	if err != nil {
		return fmt.Errorf("finish replaced regions: %w", err)
	}
	return finishDisplaced(ctx, qtx, finished, &deploymentID)
}

// recordSupersededCancel cancels the build a superseded deployment waited for, unless another
// deployment uses it, and records the deployment's cancellation.
func recordSupersededCancel(ctx context.Context, qtx *genDb.Queries, id, supersededBy uuid.UUID) error {
	canceled, err := qtx.GetDeploymentByID(ctx, id)
	if err != nil {
		return fmt.Errorf("read superseded deployment %s: %w", id, err)
	}
	canceledBy := uuid.Must(uuid.NewV7())
	if setErr := qtx.SetDeploymentCanceledBy(ctx, genDb.SetDeploymentCanceledByParams{
		ID: id, CanceledByAuditID: canceledBy,
	}); setErr != nil {
		return fmt.Errorf("record the cancel of superseded deployment %s: %w", id, setErr)
	}
	if cancelErr := cancelUnusedBuild(ctx, qtx, canceled, canceledBy); cancelErr != nil {
		return cancelErr
	}
	data := map[string]any{
		events.FieldDeploymentID: id.String(),
		events.FieldSupersededBy: supersededBy.String(),
	}
	if err := events.Observe(ctx, qtx, events.Observation{
		Type:          events.DeploymentCanceled,
		ResourceID:    new(canceled.ResourceID),
		EnvironmentID: new(canceled.EnvironmentID),
		SubjectType:   events.SubjectDeployment,
		SubjectID:     new(id),
		Data:          data,
	}); err != nil {
		return err
	}
	return audit.RecordSystem(ctx, qtx, audit.Action{
		ID:            canceledBy,
		Name:          audit.DeploymentCancelRequested,
		ResourceID:    new(canceled.ResourceID),
		EnvironmentID: new(canceled.EnvironmentID),
		Target:        audit.Target{Type: events.SubjectDeployment, ID: new(id)},
		Data:          data,
	})
}

func pruneDeploymentHistory(
	ctx context.Context,
	qtx *genDb.Queries,
	counts limits.Effective,
	params genDb.CreateDeploymentParams,
) error {
	keep, err := limits.DeploymentHistory.Get(counts)
	if err != nil {
		return err
	}
	pruned, err := qtx.PruneDeploymentHistory(ctx, genDb.PruneDeploymentHistoryParams{
		ResourceID:    params.ResourceID,
		EnvironmentID: params.EnvironmentID,
		Keep:          keep,
	})
	if err != nil {
		return fmt.Errorf("prune deployment history: %w", err)
	}
	if pruned == 0 {
		return nil
	}
	slog.InfoContext(ctx, "pruned deployment history", "resourceId", params.ResourceID, "deleted", pruned)
	return audit.RecordSystem(ctx, qtx, audit.Action{
		Name:          audit.DeploymentHistoryPruned,
		EnvironmentID: new(params.EnvironmentID),
		Target:        audit.Target{Type: events.SubjectResource, ID: new(params.ResourceID)},
		Data:          map[string]any{events.FieldDeleted: pruned, events.FieldKeep: keep},
	})
}

// retireDeployment takes one region of a deployment out of service: its placement is removed
// and canceled unless it failed. A deployment left with no region records deployment.deleted.
func retireDeployment(ctx context.Context, qtx *genDb.Queries, res genDb.Resource, live liveDeployment) error {
	before, err := qtx.GetDeploymentByID(ctx, live.ID)
	if err != nil {
		return err
	}
	if _, setErr := qtx.SetPlacementPhase(ctx, genDb.SetPlacementPhaseParams{
		Status: genDb.PlacementStatusCanceled, DeploymentID: live.ID, ClusterID: live.ClusterID,
		FromStatuses: placementStatusNames(placementLiveStatuses...),
	}); setErr != nil {
		return setErr
	}
	if removeErr := removePlacement(ctx, qtx, res.ID, live.EnvironmentID, live.ClusterID); removeErr != nil {
		return removeErr
	}
	if _, err = finishDeploymentTransition(ctx, qtx, before); err != nil {
		return fmt.Errorf("recompute retired deployment %s: %w", live.ID, err)
	}
	remaining, err := listLiveDeploymentsForResource(ctx, qtx, res.ID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(remaining, func(region liveDeployment) bool { return region.ID == live.ID }) {
		return nil
	}
	return audit.Record(ctx, qtx, audit.Action{
		Name:          audit.DeploymentDeleted,
		EnvironmentID: new(live.EnvironmentID),
		WorkspaceID:   new(res.WorkspaceID),
		ResourceID:    new(res.ID),
		Target:        audit.Target{Type: events.SubjectDeployment, ID: new(live.ID)},
		Data:          map[string]any{events.FieldResourceID: res.ID.String()},
	})
}

// placementRenderer renders the Placement spec a deployment carries in one region.
type placementRenderer struct {
	resource        genDb.Resource
	organizationID  uuid.UUID
	hostname        string
	environmentID   uuid.UUID
	environmentName string
	defaults        servicedefaults.Defaults
	// jobPaused and jobRuns are a job's pause and, by region, the runs its placements carry.
	jobPaused bool
	jobRuns   map[string]jobDesired
	// bucket is a bucket's name and keys in the environment.
	bucket genDb.Bucket
}

// newPlacementRenderer reads what rendering a resource's placements in an environment needs.
func newPlacementRenderer(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	defaults servicedefaults.Defaults,
) (placementRenderer, error) {
	owner, err := qtx.GetWorkspaceOrganizationIDByResourceID(ctx, resource.ID)
	if err != nil {
		return placementRenderer{}, err
	}
	env, err := qtx.GetEnvironmentByID(ctx, environmentID)
	if err != nil {
		return placementRenderer{}, err
	}
	hostname, err := environmentHostname(ctx, qtx, resource.ID, env.ID)
	if err != nil {
		return placementRenderer{}, err
	}
	render := placementRenderer{
		resource:        resource,
		organizationID:  owner.OrgID,
		hostname:        hostname,
		environmentID:   env.ID,
		environmentName: env.Slug,
		defaults:        defaults,
	}
	switch resource.Type {
	case genDb.ResourceTypeJob:
		render.jobPaused, render.jobRuns, err = loadJobDesired(ctx, qtx, resource, env.ID)
	case genDb.ResourceTypeBucket:
		render.bucket, err = qtx.GetBucket(ctx, genDb.GetBucketParams{ResourceID: resource.ID, EnvironmentID: env.ID})
	}
	if err != nil {
		return placementRenderer{}, fmt.Errorf("read %s placement inputs: %w", resource.Type, err)
	}
	return render, nil
}

func (r placementRenderer) payload(
	spec *deploymentv1.DeploymentSpec,
	deploymentID uuid.UUID,
	region string,
) ([]byte, error) {
	appSpec, err := r.placementSpec(spec, region, deploymentID)
	if err != nil {
		return nil, fmt.Errorf("failed to build Placement spec: %w", err)
	}
	payload, err := json.Marshal(locoControllerV1.PlacementPayload{AppSpec: appSpec})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal Placement payload: %w", err)
	}
	return payload, nil
}

var errDesiredSpec = errors.New("build desired spec")

// environmentHostname is the resource's domain in the environment, "" for none.
func environmentHostname(
	ctx context.Context,
	queries genDb.Querier,
	resourceID uuid.UUID,
	environmentID uuid.UUID,
) (string, error) {
	params := genDb.GetResourceEnvironmentDomainParams{ResourceID: resourceID, EnvironmentID: environmentID}
	hostname, err := queries.GetResourceEnvironmentDomain(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get domain: %w", err)
	}
	return hostname, nil
}

// placementSpec builds the PlacementSpec a placement carries to the controller.
func (r placementRenderer) placementSpec(
	deploymentSpec *deploymentv1.DeploymentSpec,
	region string,
	deploymentID uuid.UUID,
) (*locoControllerV1.PlacementSpec, error) {
	appSpec := &locoControllerV1.PlacementSpec{
		ResourceID:      r.resource.ID.String(),
		Slug:            r.resource.Slug,
		OrganizationID:  r.organizationID.String(),
		WorkspaceID:     r.resource.WorkspaceID.String(),
		Region:          region,
		EnvironmentID:   r.environmentID.String(),
		EnvironmentName: r.environmentName,
		DeploymentID:    deploymentID.String(),
		Disk:            r.defaults.Disk,
	}

	switch r.resource.Type {
	case genDb.ResourceTypeService:
		appSpec.Type = locoControllerV1.ResourceTypeService
		deploymentService := deploymentSpec.GetService()
		target, ok := deploymentService.GetRegions()[region]
		if !ok {
			return nil, &invalidSpecError{err: fmt.Errorf("target region %s not found in deployment spec", region)}
		}
		appSpec.ServiceSpec = &locoControllerV1.ServiceSpec{
			Deployment: converter.ProtoToServiceDeploymentSpec(deploymentSpec),
			Resources:  converter.ProtoToResourcesSpec(target),
			Volume:     placementVolume(deploymentService.GetVolume()),
		}
		if deploymentService.Port != nil {
			appSpec.ServiceSpec.Routing = converter.ProtoToRoutingSpec(
				deploymentRouting(deploymentService),
				r.hostname,
				r.defaults,
			)
		}
		policy, policyErr := deploymentFailurePolicy(deploymentService.GetFailurePolicy())
		if policyErr != nil {
			return nil, &invalidSpecError{err: policyErr}
		}
		appSpec.ServiceSpec.RestartPolicy = policy.Restart
		appSpec.ServiceSpec.DeployTimeoutSeconds = policy.DeployTimeoutSeconds

	case genDb.ResourceTypeJob:
		appSpec.Type = locoControllerV1.ResourceTypeJob
		jobSpec, err := converter.ProtoToJobSpec(deploymentSpec.GetJob(), region)
		if err != nil {
			return nil, &invalidSpecError{err: err}
		}
		desired := r.jobRuns[region]
		jobSpec.Volume = placementVolume(deploymentSpec.GetJob().GetVolume())
		jobSpec.Suspend = r.jobPaused
		jobSpec.ManualRuns = desired.manualRuns
		jobSpec.CancelRunIDs = desired.cancelRunIDs
		jobSpec.CancelJobUIDs = desired.cancelJobUIDs
		appSpec.JobSpec = jobSpec

	case genDb.ResourceTypeBucket:
		appSpec.Type = locoControllerV1.ResourceTypeBucket
		appSpec.Disk = ""
		appSpec.BucketSpec = &locoControllerV1.BucketSpec{
			BucketName:  r.bucket.BucketName,
			ExpiryRules: bucketExpiryRules(deploymentSpec.GetBucket().GetExpiryRules()),
			CORSRules:   bucketCORSRules(deploymentSpec.GetBucket().GetCorsRules()),
		}

	case genDb.ResourceTypeVolume:
		appSpec.Type = locoControllerV1.ResourceTypeVolume
		appSpec.Disk = ""
		appSpec.VolumeSpec = &locoControllerV1.VolumeSpec{
			Size: fmt.Sprintf("%dGi", deploymentSpec.GetVolume().GetSizeGib()),
		}
		if from := deploymentSpec.GetVolume().GetRestoreFrom(); from != nil {
			appSpec.VolumeSpec.RestoreFrom = &locoControllerV1.VolumeRestoreSource{
				VolumeID: from.GetVolumeId(), BackupID: from.GetBackupId(), Platform: string(r.defaults.TargetPlatform),
			}
		}

	default:
		return nil, fmt.Errorf("unknown resource type: %s", r.resource.Type)
	}

	if err := appSpec.Validate(); err != nil {
		return nil, &invalidSpecError{err: err}
	}

	return appSpec, nil
}

type invalidSpecError struct {
	err error
}

func (e *invalidSpecError) Error() string {
	return "invalid deployment spec: " + e.err.Error()
}

// Unwrap puts the public message first, so rpcerr.Public reports it rather than a coded error
// inside the cause.
func (e *invalidSpecError) Unwrap() []error {
	return []error{rpcerr.NewCoded(connect.CodeInvalidArgument, e.Error()), e.err}
}

// placeDeployment points the region's placement at an existing deployment, with the given
// spec and the variables the deployment resolved.
func placeDeployment(
	ctx context.Context,
	qtx *genDb.Queries,
	render placementRenderer,
	deployment genDb.Deployment,
	target placementTarget,
	spec *deploymentv1.DeploymentSpec,
) error {
	_, span := tracing.Start(ctx, deploymentRenderSpan)
	payload, err := render.payload(withPlainEnv(spec, deployment.PlainEnv), deployment.ID, target.region)
	tracespan.End(span, err)
	if err != nil {
		return err
	}
	return placePlacement(ctx, qtx, genDb.UpsertPlacementParams{
		ResourceID: deployment.ResourceID, EnvironmentID: deployment.EnvironmentID, Region: target.region,
		ClusterID: target.clusterID, DeploymentID: &deployment.ID, SecretEnv: deployment.SecretEnv,
		DesiredSpec: payload,
	})
}

// storedResolution is the variables a recorded deployment resolved.
func storedResolution(deployment genDb.Deployment) varref.Resolved {
	return varref.Resolved{Plain: deployment.PlainEnv, Secret: deployment.SecretEnv}
}

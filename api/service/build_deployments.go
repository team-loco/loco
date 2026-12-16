package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/proto"
)

// FinishBuildDeployments records failed or canceled builds.
func FinishBuildDeployments(ctx context.Context, qtx *genDb.Queries, buildID uuid.UUID) error {
	build, err := qtx.GetBuildByID(ctx, buildID)
	if err != nil {
		return fmt.Errorf("read finished build: %w", err)
	}
	return updateBuildingDeployments(
		ctx,
		qtx,
		build,
		[]activityEntry{finishedBuildActivity(build)},
		servicedefaults.Defaults{},
	)
}

func buildActivity(previous, current genDb.Build, stageSince time.Time) []activityEntry {
	var entries []activityEntry
	if previous.Stage != current.Stage && current.Stage != "" {
		message := map[loco.BuildStage]string{
			loco.BuildStageFetch:   "Fetching source",
			loco.BuildStagePrepare: "Preparing",
			loco.BuildStageBuild:   "Building image",
			loco.BuildStagePush:    "Pushing image",
		}[loco.BuildStage(current.Stage)]
		entries = append(entries, activityEntry{Message: message, Severity: activityInfo, At: stageSince})
	}
	if previous.Status != current.Status && buildStatusFinished(current.Status) {
		entries = append(entries, finishedBuildActivity(current))
	}
	return entries
}

func finishedBuildActivity(build genDb.Build) activityEntry {
	entry := activityEntry{}
	switch build.Status {
	case genDb.BuildStatusSucceeded:
		entry.Message, entry.Severity = "Build succeeded", activityOK
	case genDb.BuildStatusFailed:
		entry.Message, entry.Detail, entry.Severity = "Build failed", build.Message, activityError
	case genDb.BuildStatusCanceled:
		entry.Message, entry.Severity = "Build canceled", activityWarn
	}
	if build.FinishedAt != nil {
		entry.At = *build.FinishedAt
	}
	return entry
}

// updateBuildingDeployments moves the deployments waiting for a finished build on: each pending
// placement is placed with the built image, or fails or is canceled with the build, under the
// audit record that canceled the build.
func updateBuildingDeployments(
	ctx context.Context,
	qtx *genDb.Queries,
	build genDb.Build,
	entries []activityEntry,
	defaults servicedefaults.Defaults,
) error {
	deployments, err := qtx.ListBuildingDeployments(ctx, build.ID)
	if err != nil {
		return fmt.Errorf("list building deployments: %w", err)
	}
	for _, deployment := range deployments {
		if err := writeDeploymentActivity(ctx, qtx, deployment.ID, activityScope{}, entries); err != nil {
			return err
		}
		if !buildStatusFinished(build.Status) {
			continue
		}
		placements, err := qtx.ListDeploymentPlacements(ctx, deployment.ID)
		if err != nil {
			return fmt.Errorf("list building placements: %w", err)
		}
		status := map[genDb.BuildStatus]genDb.PlacementStatus{
			genDb.BuildStatusSucceeded: genDb.PlacementStatusDeploying,
			genDb.BuildStatusFailed:    genDb.PlacementStatusFailed,
			genDb.BuildStatusCanceled:  genDb.PlacementStatusCanceled,
		}[build.Status]
		if build.Status == genDb.BuildStatusSucceeded {
			if placeErr := placeBuiltDeployment(ctx, qtx, deployment, placements, build, defaults); placeErr != nil {
				return placeErr
			}
		}
		if build.Status != genDb.BuildStatusSucceeded {
			for _, placement := range placements {
				if placement.Status != genDb.PlacementStatusPending {
					continue
				}
				payload := []byte("{}")
				if build.Status == genDb.BuildStatusFailed {
					payload, err = json.Marshal(rolloutSnapshot{Problem: &agentv1.ProblemReport{
						Reason: string(
							loco.ProblemBuildFailed,
						),
						Detail: build.Message,
						Since:  optionalTimestamp(build.FinishedAt),
					}})
					if err != nil {
						return err
					}
				}
				if err := qtx.FinishPendingRegion(ctx, genDb.FinishPendingRegionParams{
					DeploymentID: &deployment.ID, ClusterID: placement.ClusterID, Outcome: status, Snapshot: payload,
				}); err != nil {
					return fmt.Errorf("finish build region: %w", err)
				}
			}
		}
		if build.CanceledByAuditID != nil {
			if err := qtx.SetDeploymentCanceledBy(ctx, genDb.SetDeploymentCanceledByParams{
				ID: deployment.ID, CanceledByAuditID: *build.CanceledByAuditID,
			}); err != nil {
				return fmt.Errorf("record the cancel of deployment %s with its build: %w", deployment.ID, err)
			}
		}
		cause := transitionCause{message: build.Message}
		if build.Status == genDb.BuildStatusFailed {
			cause.reason = string(loco.ProblemBuildFailed)
		}
		if err := recordDeploymentStatus(ctx, qtx, deployment, cause); err != nil {
			return err
		}
	}
	return nil
}

func placeBuiltDeployment(
	ctx context.Context,
	qtx *genDb.Queries,
	deployment genDb.Deployment,
	placements []genDb.DeploymentRegion,
	build genDb.Build,
	defaults servicedefaults.Defaults,
) error {
	resource, err := qtx.GetResourceByID(ctx, deployment.ResourceID)
	if err != nil {
		return fmt.Errorf("read build deployment resource: %w", err)
	}
	spec, err := converter.StoredDeploymentSpec(deployment, resource.Type)
	if err != nil {
		return err
	}
	render, err := newPlacementRenderer(ctx, qtx, resource, deployment.EnvironmentID, defaults)
	if err != nil {
		return err
	}
	image := buildImage(build)
	deploymentBuild(spec).Image = image
	for _, placement := range placements {
		if placement.Status != genDb.PlacementStatusPending {
			continue
		}
		target := placementTarget{region: placement.Region, clusterID: placement.ClusterID}
		running, unchanged, err := runningUnchanged(ctx, qtx, deployment, resource.Type, target, build)
		if err != nil {
			return err
		}
		if unchanged {
			if err := keepRunning(ctx, qtx, deployment.ID, target, running); err != nil {
				return err
			}
			continue
		}
		if err := placeDeployment(ctx, qtx, render, deployment, target, spec); err != nil {
			return err
		}
		if err := finalizeSupersededDeployments(ctx, qtx, deployment.ID); err != nil {
			return err
		}
	}
	return qtx.SetDeploymentBuildImage(ctx, genDb.SetDeploymentBuildImageParams{
		ID:          deployment.ID,
		ImageDigest: *build.ImageDigest,
	})
}

// runningUnchanged returns the deployment a region runs when a deploy or push would roll out
// nothing new there: the region is running and fully deployed, its deployment has the build's
// image digest, the same spec apart from the build and the same variables, and no secret it reads
// changed since it was placed or restarted. Rollbacks, redeploys and scales always roll out.
func runningUnchanged(
	ctx context.Context,
	qtx *genDb.Queries,
	deployment genDb.Deployment,
	resourceType genDb.ResourceType,
	target placementTarget,
	build genDb.Build,
) (uuid.UUID, bool, error) {
	if !rollsOutOnlyChanges(deployment.Trigger) || build.ImageDigest == nil {
		return uuid.Nil, false, nil
	}
	placement, err := qtx.GetResourceEnvironmentPlacement(ctx, genDb.GetResourceEnvironmentPlacementParams{
		ResourceID: deployment.ResourceID, EnvironmentID: deployment.EnvironmentID, ClusterID: target.clusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("read the placement of region %s: %w", target.region, err)
	}
	if !placementRunsDeployed(placement) {
		return uuid.Nil, false, nil
	}
	running, err := qtx.GetDeploymentByID(ctx, *placement.DeploymentID)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("read running deployment %s: %w", *placement.DeploymentID, err)
	}
	sameImage := running.ImageRepository == build.ImageRepository && running.ImageDigest == *build.ImageDigest
	sameEnv := maps.Equal(running.PlainEnv, deployment.PlainEnv) && maps.Equal(running.SecretEnv, deployment.SecretEnv)
	if !sameImage || !sameEnv {
		return uuid.Nil, false, nil
	}
	sameSpec, err := sameSpecApartFromBuild(running, deployment, resourceType)
	if err != nil || !sameSpec {
		return uuid.Nil, false, err
	}
	secrets := varref.SecretNames(running.SecretEnv)
	if len(secrets) == 0 {
		return running.ID, true, nil
	}
	since := *placement.PlacedAt
	if placement.RestartedAt != nil && placement.RestartedAt.After(since) {
		since = *placement.RestartedAt
	}
	changed, err := qtx.SecretsChangedSince(ctx, genDb.SecretsChangedSinceParams{
		EnvironmentID: deployment.EnvironmentID, Names: secrets, Since: since,
	})
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("read secret changes: %w", err)
	}
	return running.ID, !changed, nil
}

// rollsOutOnlyChanges is whether deployments with the trigger skip the regions they would not change.
func rollsOutOnlyChanges(trigger genDb.DeploymentTrigger) bool {
	return trigger == genDb.DeploymentTriggerDeploy || trigger == genDb.DeploymentTriggerPush
}

// placementRunsDeployed is whether the placement runs a deployment that finished rolling out and is healthy.
func placementRunsDeployed(placement genDb.Placement) bool {
	live := placement.DeploymentID != nil && placement.DesiredSpec != nil && !placement.DesiredDeleted
	return live && placement.PlacedAt != nil && placement.Deployed && placement.Status == genDb.PlacementStatusRunning
}

func sameSpecApartFromBuild(running, next genDb.Deployment, resourceType genDb.ResourceType) (bool, error) {
	runningSpec, err := converter.DeserializeDeploymentSpec(running.Spec, resourceType)
	if err != nil {
		return false, fmt.Errorf("deployment %s spec: %w", running.ID, err)
	}
	nextSpec, err := converter.DeserializeDeploymentSpec(next.Spec, resourceType)
	if err != nil {
		return false, fmt.Errorf("deployment %s spec: %w", next.ID, err)
	}
	for _, spec := range []*deploymentv1.DeploymentSpec{runningSpec, nextSpec} {
		if build := deploymentBuild(spec); build != nil {
			build.Image, build.BuildId = "", nil
		}
	}
	return proto.Equal(runningSpec, nextSpec), nil
}

// keepRunning ends a region of the deployment that waits for its build without a rollout, as
// superseded by the deployment that already runs it, and says so in the deployment's activity.
func keepRunning(
	ctx context.Context,
	qtx *genDb.Queries,
	deploymentID uuid.UUID,
	target placementTarget,
	running uuid.UUID,
) error {
	if err := qtx.FinishPendingRegion(ctx, genDb.FinishPendingRegionParams{
		DeploymentID: &deploymentID, ClusterID: target.clusterID, Outcome: genDb.PlacementStatusSuperseded,
		Snapshot: []byte("{}"), SupersededBy: &running,
	}); err != nil {
		return fmt.Errorf("finish unchanged region %s: %w", target.region, err)
	}
	entry := activityEntry{
		Message: "Unchanged",
		Detail: fmt.Sprintf(
			"deployment %s already runs this image and configuration, so nothing rolled out",
			running,
		),
		Severity: activityOK,
	}
	scope := activityScope{clusterID: &target.clusterID, region: target.region}
	return writeDeploymentActivity(ctx, qtx, deploymentID, scope, []activityEntry{entry})
}

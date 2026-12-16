package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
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
		keptAll := false
		if build.Status == genDb.BuildStatusSucceeded {
			keptAll, err = placeBuiltDeployment(ctx, qtx, deployment, placements, build, defaults)
			if err != nil {
				return err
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
		if keptAll {
			if err := finishKeptDeployment(ctx, qtx, deployment, true); err != nil {
				return err
			}
			continue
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
) (bool, error) {
	resource, err := qtx.GetResourceByID(ctx, deployment.ResourceID)
	if err != nil {
		return false, fmt.Errorf("read build deployment resource: %w", err)
	}
	spec, err := converter.StoredDeploymentSpec(deployment, resource.Type)
	if err != nil {
		return false, err
	}
	render, err := newPlacementRenderer(ctx, qtx, resource, deployment.EnvironmentID, defaults)
	if err != nil {
		return false, err
	}
	image := buildImage(build)
	deploymentBuild(spec).Image = image
	next := candidate{
		deploymentID: deployment.ID, resourceID: deployment.ResourceID, environmentID: deployment.EnvironmentID,
		trigger: deployment.Trigger, secretEnv: deployment.SecretEnv,
		spec: withPlainEnv(spec, deployment.PlainEnv), render: render.payload,
	}
	kept, placed := false, false
	for _, placement := range placements {
		if placement.Status != genDb.PlacementStatusPending {
			continue
		}
		target := placementTarget{region: placement.Region, clusterID: placement.ClusterID}
		running, keep, err := next.keptBy(ctx, qtx, target)
		if err != nil {
			return false, err
		}
		if keep {
			kept = true
			if err := keepRunning(ctx, qtx, deployment.ID, target, running); err != nil {
				return false, err
			}
			continue
		}
		placed = true
		if err := placeDeployment(ctx, qtx, render, deployment, target, spec); err != nil {
			return false, err
		}
		if err := finalizeSupersededDeployments(ctx, qtx, deployment.ID); err != nil {
			return false, err
		}
	}
	return kept && !placed, qtx.SetDeploymentBuildImage(ctx, genDb.SetDeploymentBuildImageParams{
		ID:          deployment.ID,
		ImageDigest: *build.ImageDigest,
	})
}

// candidate is a deployment a deploy or push is about to place in a region: render produces its
// placement payload from spec, which carries the built image and the resolved plain variables.
type candidate struct {
	deploymentID  uuid.UUID
	resourceID    uuid.UUID
	environmentID uuid.UUID
	trigger       genDb.DeploymentTrigger
	secretEnv     map[string]string
	spec          *deploymentv1.DeploymentSpec
	render        func(spec *deploymentv1.DeploymentSpec, deploymentID uuid.UUID, region string) ([]byte, error)
}

// keptBy returns the deployment the target region runs when placing the candidate there would
// change nothing: the region runs a settled deployment, the candidate renders the payload the
// cluster already has, reads the same secret variables, and no secret they read changed since the
// region was placed or restarted. Rollbacks, redeploys and scales always roll out.
func (c candidate) keptBy(ctx context.Context, qtx *genDb.Queries, target placementTarget) (uuid.UUID, bool, error) {
	if !rollsOutOnlyChanges(c.trigger) {
		return uuid.Nil, false, nil
	}
	placement, err := qtx.GetResourceEnvironmentPlacement(ctx, genDb.GetResourceEnvironmentPlacementParams{
		ResourceID: c.resourceID, EnvironmentID: c.environmentID, ClusterID: target.clusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("read the placement of region %s: %w", target.region, err)
	}
	if !settled(placement) || !maps.Equal(placement.SecretEnv, c.secretEnv) {
		return uuid.Nil, false, nil
	}
	same, err := c.rendersAs(placement, target.region)
	if err != nil || !same {
		return uuid.Nil, false, err
	}
	changed, err := secretsChangedSincePlaced(ctx, qtx, placement)
	if err != nil || changed {
		return uuid.Nil, false, err
	}
	return *placement.DeploymentID, true, nil
}

// rendersAs is whether the candidate, rendered as the placement's deployment, has the placement's payload.
func (c candidate) rendersAs(placement genDb.Placement, region string) (bool, error) {
	payload, err := c.render(c.spec, *placement.DeploymentID, region)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errDesiredSpec, err)
	}
	var next, current map[string]map[string]any
	if err = json.Unmarshal(payload, &next); err != nil {
		return false, fmt.Errorf("decode rendered payload: %w", err)
	}
	if err = json.Unmarshal(placement.DesiredSpec, &current); err != nil {
		return false, fmt.Errorf("decode placement payload: %w", err)
	}
	// A restart stamps the placement's payload, and placing a deployment there keeps the stamp.
	if restartedAt, restarted := current[placementAppSpec][placementRestartedAt]; restarted {
		next[placementAppSpec][placementRestartedAt] = restartedAt
	}
	return reflect.DeepEqual(next, current), nil
}

const (
	placementAppSpec     = "app_spec"
	placementRestartedAt = "restartedAt"
)

// rollsOutOnlyChanges is whether deployments with the trigger skip the regions they would not change.
func rollsOutOnlyChanges(trigger genDb.DeploymentTrigger) bool {
	return trigger == genDb.DeploymentTriggerDeploy || trigger == genDb.DeploymentTriggerPush
}

// settled is whether the placement runs a deployment that finished rolling out and is healthy.
func settled(placement genDb.Placement) bool {
	placed := placement.DeploymentID != nil && placement.PlacedAt != nil
	live := placement.DesiredSpec != nil && !placement.DesiredDeleted
	healthy := placement.Deployed && placement.Status == genDb.PlacementStatusRunning
	return placed && live && healthy
}

// secretsChangedSincePlaced is whether a secret the placement reads changed after its last placement or restart.
func secretsChangedSincePlaced(ctx context.Context, qtx *genDb.Queries, placement genDb.Placement) (bool, error) {
	secrets := varref.SecretNames(placement.SecretEnv)
	if len(secrets) == 0 {
		return false, nil
	}
	since := *placement.PlacedAt
	if placement.RestartedAt != nil && placement.RestartedAt.After(since) {
		since = *placement.RestartedAt
	}
	changed, err := qtx.SecretsChangedSince(ctx, genDb.SecretsChangedSinceParams{
		EnvironmentID: placement.EnvironmentID, Names: secrets, Since: since,
	})
	if err != nil {
		return false, fmt.Errorf("read secret changes: %w", err)
	}
	return changed, nil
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

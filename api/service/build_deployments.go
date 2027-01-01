package service

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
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
		end, err := finishedBuildEnd(ctx, qtx, deployment, build)
		if err != nil {
			return err
		}
		if end.status == genDb.PlacementStatusDeploying {
			if placeErr := placeBuiltDeployment(ctx, qtx, deployment, placements, build, defaults); placeErr != nil {
				return placeErr
			}
		} else {
			for _, placement := range placements {
				if placement.Status != genDb.PlacementStatusPending {
					continue
				}
				payload := []byte("{}")
				if end.status == genDb.PlacementStatusFailed {
					payload, err = json.Marshal(rolloutSnapshot{Problem: &agentv1.ProblemReport{
						Reason: string(end.reason),
						Detail: end.message,
						Since:  optionalTimestamp(build.FinishedAt),
					}})
					if err != nil {
						return err
					}
				}
				if err := qtx.FinishPendingRegion(ctx, genDb.FinishPendingRegionParams{
					DeploymentID: &deployment.ID,
					ClusterID:    placement.ClusterID,
					Outcome:      end.status,
					Snapshot:     payload,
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
		cause := transitionCause{message: end.message, reason: string(end.reason)}
		if err := recordDeploymentStatus(ctx, qtx, deployment, cause); err != nil {
			return err
		}
	}
	return nil
}

// buildEnd is what a finished build makes of a deployment that waits for it: deploying, or failed or
// canceled for a reason.
type buildEnd struct {
	status  genDb.PlacementStatus
	reason  loco.ProblemReason
	message string
}

// finishedBuildEnd fails a deployment whose build failed, or whose image cannot run with its volume.
func finishedBuildEnd(
	ctx context.Context, qtx *genDb.Queries, deployment genDb.Deployment, build genDb.Build,
) (buildEnd, error) {
	switch build.Status {
	case genDb.BuildStatusFailed:
		return buildEnd{genDb.PlacementStatusFailed, loco.ProblemBuildFailed, build.Message}, nil
	case genDb.BuildStatusCanceled:
		return buildEnd{status: genDb.PlacementStatusCanceled, message: build.Message}, nil
	}
	resource, err := qtx.GetResourceByID(ctx, deployment.ResourceID)
	if err != nil {
		return buildEnd{}, fmt.Errorf("read build deployment resource: %w", err)
	}
	spec, err := converter.StoredDeploymentSpec(deployment, resource.Type)
	if err != nil {
		return buildEnd{}, err
	}
	refusal, err := imageVolumesRefusal(ctx, qtx, deploymentBuild(spec), deploymentVolume(spec))
	if err != nil {
		return buildEnd{}, err
	}
	if refusal != "" {
		return buildEnd{genDb.PlacementStatusFailed, loco.ProblemConfigError, refusal}, nil
	}
	return buildEnd{status: genDb.PlacementStatusDeploying, message: build.Message}, nil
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

package service

import (
	"context"
	"fmt"
	"slices"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/tracespan"
	"google.golang.org/protobuf/proto"
)

// applyAll performs the operations in applyOrder.
func (a *applier) applyAll(
	ctx context.Context,
	qtx *genDb.Queries,
	operations []configplan.Operation,
	maxSecretBytes int64,
) error {
	if err := a.leaveVolumes(ctx, qtx, operations); err != nil {
		return err
	}
	for _, op := range applyOrder(operations) {
		if op.Type != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET {
			if err := a.refreshReferences(ctx, qtx, maxSecretBytes); err != nil {
				return err
			}
		}
		opCtx, span := startServiceSpan(ctx, op.Service)
		err := a.apply(opCtx, qtx, op)
		tracespan.End(span, err)
		if err != nil {
			return err
		}
	}
	return a.refreshReferences(ctx, qtx, maxSecretBytes)
}

// createStorage creates a bucket or volume the file declares and places it in the environment.
func (a *applier) createStorage(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	principal, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	resourceType := genDb.ResourceTypeBucket
	if op.Desired.Volume != nil {
		resourceType = genDb.ResourceTypeVolume
	}
	resourceID, err := qtx.CreateResource(ctx, genDb.CreateResourceParams{
		WorkspaceID: a.env.WorkspaceID,
		CreatedBy:   principal.ActorID,
		Slug:        op.Service,
		Name:        op.Service,
		Type:        resourceType,
	})
	if keyErr := resourceKeyConflict(err, op.Service, op.Service); keyErr != nil {
		return keyErr
	}
	if err != nil {
		return fmt.Errorf("create resource: %w", err)
	}
	if err = qtx.SetResourcePartial(
		ctx,
		genDb.SetResourcePartialParams{ID: resourceID, Partial: &a.partial},
	); err != nil {
		return fmt.Errorf("set resource partial: %w", err)
	}
	res, err := qtx.GetResourceByID(ctx, resourceID)
	if err != nil {
		return fmt.Errorf("get resource: %w", err)
	}
	actionID := uuid.Must(uuid.NewV7())
	if err = a.addStorage(ctx, qtx, res, op.Desired, actionID); err != nil {
		return err
	}
	return audit.Record(ctx, qtx, audit.Action{
		ID:          actionID,
		Name:        audit.ResourceCreated,
		WorkspaceID: new(a.env.WorkspaceID),
		Target:      audit.Target{Type: events.SubjectResource, ID: new(resourceID)},
		Data:        map[string]any{events.FieldName: op.Service, events.FieldPartial: a.partial},
	})
}

// updateStorage adds an existing bucket or volume to the environment, or stores its new settings there
// and places it again on the cluster that holds it.
func (a *applier) updateStorage(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	op configplan.Operation,
) error {
	actionID := uuid.Must(uuid.NewV7())
	if _, here := a.live.configurations[res.ID]; !here {
		if err := a.addStorage(ctx, qtx, res, op.Desired, actionID); err != nil {
			return err
		}
	} else if len(op.Changes) > 0 {
		if err := a.replaceStorage(ctx, qtx, res, op.Desired); err != nil {
			return err
		}
	}
	return audit.Record(ctx, qtx, audit.Action{
		ID:            actionID,
		Name:          audit.ResourceUpdated,
		EnvironmentID: new(a.env.ID),
		WorkspaceID:   new(res.WorkspaceID),
		Target:        audit.Target{Type: events.SubjectResource, ID: new(res.ID)},
		Changes:       planChanges(op),
		Data:          map[string]any{events.FieldPartial: a.partial, events.FieldPaths: changePaths(op)},
	})
}

// addStorage stores the settings of a bucket or volume in the environment and creates it there.
func (a *applier) addStorage(
	ctx context.Context, qtx *genDb.Queries, res genDb.Resource, desired configplan.State, actionID uuid.UUID,
) error {
	if desired.Volume != nil {
		return a.addVolume(ctx, qtx, res, desired.Volume)
	}
	return a.addBucket(ctx, qtx, res, desired.Bucket, actionID)
}

// replaceStorage stores the new settings of a bucket or volume and places it again.
func (a *applier) replaceStorage(
	ctx context.Context, qtx *genDb.Queries, res genDb.Resource, desired configplan.State,
) error {
	if desired.Volume != nil {
		return a.resizeVolume(ctx, qtx, res, desired.Volume)
	}
	return a.replaceBucket(ctx, qtx, res, desired.Bucket)
}

// replaceBucket stores the bucket's configuration in the environment and places it again.
func (a *applier) replaceBucket(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	bucket *configplan.Bucket,
) error {
	if err := a.storeStorage(ctx, qtx, res, bucketSpecFor(bucket)); err != nil {
		return err
	}
	deploymentID, err := a.placer.replaceStorage(ctx, qtx, res, a.env.ID)
	if err != nil {
		return err
	}
	a.recordStorageStarted(res, bucket.Region, deploymentID)
	return bumpEnvironmentRevision(ctx, qtx, a.env.ID)
}

// addBucket stores the bucket's configuration in the environment and creates it there: its
// endpoint, its keys and its placement.
func (a *applier) addBucket(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	bucket *configplan.Bucket,
	actionID uuid.UUID,
) error {
	spec := bucketSpecFor(bucket)
	if err := a.storeStorage(ctx, qtx, res, spec); err != nil {
		return err
	}
	deploymentID, err := a.placer.createBucket(ctx, qtx, a.bucketKeys, res, spec, actionID)
	if err != nil {
		return err
	}
	a.referencesStale = true
	a.recordStorageStarted(res, bucket.Region, deploymentID)
	return bumpEnvironmentRevision(ctx, qtx, a.env.ID)
}

// storeStorage writes the settings of a bucket or volume in the environment.
func (a *applier) storeStorage(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	spec proto.Message,
) error {
	specJSON, err := deploymentSpecJSON(spec)
	if err != nil {
		return err
	}
	if _, err = qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{
		ResourceID: res.ID, EnvironmentID: a.env.ID, WorkspaceID: res.WorkspaceID,
		Spec: specJSON, SpecVersion: specVersion,
	}); err != nil {
		return fmt.Errorf("store settings: %w", err)
	}
	return nil
}

// recordStorageStarted lists the new deployment of a bucket or volume among the apply's started
// deployments, so loco deploy --wait waits for it to be ready.
func (a *applier) recordStorageStarted(res genDb.Resource, region string, deploymentID uuid.UUID) {
	a.started = append(a.started, &planv1.StartedDeployment{
		Service: res.Slug, Regions: []string{region}, DeploymentId: deploymentID.String(),
	})
}

// refreshReferences resolves the file's variables again once the apply has added buckets, whose
// endpoint and keys exist only now.
func (a *applier) refreshReferences(ctx context.Context, qtx *genDb.Queries, maxSecretBytes int64) error {
	if !a.referencesStale {
		return nil
	}
	references, err := loadVariableReferences(ctx, qtx, a.env.WorkspaceID, a.env.ID)
	if err != nil {
		return err
	}
	resolved, errs := configplan.ResolveReferences(references.environment, references.sizes, maxSecretBytes, a.desired)
	if len(errs) > 0 {
		return fmt.Errorf("resolve references to the new buckets: %s: %w", errs[0].Service, errs[0].Err)
	}
	a.resolved = resolved
	a.referencesStale = false
	return nil
}

// addsBuckets reports whether the operations create a bucket in the environment, which needs
// the environment's data key for the bucket's keys.
func addsBuckets(operations []configplan.Operation, live liveEnvironment) bool {
	return slices.ContainsFunc(operations, func(op configplan.Operation) bool {
		if op.Type != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET || op.Kind == configplan.KindDelete {
			return false
		}
		_, here := live.configurations[live.resources[op.Service].ID]
		return op.Kind == configplan.KindCreate || !here
	})
}

func bucketSpecFor(bucket *configplan.Bucket) *deploymentv1.BucketSpec {
	rules := make([]*deploymentv1.BucketExpiryRule, 0, len(bucket.Expire))
	for _, rule := range bucket.Expire {
		rules = append(rules, &deploymentv1.BucketExpiryRule{Prefix: rule.Folder, Days: rule.Days})
	}
	return &deploymentv1.BucketSpec{Region: bucket.Region, ExpiryRules: rules, CorsRules: bucket.CORS}
}

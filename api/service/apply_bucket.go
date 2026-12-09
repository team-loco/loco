package service

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/tracespan"
)

// applyAll performs the operations, buckets first, so the services that refer to a new bucket
// deploy with its endpoint and keys.
func (a *applier) applyAll(
	ctx context.Context,
	qtx *genDb.Queries,
	operations []configplan.Operation,
	maxSecretBytes int64,
) error {
	for _, op := range bucketsFirst(operations) {
		if op.Type != configplan.TypeBucket {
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

// createBucket creates a bucket the file declares and places it in the environment.
func (a *applier) createBucket(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	principal, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	resourceID, err := qtx.CreateResource(ctx, genDb.CreateResourceParams{
		WorkspaceID: a.env.WorkspaceID,
		CreatedBy:   principal.ActorID,
		Slug:        op.Service,
		Name:        op.Service,
		Type:        genDb.ResourceTypeBucket,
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
	if err = a.addBucket(ctx, qtx, res, op.Desired.Bucket, actionID); err != nil {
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

// updateBucket adds an existing bucket to the environment, or replaces its expiry rules there.
func (a *applier) updateBucket(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	op configplan.Operation,
) error {
	actionID := uuid.Must(uuid.NewV7())
	if _, here := a.live.configurations[res.ID]; !here {
		if err := a.addBucket(ctx, qtx, res, op.Desired.Bucket, actionID); err != nil {
			return err
		}
	} else if slices.ContainsFunc(op.Changes, changesExpiry) {
		rules := bucketSpecFor(op.Desired.Bucket).GetExpiryRules()
		if _, err := a.placer.setBucketExpiryRules(ctx, qtx, res, a.env.ID, rules); err != nil {
			return err
		}
		if err := bumpEnvironmentRevision(ctx, qtx, a.env.ID); err != nil {
			return err
		}
		if err := a.recordBucketStarted(ctx, qtx, res, op.Desired.Bucket.Region); err != nil {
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

func changesExpiry(change configplan.Change) bool {
	return change.Path == configplan.PathExpire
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
	specJSON, err := protojson.Marshal(spec)
	if err != nil {
		return fmt.Errorf("marshal bucket spec: %w", err)
	}
	if _, err = qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{
		ResourceID: res.ID, EnvironmentID: a.env.ID, WorkspaceID: res.WorkspaceID,
		Spec: specJSON, SpecVersion: specVersion,
	}); err != nil {
		return fmt.Errorf("create bucket environment: %w", err)
	}
	if err = a.placer.createBucket(ctx, qtx, a.bucketKeys, res, spec, actionID); err != nil {
		return err
	}
	a.referencesStale = true
	if err = bumpEnvironmentRevision(ctx, qtx, a.env.ID); err != nil {
		return err
	}
	return a.recordBucketStarted(ctx, qtx, res, bucket.Region)
}

// recordBucketStarted lists the deployment the bucket placer just made among the apply's
// started deployments, so loco deploy --wait waits for the bucket to be ready.
func (a *applier) recordBucketStarted(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	region string,
) error {
	deployment, err := qtx.GetNewestEnvironmentDeployment(ctx, genDb.GetNewestEnvironmentDeploymentParams{
		ResourceID: res.ID, EnvironmentID: a.env.ID,
	})
	if err != nil {
		return fmt.Errorf("get bucket deployment: %w", err)
	}
	a.started = append(a.started, &planv1.StartedDeployment{
		Service: res.Slug, Regions: []string{region}, DeploymentId: deployment.ID.String(),
	})
	return nil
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
		if op.Type != configplan.TypeBucket || op.Kind == configplan.KindDelete {
			return false
		}
		_, here := live.configurations[live.resources[op.Service].ID]
		return op.Kind == configplan.KindCreate || !here
	})
}

// bucketsFirst orders the operations so buckets exist before the services that refer to them deploy.
func bucketsFirst(operations []configplan.Operation) []configplan.Operation {
	isBucket := func(op configplan.Operation) bool { return op.Type == configplan.TypeBucket }
	ordered := slices.DeleteFunc(slices.Clone(operations), func(op configplan.Operation) bool { return !isBucket(op) })
	return append(ordered, slices.DeleteFunc(slices.Clone(operations), isBucket)...)
}

func bucketSpecFor(bucket *configplan.Bucket) *deploymentv1.BucketSpec {
	rules := make([]*deploymentv1.BucketExpiryRule, 0, len(bucket.Expire))
	for _, rule := range bucket.Expire {
		rules = append(rules, &deploymentv1.BucketExpiryRule{Prefix: rule.Folder, Days: rule.Days})
	}
	return &deploymentv1.BucketSpec{Region: bucket.Region, ExpiryRules: rules}
}

// liveBucketState is a bucket as the environment holds it.
func liveBucketState(spec *deploymentv1.BucketSpec) configplan.State {
	rules := make([]locofile.BucketExpiryRule, 0, len(spec.GetExpiryRules()))
	for _, rule := range spec.GetExpiryRules() {
		rules = append(rules, locofile.BucketExpiryRule{Folder: rule.GetPrefix(), Days: rule.GetDays()})
	}
	return configplan.State{
		Bucket: &configplan.Bucket{Region: spec.GetRegion(), Expire: configplan.SortedExpiryRules(rules)},
	}
}

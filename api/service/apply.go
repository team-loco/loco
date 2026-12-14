package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/purge"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/tracespan"
)

const (
	applyPlanSpan    = "apply.plan"
	applyServiceSpan = "apply.service"
	serviceNameAttr  = "loco.service.name"
)

var (
	errPlanHasErrors          = errors.New("the plan has errors")
	errRevisionMoved          = errors.New("the environment changed since the plan was computed")
	errConfirmationRequired   = errors.New("the plan has operations that need a confirmation")
	errBuildServiceUnknown    = errors.New("the file does not run the service in this environment")
	errBuildServiceHasImage   = errors.New("the service runs a public image and takes no build")
	errBuildServiceNotCreated = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the service has no resource yet; apply the file before building it",
	)
	errImagesMoved         = errors.New("an image reference resolves to another digest than the plan showed")
	errProvisionWithBuilds = errors.New("an apply provisions services or deploys builds, not both")
	errProvisionNotPlanned = errors.New("the plan does not create the service")
)

// authorizePlannedBucketKeys refuses a plan whose variables read a bucket's secret key the caller may
// not reveal.
func (s *PlanServer) authorizePlannedBucketKeys(ctx context.Context, planned *plannedFile) error {
	for _, name := range slices.Sorted(maps.Keys(planned.plan.Resolved)) {
		if err := authorizeBucketKeys(ctx, s.queries, planned.env.ID, planned.plan.Resolved[name].Secret); err != nil {
			return err
		}
	}
	return nil
}

// Apply re-plans the file against the environment and performs the plan's operations in one
// transaction. It needs workspace write, and resource admin on every service the plan deletes.
func (s *PlanServer) Apply(
	ctx context.Context,
	req *planv1.ApplyRequest,
) (*planv1.ApplyResponse, error) {
	planCtx, planSpan := tracing.Start(ctx, applyPlanSpan)
	planned, err := s.loadPlan(
		planCtx, req.GetFile(), req.GetEnvironmentId(), actions.Apply, req.GetKeepSavedSources(),
	)
	tracespan.End(planSpan, err)
	if err != nil {
		return nil, err
	}
	plan := planned.plan
	if len(plan.Errors) > 0 {
		return nil, applyRefused(errPlanHasErrors, &planv1.ApplyRefusal{Errors: planErrorsToProto(plan.Errors)})
	}
	if keysErr := s.authorizePlannedBucketKeys(ctx, planned); keysErr != nil {
		return nil, keysErr
	}
	if planned.env.Revision != req.GetRevision() {
		return nil, applyRefused(errRevisionMoved, &planv1.ApplyRefusal{Revision: planned.env.Revision})
	}
	if !maps.Equal(planned.images, req.GetImages()) {
		return nil, applyRefused(errImagesMoved, &planv1.ApplyRefusal{Images: planned.images})
	}
	deploysBuilds := len(req.GetBuilds()) > 0 || len(req.GetRepositoryBuilds()) > 0
	operations, err := selectOperations(plan.Operations, req.GetProvision(), deploysBuilds)
	if err != nil {
		return nil, err
	}
	unconfirmed := unconfirmedOperations(operations, req.GetConfirmDestructive(), req.GetConfirmImport())
	if len(unconfirmed) > 0 {
		refusal := &planv1.ApplyRefusal{Unconfirmed: planOperationsToProto(unconfirmed)}
		return nil, applyRefused(errConfirmationRequired, refusal)
	}
	if deleteErr := s.checkDeletes(ctx, planned, operations); deleteErr != nil {
		return nil, deleteErr
	}
	builds, err := s.resolveBuilds(ctx, planned, req.GetBuilds())
	if err != nil {
		return nil, err
	}
	repositoryBuilds, err := s.repositoryBuilds(ctx, planned, req)
	if err != nil {
		return nil, err
	}

	var keys bucketKeys
	if addsBuckets(operations, planned.live) {
		if keys, err = s.placer.bucketKeys(ctx, planned.env); err != nil {
			return nil, err
		}
		defer keys.zero()
	}

	organizationID, err := s.queries.GetOrganizationIDByWorkspaceID(ctx, planned.env.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("get workspace organization: %w", err)
	}

	var a *applier
	var revision int64
	var started []*planv1.StartedBuild
	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		if lockErr := lockOrganization(ctx, qtx, planned.env.WorkspaceID); lockErr != nil {
			return lockErr
		}
		counts, limitErr := checkCreatedResources(
			ctx,
			qtx,
			s.counts,
			planned.env.WorkspaceID,
			organizationID,
			operations,
		)
		if limitErr != nil {
			return limitErr
		}
		a = newApplier(planned.env, organizationID, counts, s.defaults, s.silentAfter)
		a.partial = planned.file.Partial
		a.live = planned.live
		a.desired = plan.Desired
		a.resolved = plan.Resolved
		a.builds = builds
		a.repositoryBuilds = repositoryBuilds
		a.sources = planned.sources
		a.keepSavedSources = req.GetKeepSavedSources()
		a.appDomains = planned.appDomains
		a.provisioning = len(req.GetProvision()) > 0
		a.commit = req.GetCommit()
		a.placer = s.placer
		a.bucketKeys = keys
		// Operations can change resources every environment shares; deploying builds changes only this one.
		if len(operations) > 0 {
			if lockErr := lockWorkspaceEnvironments(ctx, qtx, planned.env.WorkspaceID); lockErr != nil {
				return lockErr
			}
		}
		locked, lockErr := lockEnvironment(ctx, qtx, planned.env.ID)
		if lockErr != nil {
			return lockErr
		}
		if locked != req.GetRevision() {
			return errRevisionMoved
		}
		built := slices.Concat(slices.Collect(maps.Keys(req.GetBuilds())), req.GetRepositoryBuilds())
		if _, lockErr := lockResources(ctx, qtx, planned.touchedResources(operations, built)); lockErr != nil {
			return lockErr
		}
		if opsErr := a.applyAll(ctx, qtx, operations, int64(s.secrets.MaxPlacementBytes)); opsErr != nil {
			return opsErr
		}
		var buildErr error
		if started, buildErr = s.startRepositoryBuilds(ctx, tx, a); buildErr != nil {
			return buildErr
		}
		if buildErr = a.deployBuilds(ctx, qtx); buildErr != nil {
			return buildErr
		}
		if purgeErr := s.purgeDeleted(ctx, tx, planned.env.WorkspaceID, a); purgeErr != nil {
			return purgeErr
		}
		applied, getErr := qtx.GetEnvironmentByID(ctx, planned.env.ID)
		if getErr != nil {
			return fmt.Errorf("get applied environment: %w", getErr)
		}
		revision = applied.Revision
		return nil
	})
	if errors.Is(err, errRevisionMoved) {
		current, getErr := s.queries.GetEnvironmentByID(ctx, planned.env.ID)
		if getErr != nil {
			return nil, fmt.Errorf("get environment %s: %w", planned.env.ID, getErr)
		}
		return nil, applyRefused(errRevisionMoved, &planv1.ApplyRefusal{Revision: current.Revision})
	}
	if err != nil {
		return nil, err
	}

	return &planv1.ApplyResponse{
		Revision:    revision,
		Operations:  planOperationsToProto(operations),
		Deployments: a.started,
		Builds:      started,
	}, nil
}

func startServiceSpan(ctx context.Context, service string) (context.Context, trace.Span) {
	return tracing.Start(ctx, applyServiceSpan, attribute.String(serviceNameAttr, service))
}

// checkCreatedResources returns the organization's limits for the operations. When they create
// services, it locks the workspace against concurrent creates and refuses the apply when the
// services would pass the organization's resource limit.
func checkCreatedResources(
	ctx context.Context,
	qtx *genDb.Queries,
	defaults *configv1.CountLimits,
	workspaceID, organizationID uuid.UUID,
	operations []configplan.Operation,
) (limits.Effective, error) {
	effective, err := limits.ForOrg(ctx, qtx, defaults, organizationID)
	if err != nil {
		return limits.Effective{}, err
	}
	creates := int64(0)
	for _, op := range operations {
		if op.Kind == configplan.KindCreate {
			creates++
		}
	}
	if creates == 0 {
		return effective, nil
	}
	if _, err = qtx.LockWorkspaceForCreate(ctx, workspaceID); err != nil {
		return limits.Effective{}, fmt.Errorf("lock workspace: %w", err)
	}
	existing, err := qtx.CountWorkspaceResources(ctx, workspaceID)
	if err != nil {
		return limits.Effective{}, fmt.Errorf("count resources: %w", err)
	}
	if err = limits.ResourcesPerWorkspace.Check(effective, existing, creates); err != nil {
		return limits.Effective{}, err
	}
	return effective, nil
}

// touchedResources are the existing resources the apply writes: those of the operations it
// performs and of the services it deploys from a build.
func (p *plannedFile) touchedResources(operations []configplan.Operation, built []string) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(operations)+len(built))
	for _, op := range operations {
		if res, exists := p.live.resources[op.Service]; exists {
			ids = append(ids, res.ID)
		}
	}
	for _, service := range built {
		if res, exists := p.live.resources[service]; exists {
			ids = append(ids, res.ID)
		}
	}
	return ids
}

// selectOperations returns the plan's operations, or only the creates of the named services when provision names any.
func selectOperations(
	operations []configplan.Operation,
	provision []string,
	deploysBuilds bool,
) ([]configplan.Operation, error) {
	if len(provision) == 0 {
		return operations, nil
	}
	if deploysBuilds {
		return nil, rpcerr.New(connect.CodeInvalidArgument, errProvisionWithBuilds)
	}
	var selected []configplan.Operation
	for _, op := range operations {
		if op.Kind == configplan.KindCreate && slices.Contains(provision, op.Service) {
			selected = append(selected, op)
		}
	}
	var refused []*planv1.PlanError
	for _, service := range provision {
		if !slices.ContainsFunc(selected, func(op configplan.Operation) bool { return op.Service == service }) {
			refused = append(refused, &planv1.PlanError{Service: service, Message: errProvisionNotPlanned.Error()})
		}
	}
	if len(refused) > 0 {
		return nil, applyRefused(errProvisionNotPlanned, &planv1.ApplyRefusal{Errors: refused})
	}
	return selected, nil
}

func (s *PlanServer) checkDeletes(ctx context.Context, planned *plannedFile, operations []configplan.Operation) error {
	p, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	for _, op := range operations {
		if op.Kind != configplan.KindDelete {
			continue
		}
		resourceID := planned.live.resources[op.Service].ID
		if err = check(ctx, s.authz, p, actions.New(actions.DeleteResource, resourceID)); err != nil {
			return err
		}
	}
	return nil
}

// resolveBuilds pins the requested builds by service.
func (s *PlanServer) resolveBuilds(
	ctx context.Context,
	planned *plannedFile,
	requested map[string]string,
) (map[string]*deploymentv1.BuildSource, error) {
	builds := make(map[string]*deploymentv1.BuildSource, len(requested))
	for _, service := range slices.Sorted(maps.Keys(requested)) {
		desired, inFile := planned.plan.Desired[service]
		if !inFile {
			unknown := fmt.Errorf("%w: %s", errBuildServiceUnknown, service)
			return nil, &invalidInputError{public: publicInvalidRequest, err: unknown}
		}
		if desired.Image != "" {
			hasImage := fmt.Errorf("%w: %s", errBuildServiceHasImage, service)
			return nil, &invalidInputError{public: publicInvalidRequest, err: hasImage}
		}
		res, created := planned.live.resources[service]
		if !created {
			return nil, errBuildServiceNotCreated.Detail("%s", service)
		}
		buildID := requested[service]
		src := &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID}
		pinned, err := pinDockerfileBuild(ctx, s.queries, res.ID, src, s.defaults.TargetPlatform)
		if err != nil {
			return nil, err
		}
		builds[service] = pinned
	}
	return builds, nil
}

func unconfirmedOperations(
	operations []configplan.Operation,
	confirmDestructive bool,
	confirmImport bool,
) []configplan.Operation {
	var unconfirmed []configplan.Operation
	for _, op := range operations {
		if op.Destructive && !confirmDestructive {
			unconfirmed = append(unconfirmed, op)
			continue
		}
		if op.Kind == configplan.KindImport && !confirmImport {
			unconfirmed = append(unconfirmed, op)
		}
	}
	return unconfirmed
}

func applyRefused(reason error, refusal *planv1.ApplyRefusal) error {
	refused := rpcerr.New(connect.CodeFailedPrecondition, reason)
	return withDetail(refused, refusal)
}

// purgeDeleted queues, in tx, the telemetry purge of the resources the apply deleted, and of the
// deleted buckets by name, which their records carry in place of a workspace and resource ID.
func (s *PlanServer) purgeDeleted(ctx context.Context, tx pgx.Tx, workspaceID uuid.UUID, a *applier) error {
	jobs := purge.Buckets(a.deletedBuckets)
	for _, resourceID := range a.deleted {
		jobs = append(jobs, purge.Resource(workspaceID, resourceID))
	}
	for _, job := range jobs {
		if err := s.purges.Enqueue(ctx, tx, job); err != nil {
			return err
		}
	}
	return nil
}

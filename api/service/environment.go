package service

import (
	"context"
	"fmt"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/purge"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	defaultEnvironmentName = "production"
)

var (
	ErrEnvironmentNotFound    = rpcerr.NewCoded(connect.CodeNotFound, "environment not found")
	errInvalidEnvironmentName = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"environment name must be 1 to 63 characters and not blank",
	)
	errInvalidEnvironmentSlug = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"environment slug must be 1 to 63 lowercase letters, digits and hyphens, "+
			"starting with a letter and ending with a letter or digit, and not localhost or resource-<UUID>",
	)
	errReservedEnvironmentSlug = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"the names and slugs preview, pr-<number> and ref-<6 hex digits> are reserved for preview environments",
	)
	ErrEnvironmentNameNotUnique = rpcerr.NewCoded(
		connect.CodeAlreadyExists,
		"environment name already exists in this workspace",
	)
	ErrEnvironmentSlugNotUnique = rpcerr.NewCoded(
		connect.CodeAlreadyExists,
		"environment slug already exists in this workspace",
	)
	ErrEnvironmentInUse = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the environment cannot be deleted",
	)
)

// EnvironmentServer implements the EnvironmentService gRPC server.
type EnvironmentServer struct {
	db       *pgxpool.Pool
	queries  genDb.Querier
	authz    *authz.Authorizer
	provider secretkeys.Provider
	counts   *configv1.CountLimits
	purges   *purge.Queue
	placer   *StoragePlacer
}

// NewEnvironmentServer creates a new EnvironmentServer instance; provider wraps the data keys of
// the secrets a copy between environments re-encrypts, and placer creates the volumes of the copied services and jobs.
func NewEnvironmentServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	provider secretkeys.Provider,
	counts *configv1.CountLimits,
	purges *purge.Queue,
	placer *StoragePlacer,
) *EnvironmentServer {
	return &EnvironmentServer{
		db: db, queries: queries, authz: authz.New(queries), provider: provider, counts: counts, purges: purges,
		placer: placer,
	}
}

// CreateEnvironment creates a new environment in a workspace.
func (s *EnvironmentServer) CreateEnvironment(
	ctx context.Context,
	req *environmentv1.CreateEnvironmentRequest,
) (*environmentv1.CreateEnvironmentResponse, error) {
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.CreateEnvironment, workspaceID)); err != nil {
		return nil, err
	}

	name, ok := label(req.GetName())
	if !ok {
		return nil, errInvalidEnvironmentName
	}
	slug := req.GetSlug()
	if req.Slug == nil {
		slug = locofile.Slug(name)
	}
	if !validSlug(slug) {
		return nil, errInvalidEnvironmentSlug
	}
	if reservedForPreviews(name) || reservedForPreviews(slug) {
		return nil, errReservedEnvironmentSlug
	}
	desc := req.GetDescription()
	c, err := s.environmentSource(ctx, req, workspaceID)
	if err != nil {
		return nil, err
	}
	defer c.secrets.zero()
	var env genDb.Environment
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := lockOrganization(ctx, qtx, workspaceID); lockErr != nil {
			return lockErr
		}
		if limitErr := checkWorkspaceLimit(
			ctx, qtx, s.counts, limits.EnvironmentsPerWorkspace, workspaceID, qtx.CountWorkspaceEnvironments,
		); limitErr != nil {
			return limitErr
		}
		// Waits for a write in progress to every environment, so the new one starts from its result.
		if lockErr := lockWorkspaceEnvironments(ctx, qtx, workspaceID); lockErr != nil {
			return lockErr
		}
		created, createErr := qtx.CreateEnvironment(ctx, genDb.CreateEnvironmentParams{
			ID:          c.target.ID,
			WorkspaceID: workspaceID,
			Slug:        slug,
			Name:        name,
			Description: &desc,
			CreatedBy:   p.ActorID,
		})
		if keyErr := environmentKeyConflict(createErr, name, slug); keyErr != nil {
			return keyErr
		}
		if createErr != nil {
			return fmt.Errorf("insert environment: %w", createErr)
		}
		env = created
		data := map[string]any{events.FieldName: env.Name}
		if c.source.ID != uuid.Nil {
			// The workspace's environments are locked: a source deleted since it was read stays deleted.
			if _, sourceErr := workspaceEnvironment(ctx, qtx, c.source.ID, workspaceID); sourceErr != nil {
				return sourceErr
			}
			c.target = env
			data[events.FieldFrom] = c.source.ID
			copied, copyErr := copySettings(ctx, qtx, s.counts, c, env.Revision)
			if copyErr != nil {
				return copyErr
			}
			if volumeErr := s.addVolumes(ctx, qtx, copied, c); volumeErr != nil {
				return volumeErr
			}
		}
		return audit.Record(ctx, qtx, audit.Action{
			ID:            c.auditID,
			Name:          audit.EnvironmentCreated,
			EnvironmentID: new(env.ID),
			WorkspaceID:   new(workspaceID),
			Target:        audit.Target{Type: events.SubjectEnvironment, ID: new(env.ID)},
			Data:          data,
		})
	})
	if err != nil {
		return nil, err
	}

	return &environmentv1.CreateEnvironmentResponse{
		EnvironmentId: env.ID.String(),
	}, nil
}

// environmentSource is the copy a new environment starts from: the new environment's ID, and the
// environment to copy every service and job from when the request names one, with the secrets
// they read prepared.
func (s *EnvironmentServer) environmentSource(
	ctx context.Context,
	req *environmentv1.CreateEnvironmentRequest,
	workspaceID uuid.UUID,
) (settingsCopy, error) {
	c := settingsCopy{
		target:  genDb.Environment{ID: uuid.Must(uuid.NewV7()), WorkspaceID: workspaceID},
		auditID: uuid.Must(uuid.NewV7()),
	}
	if req.SourceEnvironmentId == nil {
		return c, nil
	}
	var err error
	c.source, err = workspaceEnvironment(ctx, s.queries, uuid.MustParse(req.GetSourceEnvironmentId()), workspaceID)
	if err != nil {
		return settingsCopy{}, err
	}
	if isPreview(c.source) {
		return settingsCopy{}, errCopyPreview
	}
	c.secrets, err = prepareSecretCopy(ctx, s.queries, s.provider, c, true)
	if err != nil {
		return settingsCopy{}, err
	}
	return c, nil
}

// GetEnvironment retrieves an environment by ID.
func (s *EnvironmentServer) GetEnvironment(
	ctx context.Context,
	req *environmentv1.GetEnvironmentRequest,
) (*environmentv1.GetEnvironmentResponse, error) {
	envID := uuid.MustParse(req.GetEnvironmentId())

	env, err := visibleEnvironment(ctx, s.queries, s.authz, envID, actions.GetEnvironment)
	if err != nil {
		return nil, err
	}

	deployed, err := deployedResourceCounts(ctx, s.queries, []uuid.UUID{envID})
	if err != nil {
		return nil, err
	}

	return &environmentv1.GetEnvironmentResponse{
		Environment: dbEnvToProto(env, deployed[envID]),
	}, nil
}

// ListEnvironments lists all environments in a workspace.
func (s *EnvironmentServer) ListEnvironments(
	ctx context.Context,
	req *environmentv1.ListEnvironmentsRequest,
) (*environmentv1.ListEnvironmentsResponse, error) {
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	readErr := check(ctx, s.authz, p, actions.New(actions.ListEnvironments, workspaceID))
	if readErr != nil {
		resourceIDs := grantedResourceIDs(p.Scopes)
		if connect.CodeOf(readErr) != connect.CodePermissionDenied || len(resourceIDs) == 0 {
			return nil, readErr
		}
		holds, holdsErr := s.queries.WorkspaceHoldsAnyResource(ctx, genDb.WorkspaceHoldsAnyResourceParams{
			WorkspaceID: workspaceID,
			ResourceIds: resourceIDs,
		})
		if holdsErr != nil {
			return nil, fmt.Errorf("check resource grants: %w", holdsErr)
		}
		if !holds {
			return nil, readErr
		}
	}

	envs, err := s.queries.ListWorkspaceEnvironments(ctx, genDb.ListWorkspaceEnvironmentsParams{
		WorkspaceID: workspaceID, IncludePreviews: req.GetIncludePreviews(),
	})
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	var deployed map[uuid.UUID]int64
	if readErr == nil {
		ids := make([]uuid.UUID, len(envs))
		for i, env := range envs {
			ids[i] = env.ID
		}
		deployed, err = deployedResourceCounts(ctx, s.queries, ids)
		if err != nil {
			return nil, err
		}
	}

	var protoEnvs []*environmentv1.Environment
	for _, env := range envs {
		if readErr == nil {
			protoEnvs = append(protoEnvs, dbEnvToProto(env, deployed[env.ID]))
			continue
		}
		// A caller who reads only resources in this workspace needs the environments to scope
		// those resources' deployments and telemetry, not their details.
		protoEnvs = append(protoEnvs, &environmentv1.Environment{
			Id:          env.ID.String(),
			WorkspaceId: env.WorkspaceID.String(),
			Slug:        env.Slug,
			Name:        env.Name,
		})
	}

	return &environmentv1.ListEnvironmentsResponse{
		Environments: protoEnvs,
	}, nil
}

// UpdateEnvironment updates an environment.
func (s *EnvironmentServer) UpdateEnvironment(
	ctx context.Context,
	req *environmentv1.UpdateEnvironmentRequest,
) (*environmentv1.UpdateEnvironmentResponse, error) {
	envID := uuid.MustParse(req.GetEnvironmentId())

	existing, err := visibleEnvironment(ctx, s.queries, s.authz, envID, actions.UpdateEnvironment)
	if err != nil {
		return nil, err
	}

	params := genDb.UpdateEnvironmentParams{ID: envID, Description: req.Description}
	if req.Name != nil {
		name, ok := label(req.GetName())
		if !ok {
			return nil, errInvalidEnvironmentName
		}
		if reservedForPreviews(name) {
			return nil, errReservedEnvironmentSlug
		}
		params.Name = &name
	}

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		before, getErr := qtx.LockEnvironmentForUpdate(ctx, envID)
		if getErr != nil {
			return fmt.Errorf("get environment: %w", getErr)
		}
		updated, updateErr := qtx.UpdateEnvironment(ctx, params)
		if isUniqueViolation(updateErr, pgEnvironmentNameUnique) {
			return ErrEnvironmentNameNotUnique.Detail("%s", derefString(params.Name))
		}
		if updateErr != nil {
			return fmt.Errorf("update environment: %w", updateErr)
		}
		changes := map[string]audit.Change{}
		if params.Name != nil {
			changes[events.FieldName] = audit.Change{Before: before.Name, After: updated.Name}
		}
		if params.Description != nil {
			changes[events.FieldDescription] = audit.Change{Before: before.Description, After: updated.Description}
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:          audit.EnvironmentUpdated,
			EnvironmentID: new(envID),
			WorkspaceID:   new(existing.WorkspaceID),
			Target:        audit.Target{Type: events.SubjectEnvironment, ID: new(envID), Name: before.Name},
			Changes:       changes,
			Data:          map[string]any{events.FieldName: updated.Name},
		})
	})
	if err != nil {
		return nil, err
	}

	return &environmentv1.UpdateEnvironmentResponse{
		EnvironmentId: req.GetEnvironmentId(),
	}, nil
}

// DeleteEnvironment deletes an environment. It refuses a standard environment while it has
// deployments, and tears down the previews that copy it; a preview is torn down with everything
// it runs.
func (s *EnvironmentServer) DeleteEnvironment(
	ctx context.Context,
	req *environmentv1.DeleteEnvironmentRequest,
) (*environmentv1.DeleteEnvironmentResponse, error) {
	envID := uuid.MustParse(req.GetEnvironmentId())

	existing, err := visibleEnvironment(ctx, s.queries, s.authz, envID, actions.DeleteEnvironment)
	if err != nil {
		return nil, err
	}

	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		if _, lockErr := lockEnvironment(ctx, qtx, envID); lockErr != nil {
			return lockErr
		}
		if isPreview(existing) {
			return tearDownPreview(ctx, tx, s.purges, existing, audit.Record)
		}
		if volumeErr := checkNoVolumes(ctx, qtx, genDb.ListHeldVolumesParams{
			WorkspaceID: &existing.WorkspaceID, EnvironmentID: &envID,
		}); volumeErr != nil {
			return volumeErr
		}
		deployed, countErr := deployedResourceCounts(ctx, qtx, []uuid.UUID{envID})
		if countErr != nil {
			return countErr
		}
		if deployed[envID] > 0 {
			return ErrEnvironmentInUse.Detail(
				"%d still deployed there, counting services, jobs and buckets. To remove them from this environment "+
					"only, take them out of loco.yaml and run loco infra apply --env %s --confirm-destructive; "+
					"loco resource destroy removes them from every environment",
				deployed[envID], existing.Slug,
			)
		}
		if previewErr := s.tearDownBasePreviews(ctx, tx, envID); previewErr != nil {
			return previewErr
		}
		if _, lockErr := qtx.LockWorkspaceResources(ctx, existing.WorkspaceID); lockErr != nil {
			return fmt.Errorf("lock workspace resources: %w", lockErr)
		}
		// Those of resources that left the environment.
		if deleteErr := qtx.DeleteEnvironmentDeployments(ctx, envID); deleteErr != nil {
			return fmt.Errorf("delete the environment's deployments: %w", deleteErr)
		}
		if deleteErr := qtx.DeleteEnvironment(ctx, envID); deleteErr != nil {
			return fmt.Errorf("delete environment: %w", deleteErr)
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:          audit.EnvironmentDeleted,
			EnvironmentID: new(envID),
			WorkspaceID:   new(existing.WorkspaceID),
			Target:        audit.Target{Type: events.SubjectEnvironment, ID: new(envID), Name: existing.Name},
			Data:          map[string]any{events.FieldName: existing.Name},
		})
	})
	if err != nil {
		return nil, err
	}

	return &environmentv1.DeleteEnvironmentResponse{}, nil
}

// tearDownBasePreviews tears down the previews that copy the environment, which cannot be
// deleted while they do.
func (s *EnvironmentServer) tearDownBasePreviews(ctx context.Context, tx pgx.Tx, envID uuid.UUID) error {
	qtx := genDb.New(tx)
	previews, err := qtx.ListBasePreviews(ctx, envID)
	if err != nil {
		return fmt.Errorf("list the environment's previews: %w", err)
	}
	if len(previews) == 0 {
		return nil
	}
	// Every environment before any resource, as every preview teardown locks them.
	for _, preview := range previews {
		if _, lockErr := lockEnvironment(ctx, qtx, preview.ID); lockErr != nil {
			return lockErr
		}
	}
	if _, err = qtx.LockWorkspaceResources(ctx, previews[0].WorkspaceID); err != nil {
		return fmt.Errorf("lock workspace resources: %w", err)
	}
	for _, preview := range previews {
		if tearErr := tearDownLockedPreview(ctx, tx, s.purges, preview, audit.Record); tearErr != nil {
			return tearErr
		}
	}
	return nil
}

// deployedResourceCounts maps each environment to the number of its resources with a deployment in
// it. An environment is deletable exactly when its count is zero.
func deployedResourceCounts(
	ctx context.Context,
	q genDb.Querier,
	envIDs []uuid.UUID,
) (map[uuid.UUID]int64, error) {
	rows, err := q.CountDeployedResourcesByEnvironment(ctx, envIDs)
	if err != nil {
		return nil, fmt.Errorf("count deployed resources: %w", err)
	}
	counts := make(map[uuid.UUID]int64, len(rows))
	for _, row := range rows {
		counts[row.EnvironmentID] = row.ResourceCount
	}
	return counts, nil
}

// dbEnvToProto converts a db.Environment to its proto representation, with the number of
// resources that have a deployment in it.
func dbEnvToProto(env genDb.Environment, deployedResources int64) *environmentv1.Environment {
	kind := environmentv1.EnvironmentKind_ENVIRONMENT_KIND_STANDARD
	if isPreview(env) {
		kind = environmentv1.EnvironmentKind_ENVIRONMENT_KIND_PREVIEW
	}
	return &environmentv1.Environment{
		Kind:                  kind,
		Deletable:             deployedResources == 0 || isPreview(env),
		DeployedResourceCount: deployedResources,
		Id:                    env.ID.String(),
		WorkspaceId:           env.WorkspaceID.String(),
		Slug:                  env.Slug,
		Name:                  env.Name,
		Description:           env.Description,
		CreatedBy:             env.CreatedBy.String(),
		CreatedAt:             timestamppb.New(env.CreatedAt),
		UpdatedAt:             timestamppb.New(env.UpdatedAt),
		Revision:              env.Revision,
	}
}

// environmentKeyConflict maps a write that hit another environment's name or slug to its client
// error.
func environmentKeyConflict(err error, name, slug string) error {
	switch {
	case isUniqueViolation(err, pgEnvironmentNameUnique):
		return ErrEnvironmentNameNotUnique.Detail("%s", name)
	case isUniqueViolation(err, pgEnvironmentSlugUnique):
		return ErrEnvironmentSlugNotUnique.Detail("%s", slug)
	}
	return nil
}

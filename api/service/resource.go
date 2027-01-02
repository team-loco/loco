package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	chClient "github.com/team-loco/loco/internal/clickhouse"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/bucketaddress"
	"github.com/team-loco/loco/api/pkg/capacity"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/api/purge"
	"github.com/team-loco/loco/api/reqctx"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/regiontarget"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var (
	ErrResourceNotFound      = rpcerr.NewCoded(connect.CodeNotFound, "resource not found")
	ErrDomainNotFound        = rpcerr.NewCoded(connect.CodeNotFound, "domain not found")
	ErrResourceNameNotUnique = rpcerr.NewCoded(
		connect.CodeAlreadyExists,
		"resource name already exists in this workspace",
	)
	ErrResourceSlugNotUnique = rpcerr.NewCoded(
		connect.CodeAlreadyExists,
		"resource slug already exists in this workspace",
	)
	errInvalidResourceName = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"resource name must be 1 to 63 characters and not blank",
	)
	ErrResourceInUse = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"variables refer to this resource; remove the references first",
	)
	errInvalidResourceSlug = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"resource slug must be 1 to 63 lowercase letters, digits and hyphens, "+
			"starting with a letter and ending with a letter or digit, and not localhost or resource-<UUID>",
	)
	errManagedResourceSlug = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"loco.yaml names this resource by its slug, so the slug can't change here",
	)
	ErrClusterNotFound  = errors.New("cluster not found")
	errSpecTypeMismatch = errors.New("the spec does not match the resource type")

	errDomainInUse          = rpcerr.NewCoded(connect.CodeAlreadyExists, "domain already in use")
	errOnlyServiceResources = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"only service resources are currently supported",
	)
	errScaleNothingRequested = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"at least one of replicas, cpu, or memory must be provided",
	)
	errScaleUnchanged = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"scaling values must be different from current deployment",
	)
	errNoActiveDeployment = rpcerr.NewCoded(
		connect.CodeNotFound,
		"resource has no active deployment in the environment",
	)
)

type ResourceServer struct {
	resourcev1connect.UnimplementedResourceServiceHandler
	clickhouse         *chClient.Client
	db                 *pgxpool.Pool
	queries            genDb.Querier
	authz              *authz.Authorizer
	defaults           servicedefaults.Defaults
	clusterSilentAfter time.Duration
	counts             *configv1.CountLimits
	purges             *purge.Queue
	placer             *StoragePlacer
	// deployments pins the images run settings name and rolls saved run settings out.
	deployments *DeploymentServer
}

// NewResourceServer creates a new ResourceServer instance; placer creates and changes its buckets
// and reaches their objects, and deployments rolls out the run settings it saves.
func NewResourceServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	defaults servicedefaults.Defaults,
	clusterSilentAfter time.Duration,
	counts *configv1.CountLimits,
	clickhouse *chClient.Client,
	purges *purge.Queue,
	placer *StoragePlacer,
	deployments *DeploymentServer,
) *ResourceServer {
	return &ResourceServer{
		clickhouse:         clickhouse,
		purges:             purges,
		db:                 db,
		queries:            queries,
		authz:              authz.New(queries),
		defaults:           defaults,
		clusterSilentAfter: clusterSilentAfter,
		counts:             counts,
		placer:             placer,
		deployments:        deployments,
	}
}

// CreateResource creates a new resource
func (s *ResourceServer) CreateResource(
	ctx context.Context,
	req *resourcev1.CreateResourceRequest,
) (*resourcev1.CreateResourceResponse, error) {
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.CreateResource, workspaceID)); err != nil {
		return nil, err
	}

	resource, err := s.checkNewResource(req)
	if err != nil {
		return nil, err
	}
	if resource.resourceType == genDb.ResourceTypeBucket {
		env, envErr := resourceConfigurationEnvironment(ctx, s.queries, workspaceID, req.GetEnvironmentId())
		if envErr != nil {
			return nil, envErr
		}
		if resource.keys, err = s.placer.bucketKeys(ctx, env); err != nil {
			return nil, err
		}
		defer resource.keys.zero()
	}

	var resourceID uuid.UUID
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		var createErr error
		resourceID, createErr = s.createResource(ctx, qtx, workspaceID, p.ActorID, resource)
		return createErr
	})
	if err != nil {
		return nil, err
	}

	return &resourcev1.CreateResourceResponse{ResourceId: resourceID.String()}, nil
}

// newResource is a checked request for a resource. keys encrypts a bucket's access keys.
type newResource struct {
	req          *resourcev1.CreateResourceRequest
	resourceType genDb.ResourceType
	spec         []byte
	name, slug   string
	keys         bucketKeys
}

func (s *ResourceServer) checkNewResource(req *resourcev1.CreateResourceRequest) (newResource, error) {
	name, slug, err := newResourceKeys(req)
	if err != nil {
		return newResource{}, err
	}
	resourceType, specJSON, err := s.newResourceSpec(req)
	if err != nil {
		return newResource{}, err
	}
	return newResource{req: req, resourceType: resourceType, spec: specJSON, name: name, slug: slug}, nil
}

// createResource stores a resource with its settings in one environment, and places a bucket or volume.
func (s *ResourceServer) createResource(
	ctx context.Context, qtx *genDb.Queries, workspaceID, createdBy uuid.UUID, r newResource,
) (uuid.UUID, error) {
	req := r.req
	if limitErr := checkWorkspaceLimit(
		ctx, qtx, s.counts, limits.ResourcesPerWorkspace, workspaceID, qtx.CountWorkspaceResources,
	); limitErr != nil {
		return uuid.Nil, limitErr
	}
	if lockErr := lockWorkspaceEnvironments(ctx, qtx, workspaceID); lockErr != nil {
		return uuid.Nil, lockErr
	}
	resourceID, createErr := qtx.CreateResource(ctx, genDb.CreateResourceParams{
		WorkspaceID: workspaceID,
		CreatedBy:   createdBy,
		Slug:        r.slug,
		Name:        r.name,
		Type:        r.resourceType,
		Description: req.GetDescription(),
	})
	if keyErr := resourceKeyConflict(createErr, r.name, r.slug); keyErr != nil {
		return uuid.Nil, keyErr
	}
	if createErr != nil {
		return uuid.Nil, fmt.Errorf("insert resource: %w", createErr)
	}
	env, envErr := resourceConfigurationEnvironment(ctx, qtx, workspaceID, req.GetEnvironmentId())
	if envErr != nil {
		return uuid.Nil, envErr
	}
	actionID := uuid.Must(uuid.NewV7())
	if _, configErr := qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{
		ResourceID: resourceID, EnvironmentID: env.ID, WorkspaceID: workspaceID,
		Spec: r.spec, SpecVersion: specVersion, PausedByAuditID: &actionID,
	}); configErr != nil {
		return uuid.Nil, fmt.Errorf("create resource environment: %w", configErr)
	}
	if bumpErr := bumpResourceEnvironmentRevisions(ctx, qtx, resourceID); bumpErr != nil {
		return uuid.Nil, bumpErr
	}
	if req.GetDomain() != nil {
		if domainErr := s.createAppDomain(ctx, qtx, resourceID, workspaceID, req); domainErr != nil {
			return uuid.Nil, domainErr
		}
	}
	if r.resourceType == genDb.ResourceTypeBucket {
		resource, getErr := qtx.GetResourceByID(ctx, resourceID)
		if getErr != nil {
			return uuid.Nil, fmt.Errorf("get bucket resource: %w", getErr)
		}
		if _, bucketErr := s.placer.createBucket(
			ctx,
			qtx,
			r.keys,
			resource,
			req.GetSpec().GetBucket(),
			actionID,
		); bucketErr != nil {
			return uuid.Nil, bucketErr
		}
	}
	if r.resourceType == genDb.ResourceTypeVolume {
		resource, getErr := qtx.GetResourceByID(ctx, resourceID)
		if getErr != nil {
			return uuid.Nil, fmt.Errorf("get volume resource: %w", getErr)
		}
		if _, volumeErr := s.placer.createVolume(
			ctx, qtx, resource, env.ID, req.GetSpec().GetVolume(),
		); volumeErr != nil {
			return uuid.Nil, volumeErr
		}
	}
	return resourceID, audit.Record(ctx, qtx, audit.Action{
		ID:          actionID,
		Name:        audit.ResourceCreated,
		WorkspaceID: new(workspaceID),
		Target:      audit.Target{Type: events.SubjectResource, ID: new(resourceID)},
		Data:        map[string]any{events.FieldName: r.name},
	})
}

// newUpdateResourceParams checks the identity fields an update sets.
func newUpdateResourceParams(
	resourceID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
) (genDb.UpdateResourceParams, error) {
	params := genDb.UpdateResourceParams{ID: resourceID, Description: req.Description, Slug: req.Slug}
	if req.Name != nil {
		name, ok := label(req.GetName())
		if !ok {
			return genDb.UpdateResourceParams{}, errInvalidResourceName
		}
		params.Name = &name
	}
	if req.Slug != nil && !validResourceSlug(req.GetSlug()) {
		return genDb.UpdateResourceParams{}, errInvalidResourceSlug
	}
	return params, nil
}

// newResourceSpec checks the configuration a new resource starts with and encodes it.
func (s *ResourceServer) newResourceSpec(req *resourcev1.CreateResourceRequest) (genDb.ResourceType, []byte, error) {
	switch {
	case req.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_SERVICE && req.GetSpec().GetService() != nil:
	case req.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_JOB && req.GetSpec().GetJob() != nil:
	case req.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_BUCKET && req.GetSpec().GetBucket() != nil:
		servicedefaults.FillBucketCORS(req.GetSpec().GetBucket().GetCorsRules())
		specJSON, err := protojson.Marshal(req.GetSpec().GetBucket())
		if err != nil {
			return "", nil, fmt.Errorf("marshal resource spec: %w", err)
		}
		return genDb.ResourceTypeBucket, specJSON, nil
	case req.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME && req.GetSpec().GetVolume() != nil:
		if from := req.GetSpec().GetVolume().GetRestoreFrom(); from != nil {
			from.VolumeId = uuid.MustParse(from.GetVolumeId()).String()
		}
		specJSON, err := deploymentSpecJSON(req.GetSpec().GetVolume())
		return genDb.ResourceTypeVolume, specJSON, err
	default:
		return "", nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidRequest).
			WithCause(errSpecTypeMismatch)
	}
	if job := req.GetSpec().GetJob(); job != nil {
		if err := validateJobSpec(job, s.defaults); err != nil {
			return "", nil, err
		}
		specJSON, err := protojson.Marshal(job)
		if err != nil {
			return "", nil, fmt.Errorf("marshal resource spec: %w", err)
		}
		return genDb.ResourceTypeJob, specJSON, nil
	}
	for _, target := range req.GetSpec().GetService().GetRegions() {
		size := s.defaults.Fill(target, nil)
		if sizeErr := validateSize(size.CPU, size.Memory); sizeErr != nil {
			return "", nil, &invalidInputError{public: publicInvalidRequest, err: sizeErr}
		}
	}
	specJSON, err := protojson.Marshal(req.GetSpec().GetService())
	if err != nil {
		return "", nil, fmt.Errorf("marshal resource spec: %w", err)
	}
	return genDb.ResourceTypeService, specJSON, nil
}

func (s *ResourceServer) createAppDomain(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID uuid.UUID,
	workspaceID uuid.UUID,
	req *resourcev1.CreateResourceRequest,
) error {
	env, err := resourceConfigurationEnvironment(ctx, qtx, workspaceID, req.GetEnvironmentId())
	if err != nil {
		return err
	}
	if isPreview(env) {
		return errPreviewDomain
	}
	regions := regiontarget.Enabled(req.GetSpec().GetService().GetRegions())
	check, err := resourceDomainCheck(
		ctx,
		qtx,
		regions,
		nil,
		s.clusterSilentAfter,
		s.defaults.TargetPlatform,
	)
	if err != nil {
		return fmt.Errorf("list domain clusters: %w", err)
	}
	hostname := req.GetDomain().GetSubdomain() + "." + req.GetDomain().GetAppDomain()
	domain, label, err := appdomain.Check(hostname, check.clusters, check.targets, "")
	if err != nil {
		return fmt.Errorf("check the resource domain: %w", err)
	}

	_, err = qtx.CreateResourceDomain(ctx, genDb.CreateResourceDomainParams{
		ResourceID:     resourceID,
		EnvironmentID:  env.ID,
		Domain:         hostname,
		DomainSource:   genDb.DomainSourceApp,
		SubdomainLabel: &label,
		AppDomain:      &domain,
	})
	if isDomainTaken(err) {
		return errDomainInUse
	}
	if err != nil {
		return fmt.Errorf("insert resource domain: %w", err)
	}
	return nil
}

func resourceConfigurationEnvironment(
	ctx context.Context,
	qtx genDb.Querier,
	workspaceID uuid.UUID,
	requestedID string,
) (genDb.Environment, error) {
	id, err := parseID("environment_id", requestedID)
	if err != nil {
		return genDb.Environment{}, err
	}
	env, err := qtx.GetEnvironmentByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Environment{}, ErrEnvironmentNotFound
	}
	if err != nil {
		return genDb.Environment{}, fmt.Errorf("get environment: %w", err)
	}
	if env.WorkspaceID != workspaceID {
		return genDb.Environment{}, ErrEnvironmentNotFound
	}
	return env, nil
}

// GetResource retrieves a resource by ID
func (s *ResourceServer) GetResource(
	ctx context.Context,
	req *resourcev1.GetResourceRequest,
) (*resourcev1.GetResourceResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}

	var res genDb.Resource
	switch key := req.GetKey().(type) {
	case *resourcev1.GetResourceRequest_ResourceId:
		res, err = s.resourceByID(ctx, p, key.ResourceId)
	case *resourcev1.GetResourceRequest_SlugKey:
		res, err = s.resourceBySlug(ctx, p, key.SlugKey)
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, "resource_id or slug_key is required")
	}
	if err != nil {
		return nil, err
	}

	resourceDomains, err := s.queries.ListResourceDomainsForResources(ctx, []uuid.UUID{res.ID})
	if err != nil {
		return nil, fmt.Errorf("list resource domains: %w", err)
	}

	statuses, err := s.environmentStatuses(ctx, []uuid.UUID{res.ID})
	if err != nil {
		return nil, fmt.Errorf("derive resource status: %w", err)
	}

	configs, err := s.queries.ListResourceEnvironmentsWithRun(ctx, []uuid.UUID{res.ID})
	if err != nil {
		return nil, fmt.Errorf("list resource environments: %w", err)
	}
	volumes, err := readVolumeStates(ctx, s.queries, []genDb.Resource{res})
	if err != nil {
		return nil, err
	}
	resource, err := s.dbResourceToProto(res, configs, statuses[res.ID], resourceDomains, volumes)
	if err != nil {
		return nil, err
	}
	for _, environment := range resource.GetEnvironments() {
		environment.VolumeWarnings, err = runWarnings(ctx, s.queries, environment.GetRun())
		if err != nil {
			return nil, err
		}
	}
	return &resourcev1.GetResourceResponse{Resource: resource}, nil
}

// resourceByID authorizes the read before loading the resource, so a caller without access cannot
// tell a missing resource from one it may not read.
func (s *ResourceServer) resourceByID(ctx context.Context, p reqctx.Principal, id string) (genDb.Resource, error) {
	resourceID, err := parseID("resource_id", id)
	if err != nil {
		return genDb.Resource{}, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.GetResource, resourceID)); err != nil {
		return genDb.Resource{}, err
	}
	res, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Resource{}, ErrResourceNotFound
	}
	if err != nil {
		return genDb.Resource{}, fmt.Errorf("get resource: %w", err)
	}
	return res, nil
}

func (s *ResourceServer) resourceBySlug(
	ctx context.Context,
	p reqctx.Principal,
	slugKey *resourcev1.GetResourceSlugKey,
) (genDb.Resource, error) {
	workspaceID, err := parseID("workspace_id", slugKey.GetWorkspaceId())
	if err != nil {
		return genDb.Resource{}, err
	}
	res, err := s.queries.GetResourceBySlugAndWorkspace(ctx, genDb.GetResourceBySlugAndWorkspaceParams{
		WorkspaceID: workspaceID,
		Slug:        slugKey.GetSlug(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		workspaceRead := actions.New(actions.ListResources, workspaceID)
		if verifyErr := check(ctx, s.authz, p, workspaceRead); verifyErr != nil {
			return genDb.Resource{}, verifyErr
		}
		return genDb.Resource{}, ErrResourceNotFound
	}
	if err != nil {
		return genDb.Resource{}, fmt.Errorf("get resource by slug: %w", err)
	}
	if err = check(ctx, s.authz, p, actions.New(actions.GetResource, res.ID)); err != nil {
		return genDb.Resource{}, err
	}
	return res, nil
}

// UpdateResource updates a resource
func (s *ResourceServer) UpdateResource(
	ctx context.Context,
	req *resourcev1.UpdateResourceRequest,
) (*resourcev1.UpdateResourceResponse, error) {
	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.UpdateResource, resourceID); err != nil {
		return nil, err
	}
	updateParams, err := newUpdateResourceParams(resourceID, req)
	if err != nil {
		return nil, err
	}

	var pinned *deploymentv1.BuildSource
	if req.GetRun() != nil {
		if pinned, err = s.pinRunBuild(ctx, resourceID, req); err != nil {
			return nil, err
		}
	}
	metadataChanged := req.Name != nil || req.Description != nil || req.Slug != nil
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		environmentID, lockErr := lockResourceUpdate(ctx, qtx, resourceID, req, metadataChanged)
		if lockErr != nil {
			return lockErr
		}
		resource, getErr := qtx.GetResourceByID(ctx, resourceID)
		if getErr != nil {
			return fmt.Errorf("get resource: %w", getErr)
		}
		var revision int64
		if environmentID != uuid.Nil {
			config, envErr := resourceEnvironment(ctx, qtx, resourceID, environmentID)
			if envErr != nil {
				return envErr
			}
			revision = config.Revision
		}
		changes := resourceChanges(resource, updateParams)
		actionID := uuid.Must(uuid.NewV7())
		if changesBucket(req) || req.VolumeSizeGib != nil {
			storageChanges, updateErr := s.updateStorage(ctx, qtx, resource, environmentID, req)
			if updateErr != nil {
				return updateErr
			}
			maps.Copy(changes, storageChanges)
		}
		// A rollout below reads the stored policy.
		if req.GetFailurePolicy() != nil {
			policyChanges, updateErr := s.updateFailurePolicy(ctx, qtx, resource, environmentID, req)
			if updateErr != nil {
				return updateErr
			}
			maps.Copy(changes, policyChanges)
		}
		if req.GetJob() != nil || req.GetRegions() != nil || req.GetRun() != nil {
			deployChanges, updateErr := s.updateDeploySettings(
				ctx, qtx, resource, environmentID, revision, req, pinned, actionID,
			)
			if updateErr != nil {
				return updateErr
			}
			maps.Copy(changes, deployChanges)
		}
		if metadataChanged {
			if metadataErr := updateResourceMetadata(ctx, qtx, resource, updateParams); metadataErr != nil {
				return metadataErr
			}
		} else if environmentID != uuid.Nil {
			if bumpErr := bumpEnvironmentRevision(ctx, qtx, environmentID); bumpErr != nil {
				return bumpErr
			}
		}
		var eventEnvironment *uuid.UUID
		if !metadataChanged && environmentID != uuid.Nil {
			eventEnvironment = &environmentID
		}
		return audit.Record(ctx, qtx, audit.Action{
			ID:            actionID,
			Name:          audit.ResourceUpdated,
			EnvironmentID: eventEnvironment,
			ResourceID:    new(resourceID),
			Target:        audit.Target{Type: events.SubjectResource, ID: new(resourceID), Name: resource.Name},
			Changes:       changes,
		})
	})
	if err != nil {
		return nil, err
	}

	return &resourcev1.UpdateResourceResponse{ResourceId: req.GetResourceId()}, nil
}

// updateDeploySettings saves the job settings, regions or run settings a request sets and refuses a
// result the attached volume does not allow. revision is the environment configuration's revision before
// the request changed anything, and pinned is the image pinRunBuild pinned.
func (s *ResourceServer) updateDeploySettings(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	revision int64,
	req *resourcev1.UpdateResourceRequest,
	pinned *deploymentv1.BuildSource,
	actionID uuid.UUID,
) (map[string]audit.Change, error) {
	changes := map[string]audit.Change{}
	var live []liveDeployment
	if req.GetRun() != nil {
		var err error
		if live, err = listLiveDeploymentsForEnvironment(ctx, qtx, resource.ID, environmentID); err != nil {
			return nil, err
		}
	}
	if req.GetJob() != nil {
		jobChanges, err := s.updateJobSettings(ctx, qtx, resource, environmentID, req, actionID)
		if err != nil {
			return nil, err
		}
		maps.Copy(changes, jobChanges)
	}
	if req.GetRegions() != nil {
		regionChanges, err := s.updateRegions(ctx, qtx, resource, revision, req)
		if err != nil {
			return nil, err
		}
		maps.Copy(changes, regionChanges)
	}
	if req.GetRun() != nil {
		runChanges, err := s.updateRun(ctx, qtx, resource, req, runRollout{pinned: pinned, live: live})
		if err != nil {
			return nil, err
		}
		maps.Copy(changes, runChanges)
	}
	if err := checkVolumeSettings(ctx, qtx, resource.ID, environmentID, s.defaults); err != nil {
		return nil, err
	}
	return changes, nil
}

// updateStorage changes a bucket's rules or a volume's size, whichever the request sets.
func (s *ResourceServer) updateStorage(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
) (map[string]audit.Change, error) {
	if req.VolumeSizeGib != nil {
		if changesBucket(req) {
			return nil, errVolumeWithRules
		}
		return s.updateVolume(ctx, qtx, resource, environmentID, req)
	}
	return s.updateBucket(ctx, qtx, resource, environmentID, req)
}

// resourceChanges pairs each metadata field the update sets with its value before.
func resourceChanges(before genDb.Resource, update genDb.UpdateResourceParams) map[string]audit.Change {
	changes := map[string]audit.Change{}
	if update.Name != nil {
		changes[events.FieldName] = audit.Change{Before: before.Name, After: *update.Name}
	}
	if update.Slug != nil {
		changes[fieldSlug] = audit.Change{Before: before.Slug, After: *update.Slug}
	}
	if update.Description != nil {
		changes[events.FieldDescription] = audit.Change{Before: before.Description, After: *update.Description}
	}
	return changes
}

var errFailurePolicyMoved = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"the failure policy changed since it was loaded",
)

// updateFailurePolicy stores a service's failure policy in the environment. It refuses one edited
// from a base that is not stored, unless the policy itself already is: a repeated save succeeds.
func (s *ResourceServer) updateFailurePolicy(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
) (map[string]audit.Change, error) {
	if resource.Type == genDb.ResourceTypeJob {
		return nil, errJobFailurePolicy
	}
	if resource.Type != genDb.ResourceTypeService {
		return nil, errOnlyServiceResources
	}
	params, err := failurePolicyParams(resource.ID, environmentID, req.GetFailurePolicy())
	if err != nil {
		return nil, err
	}
	before, err := qtx.GetResourceEnvironment(ctx, genDb.GetResourceEnvironmentParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
	})
	if err != nil {
		return nil, fmt.Errorf("get resource failure policy: %w", err)
	}
	stored := s.defaults.FailurePolicy(before.RestartPolicy, before.MaxRestarts, before.DeployTimeoutSeconds).Proto()
	moved := req.GetBaseFailurePolicy() != nil && !proto.Equal(stored, req.GetBaseFailurePolicy())
	if moved && !proto.Equal(stored, req.GetFailurePolicy()) {
		return nil, errFailurePolicyMoved
	}
	if _, err = qtx.SetResourceEnvironmentDeployPolicy(ctx, params); err != nil {
		return nil, fmt.Errorf("set resource failure policy: %w", err)
	}
	return failurePolicyChanges(before, params), nil
}

// failurePolicyChanges pairs each failure policy setting with its value before and after.
func failurePolicyChanges(
	before genDb.ResourceEnvironment,
	after genDb.SetResourceEnvironmentDeployPolicyParams,
) map[string]audit.Change {
	return audit.Diff(
		map[string]any{
			fieldRestartPolicy: before.RestartPolicy, fieldMaxRestarts: before.MaxRestarts,
			fieldDeployTimeout: before.DeployTimeoutSeconds,
		},
		map[string]any{
			fieldRestartPolicy: after.RestartPolicy, fieldMaxRestarts: after.MaxRestarts,
			fieldDeployTimeout: after.DeployTimeoutSeconds,
		},
	)
}

// Failure policy fields in resource.updated.
const (
	fieldRestartPolicy = "failurePolicy.restartPolicy"
	fieldMaxRestarts   = "failurePolicy.maxRestarts"
	fieldDeployTimeout = "failurePolicy.deployTimeoutSeconds"
)

// fieldSlug names a slug change in resource.updated.
const fieldSlug = "slug"

// lockResourceUpdate separates shared metadata changes from one environment's runtime settings.
func lockResourceUpdate(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
	metadataChanged bool,
) (uuid.UUID, error) {
	if changesPlacements(req) {
		if err := ensureOrganizationActive(ctx, qtx, resourceID); err != nil {
			return uuid.Nil, err
		}
	}
	var environmentID uuid.UUID
	if changesPlacements(req) || req.GetFailurePolicy() != nil {
		var err error
		environmentID, err = parseID("environment_id", req.GetEnvironmentId())
		if err != nil {
			return uuid.Nil, err
		}
		if _, err = resourceEnvironment(ctx, qtx, resourceID, environmentID); err != nil {
			return uuid.Nil, err
		}
	}
	if metadataChanged {
		if err := lockResourceEnvironments(ctx, qtx, resourceID); err != nil {
			return uuid.Nil, err
		}
		if err := lockResource(ctx, qtx, resourceID); err != nil {
			return uuid.Nil, err
		}
	} else if environmentID != uuid.Nil {
		if _, err := lockEnvironment(ctx, qtx, environmentID); err != nil {
			return uuid.Nil, err
		}
	}
	return environmentID, nil
}

// changesPlacements reports whether the update can change what runs: regions, job settings, run
// settings, a bucket's rules or a volume's size.
func changesPlacements(req *resourcev1.UpdateResourceRequest) bool {
	switch {
	case req.GetRegions() != nil, req.GetJob() != nil, req.GetRun() != nil, req.VolumeSizeGib != nil:
		return true
	default:
		return changesBucket(req)
	}
}

func updateResourceMetadata(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	params genDb.UpdateResourceParams,
) error {
	reslug := params.Slug != nil && *params.Slug != resource.Slug
	if reslug && resource.Partial != nil {
		return errManagedResourceSlug.Detail("partial %s", *resource.Partial)
	}
	if reslug {
		// Its own references name the old slug too.
		none := func(genDb.ListReferenceCandidatesRow) bool { return false }
		if err := checkUnreferenced(ctx, qtx, resource.ID, none); err != nil {
			return err
		}
	}
	_, err := qtx.UpdateResource(ctx, params)
	if keyErr := resourceKeyConflict(err, derefString(params.Name), derefString(params.Slug)); keyErr != nil {
		return keyErr
	}
	if err != nil {
		return fmt.Errorf("update resource: %w", err)
	}
	if reslug {
		resource.Slug = *params.Slug
		if renameErr := renamePlacements(ctx, qtx, resource); renameErr != nil {
			return renameErr
		}
	}
	return bumpResourceEnvironmentRevisions(ctx, qtx, resource.ID)
}

// failurePolicyParams stores a failure policy a request sets in full, once the controller would accept it.
func failurePolicyParams(
	resourceID, environmentID uuid.UUID,
	policy *deploymentv1.FailurePolicy,
) (genDb.SetResourceEnvironmentDeployPolicyParams, error) {
	mode := servicedefaults.RestartMode(policy.GetRestartPolicy())
	filled := servicedefaults.FailurePolicy{
		Restart:              locoControllerV1.RestartPolicySpec{Mode: mode, MaxRestarts: policy.GetMaxRestarts()},
		DeployTimeoutSeconds: policy.GetDeployTimeoutSeconds(),
	}
	if err := filled.Validate(); err != nil {
		return genDb.SetResourceEnvironmentDeployPolicyParams{}, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	params := genDb.SetResourceEnvironmentDeployPolicyParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
		RestartPolicy:        new(string(mode)),
		DeployTimeoutSeconds: new(filled.DeployTimeoutSeconds),
	}
	if mode == locoControllerV1.RestartOnFailure {
		params.MaxRestarts = new(filled.Restart.MaxRestarts)
	}
	return params, nil
}

// DeleteResource deletes a resource
func (s *ResourceServer) DeleteResource(
	ctx context.Context,
	req *resourcev1.DeleteResourceRequest,
) (*resourcev1.DeleteResourceResponse, error) {
	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.DeleteResource, resourceID); err != nil {
		return nil, err
	}

	res, err := s.queries.GetResourceByID(ctx, resourceID)
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	if res.Type == genDb.ResourceTypeVolume {
		return nil, errVolumeDelete
	}

	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		if lockErr := lockWorkspaceEnvironments(ctx, qtx, res.WorkspaceID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resourceID); lockErr != nil {
			return lockErr
		}
		own := func(row genDb.ListReferenceCandidatesRow) bool { return row.ID == resourceID }
		if useErr := checkUnreferenced(ctx, qtx, resourceID, own); useErr != nil {
			return useErr
		}
		if removeErr := removeResourcePlacements(ctx, qtx, res.ID); removeErr != nil {
			return removeErr
		}
		if purgeErr := purgeBuckets(ctx, tx, qtx, s.purges, []uuid.UUID{resourceID}); purgeErr != nil {
			return purgeErr
		}
		if bumpErr := bumpResourceEnvironmentRevisions(ctx, qtx, resourceID); bumpErr != nil {
			return bumpErr
		}

		if deleteErr := qtx.DeleteResource(ctx, resourceID); deleteErr != nil {
			return fmt.Errorf("delete resource: %w", deleteErr)
		}
		if recordErr := recordResourceDeleted(ctx, qtx, audit.Action{
			WorkspaceID: new(res.WorkspaceID),
			Target:      audit.Target{Type: events.SubjectResource, ID: new(resourceID), Name: res.Name},
			Data:        map[string]any{events.FieldName: res.Name},
		}); recordErr != nil {
			return recordErr
		}
		return s.purges.Enqueue(ctx, tx, purge.Resource(res.WorkspaceID, resourceID))
	})
	if err != nil {
		return nil, fmt.Errorf("delete resource: %w", err)
	}

	return &resourcev1.DeleteResourceResponse{}, nil
}

// ListRegions lists cluster regions and their availability for an environment.
func (s *ResourceServer) ListRegions(
	ctx context.Context,
	req *resourcev1.ListRegionsRequest,
) (*resourcev1.ListRegionsResponse, error) {
	environmentID := uuid.MustParse(req.GetEnvironmentId())
	_, err := visibleEnvironment(ctx, s.queries, s.authz, environmentID, actions.ListRegions)
	if err != nil {
		return nil, err
	}
	clusters, err := s.queries.ListClusterRegions(ctx, genDb.ListClusterRegionsParams{
		Platform: string(s.defaults.TargetPlatform), SilentAfterSeconds: s.clusterSilentAfter.Seconds(),
	})
	if err != nil {
		return nil, fmt.Errorf("list cluster regions: %w", err)
	}
	smallest := capacity.Replica{CPU: locoControllerV1.MinCPUMillis, Memory: locoControllerV1.MinMemoryBytes}
	ids := make([]uuid.UUID, 0, len(clusters))
	for _, cluster := range clusters {
		ids = append(ids, cluster.ID)
	}
	rooms, err := readVolumeRooms(ctx, s.queries, ids)
	if err != nil {
		return nil, err
	}
	regions := make([]*resourcev1.RegionInfo, 0, len(clusters))
	for _, cluster := range clusters {
		availability := resourcev1.RegionAvailability_REGION_AVAILABILITY_OFFLINE
		if cluster.Available {
			room, roomErr := clusterRoom(ctx, s.queries, cluster.ID)
			if roomErr != nil {
				return nil, roomErr
			}
			availability = resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE
			if room.Fits(string(s.defaults.TargetPlatform), smallest) == 0 {
				availability = resourcev1.RegionAvailability_REGION_AVAILABILITY_FULL
			}
		}
		regions = append(regions, &resourcev1.RegionInfo{
			Region:       cluster.Region,
			HealthStatus: derefString(cluster.HealthStatus),
			Availability: availability,
			Cluster: &resourcev1.RegionCluster{
				Id:     cluster.ID.String(),
				Name:   cluster.Name,
				Builds: runsBuilds(cluster.Role),
			},
			Volumes:                cluster.Volumes,
			VolumeBackups:          cluster.VolumeBackups,
			VolumeLargestFreeBytes: rooms.largest(cluster.ID, cluster.VolumeLargestFreeBytes),
		})
	}
	return &resourcev1.ListRegionsResponse{Regions: regions}, nil
}

// ScaleResource scales a resource by creating a new deployment with updated resources
func (s *ResourceServer) ScaleResource(
	ctx context.Context,
	req *resourcev1.ScaleResourceRequest,
) (*resourcev1.ScaleResourceResponse, error) {
	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.ScaleResource, resourceID); err != nil {
		return nil, err
	}

	if err = validateScaleRequest(req); err != nil {
		return nil, err
	}

	res, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrResourceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}

	env, err := s.queries.GetEnvironmentByID(ctx, uuid.MustParse(req.GetEnvironmentId()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrEnvironmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}
	if env.WorkspaceID != res.WorkspaceID {
		return nil, ErrEnvironmentNotFound
	}

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := lockOrganization(ctx, qtx, res.WorkspaceID); lockErr != nil {
			return lockErr
		}
		if _, lockErr := lockEnvironment(ctx, qtx, env.ID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resourceID); lockErr != nil {
			return lockErr
		}
		currentResource, getErr := qtx.GetResourceByID(ctx, resourceID)
		if getErr != nil {
			return fmt.Errorf("read resource before scaling: %w", getErr)
		}
		if currentResource.Type == genDb.ResourceTypeJob {
			return s.scaleJobDeployments(ctx, qtx, currentResource, env.ID, req)
		}
		if currentResource.Type != genDb.ResourceTypeService {
			return errOnlyServiceResources
		}
		return s.scaleCurrentDeployments(ctx, qtx, currentResource, env.ID, req)
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.ScaleResourceResponse{}, nil
}

// scaleCurrentDeployments creates one deployment per deployment live in the scaled regions,
// copying it with the new sizing; regions that run the same deployment scale together.
func (s *ResourceServer) scaleCurrentDeployments(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.ScaleResourceRequest,
) error {
	resourceID := res.ID
	groups, err := liveDeploymentsByRegion(ctx, qtx, resourceID, environmentID, req.GetRegion())
	if err != nil {
		return err
	}

	plans := make([]regionRedeploy, 0, len(groups))
	for _, group := range groups {
		current := group[0]
		serviceDeploymentSpec, specErr := currentServiceSpec(current.Deployment, res.Type)
		if specErr != nil {
			return specErr
		}
		targets := make(map[string]*deploymentv1.RegionDeploymentTarget, len(group))
		changed := false
		for _, region := range group {
			target := serviceDeploymentSpec.GetRegions()[region.Region]
			if target == nil {
				return errPreviousDeploymentNoSpec
			}
			changed = changed || scaleChangesDeployment(req, target, region.Replicas)
			applyScale(req, target)
			targets[region.Region] = target
		}
		if !changed {
			continue
		}
		serviceDeploymentSpec.Regions = targets
		plans = append(plans, regionRedeploy{source: group, service: serviceDeploymentSpec})
	}

	if len(plans) == 0 {
		return errScaleUnchanged
	}

	config, err := resourceEnvironment(ctx, qtx, resourceID, environmentID)
	if err != nil {
		return err
	}
	for _, plan := range plans {
		if policyErr := freezeDeploymentDefaults(plan.service, config, s.defaults); policyErr != nil {
			return policyErr
		}
	}

	scaled := map[string]any{events.FieldEnvironmentID: environmentID.String()}
	if req.Replicas != nil {
		scaled[events.FieldReplicas] = req.GetReplicas()
	}
	if req.Cpu != nil {
		scaled[events.FieldCPU] = req.GetCpu()
	}
	if req.Memory != nil {
		scaled[events.FieldMemory] = req.GetMemory()
	}
	if req.Region != nil {
		scaled[events.FieldRegion] = req.GetRegion()
	}
	scaledBy := uuid.Must(uuid.NewV7())
	if err = s.redeployRegions(ctx, qtx, res, environmentID, plans, scaledBy); err != nil {
		return err
	}
	if err = audit.Record(ctx, qtx, audit.Action{
		ID:            scaledBy,
		Name:          audit.ResourceScaled,
		EnvironmentID: new(environmentID),
		WorkspaceID:   new(res.WorkspaceID),
		Target:        audit.Target{Type: events.SubjectResource, ID: new(resourceID), Name: res.Name},
		Data:          scaled,
	}); err != nil {
		return err
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return fmt.Errorf("decode scaled environment spec: %w", err)
	}
	for _, plan := range plans {
		for region, target := range plan.service.GetRegions() {
			spec.GetService().Regions[region] = &resourcev1.RegionTarget{Enabled: true,
				Cpu: target.GetCpu(), Memory: target.GetMemory(), MinReplicas: target.GetMinReplicas(),
				MaxReplicas: target.GetMaxReplicas(), Scalers: target.GetScalers()}
		}
	}
	data, err := protojson.Marshal(spec.GetService())
	if err != nil {
		return fmt.Errorf("marshal scaled environment spec: %w", err)
	}
	if _, err := qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: resourceID, EnvironmentID: environmentID, Spec: data,
	}); err != nil {
		return fmt.Errorf("save scaled environment settings: %w", err)
	}
	return nil
}

// regionRedeploy is a copy of the deployment live in some regions with a new spec: a service's,
// or a job's in job.
type regionRedeploy struct {
	source  []liveDeployment
	service *deploymentv1.ServiceDeploymentSpec
	job     *deploymentv1.JobDeploymentSpec
	// resolved is the variables the copy runs; nil keeps the source's.
	resolved *varref.Resolved
	// building is the versions waiting for a build in the plan's regions that wait on beside the copy.
	building []liveDeployment
}

func (r regionRedeploy) platform() string {
	if r.job != nil {
		return r.job.GetPlatform()
	}
	return r.service.GetPlatform()
}

var (
	errNoDeploymentInRegion = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"resource has no active deployment in region",
	)
	errPreviousDeploymentNoSpec = rpcerr.NewCoded(connect.CodeInvalidArgument, "previous deployment has no spec")
)

// liveDeploymentsByRegion returns the regions of the environment, or the requested one, grouped
// by the deployment live there, newest deployment first.
func liveDeploymentsByRegion(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID uuid.UUID,
	environmentID uuid.UUID,
	requestedRegion string,
) ([][]liveDeployment, error) {
	live, err := listLiveDeploymentsForEnvironment(ctx, qtx, resourceID, environmentID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var groups [][]liveDeployment
	for _, region := range live {
		if seen[region.Region] || requestedRegion != "" && region.Region != requestedRegion {
			continue
		}
		seen[region.Region] = true
		index := slices.IndexFunc(groups, func(group []liveDeployment) bool { return group[0].ID == region.ID })
		if index < 0 {
			groups = append(groups, []liveDeployment{region})
			continue
		}
		groups[index] = append(groups[index], region)
	}
	if len(groups) > 0 {
		return groups, nil
	}
	if requestedRegion != "" {
		return nil, errNoDeploymentInRegion.Detail("%s", requestedRegion)
	}
	return nil, errNoActiveDeployment
}

func currentServiceSpec(
	current genDb.Deployment,
	resourceType genDb.ResourceType,
) (*deploymentv1.ServiceDeploymentSpec, error) {
	if len(current.Spec) == 0 {
		return nil, errPreviousDeploymentNoSpec
	}

	deploymentSpec, err := converter.StoredDeploymentSpec(current, resourceType)
	if err != nil {
		return nil, fmt.Errorf("decode deployment %s spec: %w", current.ID, err)
	}

	serviceDeploymentSpec := deploymentSpec.GetService()
	if serviceDeploymentSpec == nil {
		return nil, errOnlyServiceResources
	}

	return serviceDeploymentSpec, nil
}

// redeployRegions records a deployment per plan; the caller holds the resource's lock.
func (s *ResourceServer) redeployRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	plans []regionRedeploy,
	requested uuid.UUID,
) error {
	_, counts, err := workspaceLimits(ctx, qtx, s.counts, res.WorkspaceID)
	if err != nil {
		return err
	}
	render, err := newPlacementRenderer(ctx, qtx, res, environmentID, s.defaults)
	if err != nil {
		return err
	}
	if bumpErr := bumpEnvironmentRevision(ctx, qtx, environmentID); bumpErr != nil {
		return bumpErr
	}
	for _, plan := range plans {
		clusters, clusterErr := eligibleClusters(
			ctx,
			qtx,
			s.clusterSilentAfter,
			workloadplatform.Platform(plan.platform()),
		)
		if clusterErr != nil {
			return clusterErr
		}
		regions := make([]string, 0, len(plan.source))
		for _, region := range plan.source {
			regions = append(regions, region.Region)
		}
		mount := cmp.Or(plan.job.GetVolume(), plan.service.GetVolume())
		targets, targetErr := deploymentTargets(
			ctx, qtx, clusters, environmentID, mount, regions, plan.platform(), s.clusterSilentAfter,
		)
		if targetErr != nil {
			return targetErr
		}
		source := plan.source[0]
		variables := cmp.Or(plan.resolved, new(storedResolution(source.Deployment)))
		resolved, resolveErr := withCurrentBucketKeys(ctx, qtx, environmentID, *variables)
		if resolveErr != nil {
			return resolveErr
		}
		if err = detachBuilding(ctx, qtx, plan.building); err != nil {
			return err
		}
		history := &counts
		if len(plan.building) > 0 {
			// Pruning would count a detached version as canceled. Its own copy prunes.
			history = nil
		}
		deploymentID, deployErr := createDeployment(ctx, qtx, history, newDeployment{
			params: genDb.CreateDeploymentParams{
				ResourceID:         res.ID,
				EnvironmentID:      environmentID,
				RequestedByAuditID: requested,
				CommitSha:          source.CommitSha,
				CommitDirty:        source.CommitDirty,
				Trigger:            genDb.DeploymentTriggerScale,
				SourceDeploymentID: &source.ID,
			},
			service:  plan.service,
			job:      plan.job,
			resolved: resolved,
			targets:  targets,
			render:   render.payload,
		})
		if deployErr != nil {
			return deployErr
		}
		if err = reattachBuilding(ctx, qtx, plan.building); err != nil {
			return err
		}
		created := deploymentCreatedEvent(res, environmentID, deploymentID, regions, genDb.DeploymentTriggerScale)
		if eventErr := events.Observe(ctx, qtx, created); eventErr != nil {
			return eventErr
		}
	}
	return nil
}

// detachBuilding takes versions waiting for a build off their regions and leaves the build running, so
// placing another version there cancels neither. reattachBuilding puts them back.
func detachBuilding(ctx context.Context, qtx *genDb.Queries, building []liveDeployment) error {
	for _, region := range building {
		if err := qtx.FinishPendingRegion(ctx, genDb.FinishPendingRegionParams{
			DeploymentID: &region.ID, ClusterID: region.ClusterID,
			Outcome: genDb.PlacementStatusCanceled, Snapshot: []byte("{}"),
		}); err != nil {
			return fmt.Errorf("detach building deployment %s: %w", region.ID, err)
		}
	}
	return nil
}

func reattachBuilding(ctx context.Context, qtx *genDb.Queries, building []liveDeployment) error {
	for _, region := range building {
		if err := qtx.ReserveBuildPlacement(ctx, genDb.ReserveBuildPlacementParams{
			DeploymentID: region.ID, ClusterID: region.ClusterID, Region: region.Region,
		}); err != nil {
			return fmt.Errorf("reattach building deployment %s: %w", region.ID, err)
		}
	}
	return nil
}

func validateScaleRequest(r *resourcev1.ScaleResourceRequest) error {
	if r.GetReplicas() == 0 && r.GetCpu() == "" && r.GetMemory() == "" {
		return errScaleNothingRequested
	}

	if cpu := r.GetCpu(); cpu != "" {
		if _, err := servicedefaults.ParseCPU(cpu); err != nil {
			return connect.NewError(connect.CodeInvalidArgument, publicInvalidRequest).WithCause(err)
		}
	}

	if memory := r.GetMemory(); memory != "" {
		if _, err := servicedefaults.ParseMemory(memory); err != nil {
			return connect.NewError(connect.CodeInvalidArgument, publicInvalidRequest).WithCause(err)
		}
	}

	return nil
}

func scaleChangesDeployment(
	r *resourcev1.ScaleResourceRequest,
	target *deploymentv1.RegionDeploymentTarget,
	currentReplicas int32,
) bool {
	if r.GetCpu() != "" && r.GetCpu() != target.GetCpu() {
		return true
	}

	if r.GetMemory() != "" && r.GetMemory() != target.GetMemory() {
		return true
	}

	return r.GetReplicas() != 0 && (r.GetReplicas() != currentReplicas || target.GetScalers().GetEnabled())
}

func applyScale(r *resourcev1.ScaleResourceRequest, target *deploymentv1.RegionDeploymentTarget) {
	if cpu := r.GetCpu(); cpu != "" {
		target.Cpu = &cpu
	}
	if memory := r.GetMemory(); memory != "" {
		target.Memory = &memory
	}
	replicas := r.GetReplicas()
	if replicas == 0 {
		return
	}
	target.MinReplicas = &replicas
	target.MaxReplicas = &replicas
	target.Scalers = &deploymentv1.Scalers{}
}

// resourceDomainToListProto converts the domains of a resource, giving a bucket's its address. A bucket on a
// store with a hostname has that hostname as its domain, which is under no app domain.
func resourceDomainToListProto(
	domains []genDb.ListResourceDomainsForResourcesRow, resourceType genDb.ResourceType,
) []*domainv1.ResourceDomain {
	protoDomains := make([]*domainv1.ResourceDomain, 0, len(domains))
	for _, row := range domains {
		d := row.ResourceDomain
		domain := &domainv1.ResourceDomain{
			Id:            d.ID.String(),
			ResourceId:    d.ResourceID.String(),
			EnvironmentId: d.EnvironmentID.String(),
			Domain:        d.Domain,
			DomainSource:  domainv1.DomainSource_DOMAIN_SOURCE_APP,
			CreatedAt:     timestamppb.New(d.CreatedAt),
			UpdatedAt:     timestamppb.New(d.UpdatedAt),
		}

		domain.SubdomainLabel = d.SubdomainLabel
		domain.AppDomain = d.AppDomain
		if resourceType == genDb.ResourceTypeBucket {
			address := bucketaddress.Of(d.Domain, row.BucketHostname)
			domain.BucketAddress = &domainv1.BucketAddress{Endpoint: address.Endpoint, Url: address.URL}
			if row.BucketHostname != "" {
				domain.Domain, domain.SubdomainLabel, domain.AppDomain = row.BucketHostname, nil, nil
			}
		}

		protoDomains = append(protoDomains, domain)
	}
	return protoDomains
}

// dbResourceToProto converts a database Resource to the proto Resource
// to be returned to client. Note: caller is responsible for fetching domains separately.
func (s *ResourceServer) dbResourceToProto(
	res genDb.Resource,
	configs []genDb.ResourceEnvironment,
	statuses []*resourcev1.EnvironmentStatus,
	domains []genDb.ListResourceDomainsForResourcesRow,
	volumes volumeStates,
) (*resourcev1.Resource, error) {
	environments, err := resourceEnvironmentsToProto(configs, res.Type, s.defaults, volumes)
	if err != nil {
		return nil, fmt.Errorf("decode spec of resource %s: %w", res.ID, err)
	}
	resourceType, err := resourceTypeProto(string(res.Type))
	if err != nil {
		return nil, err
	}

	return &resourcev1.Resource{
		Id:                  res.ID.String(),
		WorkspaceId:         res.WorkspaceID.String(),
		Slug:                res.Slug,
		Name:                res.Name,
		Type:                resourceType,
		Environments:        environments,
		Domains:             resourceDomainToListProto(domains, res.Type),
		CreatedBy:           res.CreatedBy.String(),
		CreatedAt:           timestamppb.New(res.CreatedAt),
		UpdatedAt:           timestamppb.New(res.UpdatedAt),
		Description:         &res.Description,
		Partial:             res.Partial,
		EnvironmentStatuses: statuses,
	}, nil
}

// GetResourceEnv returns the variables stored for the service or job in the environment as
// written, whether or not anything runs there. Secret values never appear there.
func (s *ResourceServer) GetResourceEnv(
	ctx context.Context,
	req *resourcev1.GetResourceEnvRequest,
) (*resourcev1.GetResourceEnvResponse, error) {
	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.GetResourceEnv, resourceID); err != nil {
		return nil, err
	}
	res, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrResourceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	env, err := s.queries.GetEnvironmentByID(ctx, uuid.MustParse(req.GetEnvironmentId()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrEnvironmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}
	if env.WorkspaceID != res.WorkspaceID {
		return nil, ErrEnvironmentNotFound
	}
	run, err := storedRun(ctx, s.queries, res.ID, env.ID)
	if errors.Is(err, errResourceEnvironmentNotFound) {
		return &resourcev1.GetResourceEnvResponse{Env: map[string]string{}}, nil
	}
	if err != nil {
		return nil, err
	}
	return &resourcev1.GetResourceEnvResponse{Env: run.GetEnv()}, nil
}

// ListResourceOutputs lists what each resource of the workspace provides to references in the
// environment. Variables that do not resolve are left out. With resource_id it lists only that
// resource, and resolves its variables against nothing but the resource itself. With
// references_only it lists no outputs.
func (s *ResourceServer) ListResourceOutputs(
	ctx context.Context,
	req *resourcev1.ListResourceOutputsRequest,
) (*resourcev1.ListResourceOutputsResponse, error) {
	var only *uuid.UUID
	if req.GetResourceId() != "" {
		only = new(uuid.MustParse(req.GetResourceId()))
		if err := authorize(ctx, s.authz, actions.GetResource, *only); err != nil {
			return nil, err
		}
	}
	env, err := s.queries.GetEnvironmentByID(ctx, uuid.MustParse(req.GetEnvironmentId()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrEnvironmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}
	var references variableReferences
	var usedBy map[string][]*resourcev1.ResourceUser
	if only == nil {
		if err = authorizeVisible(
			ctx, s.authz, actions.New(actions.ListResources, env.WorkspaceID), ErrEnvironmentNotFound,
		); err != nil {
			return nil, err
		}
		if req.GetReferencesOnly() {
			references.targets, err = listEnvironmentTargets(ctx, s.queries, env.WorkspaceID, env.ID)
		} else {
			references, err = loadVariableReferences(ctx, s.queries, env.WorkspaceID, env.ID)
		}
		usedBy = resourceUsers(references.targets)
	} else {
		references.targets, err = s.resourceTarget(ctx, env, *only)
	}
	if err != nil {
		return nil, err
	}
	targets := references.targets
	resources := make([]*resourcev1.ResourceOutputs, 0, len(targets))
	now := time.Now()
	for _, target := range targets {
		if target.resourceType == genDb.ResourceTypeJob {
			continue
		}
		var outputs []*resourcev1.ResourceOutput
		if !req.GetReferencesOnly() {
			outputs = providedOutputs(references.environment, target)
		}
		resources = append(resources, &resourcev1.ResourceOutputs{
			ResourceId:           target.id.String(),
			ResourceSlug:         target.slug,
			Outputs:              outputs,
			UsedBy:               usedBy[target.slug],
			KeysCreatedAt:        optionalTimestamp(target.keysCreatedAt),
			PreviousKeysExpireAt: previousKeysExpiry(target.previousKeysExpireAt, now),
		})
	}
	return &resourcev1.ListResourceOutputsResponse{Resources: resources}, nil
}

// providedOutputs lists the built-in outputs of target and its variables that resolve in env.
func providedOutputs(env varref.Environment, target environmentTarget) []*resourcev1.ResourceOutput {
	builtIns := varref.Outputs(target.slug, target.target)
	resolved := resolvableVariables(env, target.slug, target.target)
	outputs := make([]*resourcev1.ResourceOutput, 0, len(builtIns)+len(resolved))
	for _, output := range builtIns {
		value := output.Value
		if output.Secret {
			value = ""
		}
		outputs = append(outputs, &resourcev1.ResourceOutput{
			Key: output.Key, Value: value, BuiltIn: true, Secret: output.Secret,
		})
	}
	connections := map[string]bool{}
	for _, usage := range varref.ResourceUsages(target.target.Env) {
		if usage.Ref == (varref.Ref{Source: target.slug, Key: varref.PrivateHost}) {
			connections[usage.Variable] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(resolved)) {
		outputs = append(outputs, &resourcev1.ResourceOutput{
			Key: key, Value: resolved[key], Connection: connections[key],
		})
	}
	return outputs
}

// previousKeysExpiry is when a bucket's previous keys stop working, while they still work at now.
func previousKeysExpiry(expiresAt *time.Time, now time.Time) *timestamppb.Timestamp {
	if expiresAt == nil || !expiresAt.After(now) {
		return nil
	}
	return timestamppb.New(*expiresAt)
}

// resourceUsers maps each resource's slug to the other targets that refer to it, in targets' order.
func resourceUsers(targets []environmentTarget) map[string][]*resourcev1.ResourceUser {
	users := map[string][]*resourcev1.ResourceUser{}
	for _, target := range targets {
		read := map[string][]*resourcev1.VariableReference{}
		for _, usage := range varref.ResourceUsages(target.target.Env) {
			if used := usage.Ref.Source; used != target.slug {
				read[used] = append(
					read[used],
					&resourcev1.VariableReference{Variable: usage.Variable, Key: usage.Ref.Key},
				)
			}
		}
		for used, references := range read {
			users[used] = append(
				users[used],
				&resourcev1.ResourceUser{ResourceSlug: target.slug, References: references},
			)
		}
	}
	return users
}

// maxNamedUsers is how many resources ErrResourceInUse names.
const maxNamedUsers = 10

// checkUnreferenced refuses to take the slug of a resource away while stored variables refer to it,
// other than those ignore reports. The caller holds the locks of the workspace's environments,
// which every write of variables takes.
func checkUnreferenced(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID uuid.UUID,
	ignore func(genDb.ListReferenceCandidatesRow) bool,
) error {
	rows, err := qtx.ListReferenceCandidates(ctx, resourceID)
	if err != nil {
		return fmt.Errorf("list references to the resource: %w", err)
	}
	var users []string
	for _, row := range rows {
		if ignore(row) {
			continue
		}
		run, runErr := decodeRun(row.Run)
		if runErr != nil {
			return fmt.Errorf("%s: %w", row.Slug, runErr)
		}
		if slices.Contains(varref.ReferencedResources(run.GetEnv()), row.TargetSlug) {
			users = append(users, row.Slug+" in "+row.EnvironmentSlug)
		}
	}
	return resourceInUse(users)
}

// resourceInUse is the error for a resource that users refer to, nil for none.
func resourceInUse(users []string) error {
	if len(users) == 0 {
		return nil
	}
	named := strings.Join(users[:min(len(users), maxNamedUsers)], ", ")
	if more := len(users) - maxNamedUsers; more > 0 {
		return ErrResourceInUse.Detail("%s and %d more", named, more)
	}
	return ErrResourceInUse.Detail("%s", named)
}

// resourceTarget reads one resource of the environment's workspace as references in the
// environment see it: none for a bucket the environment has no address for. A resource the
// workspace does not hold returns the error of an environment that does not exist, so a caller
// with read on one resource cannot tell other workspaces' environments from missing ones.
func (s *ResourceServer) resourceTarget(
	ctx context.Context, env genDb.Environment, resourceID uuid.UUID,
) ([]environmentTarget, error) {
	row, err := s.queries.GetEnvironmentTarget(ctx, genDb.GetEnvironmentTargetParams{
		ResourceID: resourceID, WorkspaceID: env.WorkspaceID, EnvironmentID: env.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrEnvironmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get environment target: %w", err)
	}
	return environmentTargets([]genDb.ListEnvironmentTargetsRow{genDb.ListEnvironmentTargetsRow(row)})
}

// resolvableVariables resolves the variables of the resource named name, leaving out those that
// do not resolve.
func resolvableVariables(env varref.Environment, name string, target varref.Target) map[string]string {
	variables := maps.Clone(target.Env)
	for len(variables) > 0 {
		resolved, err := env.Resolve(name, target, variables)
		if err == nil {
			values := maps.Clone(resolved.Plain)
			maps.Copy(values, resolved.Secret)
			return values
		}
		failed := varref.VariableErrors(err)
		if len(failed) == 0 {
			break
		}
		for _, variable := range failed {
			delete(variables, variable.Name)
		}
	}
	return map[string]string{}
}

// validSlug reports whether slug can key a resource or an environment: a DNS label that is not
// reserved for private service discovery.
func validSlug(slug string) bool {
	return locoControllerV1.PrivateServiceName(slug) != ""
}

// validResourceSlug reports whether slug can key a resource: a valid slug that references to
// secrets do not reserve.
func validResourceSlug(slug string) bool {
	return validSlug(slug) && slug != varref.Secrets
}

// newResourceKeys checks a new resource's name and slug, deriving the slug from the name when
// the request leaves it out.
func newResourceKeys(req *resourcev1.CreateResourceRequest) (string, string, error) {
	name, ok := label(req.GetName())
	if !ok {
		return "", "", errInvalidResourceName
	}
	slug := req.GetSlug()
	if req.Slug == nil {
		slug = locofile.Slug(name)
	}
	if !validResourceSlug(slug) {
		return "", "", errInvalidResourceSlug
	}
	return name, slug, nil
}

// resourceKeyConflict maps a write that hit another resource's name or slug to its client error.
func resourceKeyConflict(err error, name, slug string) error {
	switch {
	case isUniqueViolation(err, pgResourceNameUnique):
		return ErrResourceNameNotUnique.Detail("%s", name)
	case isUniqueViolation(err, pgResourceSlugUnique):
		return ErrResourceSlugNotUnique.Detail("%s", slug)
	}
	return nil
}

// recordResourceDeleted records the request to delete the resource action targets and the
// resource.deleted event workspace members follow.
func recordResourceDeleted(ctx context.Context, qtx *genDb.Queries, action audit.Action) error {
	action.Name = audit.ResourceDeleted
	if err := audit.Record(ctx, qtx, action); err != nil {
		return err
	}
	return events.Observe(ctx, qtx, events.Observation{
		Type:        events.ResourceDeleted,
		OrgID:       action.OrgID,
		WorkspaceID: action.WorkspaceID,
		ResourceID:  action.Target.ID,
		SubjectType: events.SubjectResource,
		SubjectID:   action.Target.ID,
		Data:        action.Data,
	})
}

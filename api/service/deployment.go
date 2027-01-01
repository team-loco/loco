package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/observabilityconfig"
	"github.com/team-loco/loco/internal/regiontarget"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
)

var (
	ErrDeploymentNotFound = rpcerr.NewCoded(connect.CodeNotFound, "deployment not found")
)

var deploymentStatuses = map[genDb.DeploymentStatus]deploymentv1.DeploymentStatus{
	genDb.DeploymentStatusBuilding:   deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_BUILDING,
	genDb.DeploymentStatusDeploying:  deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEPLOYING,
	genDb.DeploymentStatusRunning:    deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING,
	genDb.DeploymentStatusDegraded:   deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEGRADED,
	genDb.DeploymentStatusSuperseded: deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_SUPERSEDED,
	genDb.DeploymentStatusFailed:     deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED,
	genDb.DeploymentStatusCanceled:   deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELED,
}

// deploymentStatusNames returns the database names of statuses.
func deploymentStatusNames(statuses []deploymentv1.DeploymentStatus) []string {
	var names []string
	for name, status := range deploymentStatuses {
		if slices.Contains(statuses, status) {
			names = append(names, string(name))
		}
	}
	return names
}

var placementStatuses = map[genDb.PlacementStatus]deploymentv1.PlacementStatus{
	genDb.PlacementStatusPending:    deploymentv1.PlacementStatus_PLACEMENT_STATUS_PENDING,
	genDb.PlacementStatusDeploying:  deploymentv1.PlacementStatus_PLACEMENT_STATUS_DEPLOYING,
	genDb.PlacementStatusRunning:    deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING,
	genDb.PlacementStatusDegraded:   deploymentv1.PlacementStatus_PLACEMENT_STATUS_DEGRADED,
	genDb.PlacementStatusFailed:     deploymentv1.PlacementStatus_PLACEMENT_STATUS_FAILED,
	genDb.PlacementStatusCanceled:   deploymentv1.PlacementStatus_PLACEMENT_STATUS_CANCELED,
	genDb.PlacementStatusSuperseded: deploymentv1.PlacementStatus_PLACEMENT_STATUS_SUPERSEDED,
}

var deploymentTriggers = map[genDb.DeploymentTrigger]deploymentv1.DeploymentTrigger{
	genDb.DeploymentTriggerDeploy:   deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_DEPLOY,
	genDb.DeploymentTriggerRedeploy: deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY,
	genDb.DeploymentTriggerRollback: deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK,
	genDb.DeploymentTriggerScale:    deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_SCALE,
	genDb.DeploymentTriggerPush:     deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_PUSH,
}

var deploymentTriggersFromProto = map[deploymentv1.DeploymentTrigger]genDb.DeploymentTrigger{
	deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_UNSPECIFIED: genDb.DeploymentTriggerDeploy,
	deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_DEPLOY:      genDb.DeploymentTriggerDeploy,
	deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY:    genDb.DeploymentTriggerRedeploy,
	deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK:    genDb.DeploymentTriggerRollback,
}

// withObservabilityDefaults fills unset observability settings with the API defaults for clients.
func withObservabilityDefaults(spec *deploymentv1.DeploymentSpec) {
	switch v := spec.GetSpec().(type) {
	case *deploymentv1.DeploymentSpec_Service:
		v.Service.Observability = observabilityconfig.Resolve(nil, v.Service.GetObservability()).Proto()
	case *deploymentv1.DeploymentSpec_Job:
		v.Job.Observability = observabilityconfig.Resolve(nil, v.Job.GetObservability()).Proto()
	}
}

// readSnapshot runs read on one read-only snapshot of the database, so a deployment and its regions
// read in separate statements agree.
func readSnapshot(ctx context.Context, db *pgxpool.Pool, read func(tx pgx.Tx) error) error {
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	return pgx.BeginTxFunc(ctx, db, options, read)
}

// getDeployment reads a deployment and its regions with q, which reads one snapshot.
func getDeployment(ctx context.Context, q genDb.Querier, id uuid.UUID) (*deploymentv1.Deployment, error) {
	row, err := q.GetDeploymentView(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDeploymentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get deployment: %w", err)
	}
	deployments, err := deploymentsToProto(ctx, q, []genDb.GetDeploymentViewRow{row})
	if err != nil {
		return nil, err
	}
	return deployments[0], nil
}

// deploymentsToProto converts deployment view rows, reading the regions of all of them with q in one query.
func deploymentsToProto(
	ctx context.Context,
	q genDb.Querier,
	rows []genDb.GetDeploymentViewRow,
) ([]*deploymentv1.Deployment, error) {
	if len(rows) == 0 {
		return []*deploymentv1.Deployment{}, nil
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.Deployment.ID
	}
	regionRows, err := q.ListDeploymentRegionViews(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list deployment regions: %w", err)
	}
	regions := map[uuid.UUID][]genDb.ListDeploymentRegionViewsRow{}
	for _, region := range regionRows {
		regions[region.DeploymentID] = append(regions[region.DeploymentID], region)
	}
	deployments := make([]*deploymentv1.Deployment, len(rows))
	for i, row := range rows {
		if deployments[i], err = deploymentProto(row, regions[row.Deployment.ID]); err != nil {
			return nil, err
		}
	}
	return deployments, nil
}

// deploymentProto converts a deployment view row and its regions, ordered by region and cluster.
func deploymentProto(
	row genDb.GetDeploymentViewRow,
	regions []genDb.ListDeploymentRegionViewsRow,
) (*deploymentv1.Deployment, error) {
	d := row.Deployment
	spec, err := converter.StoredDeploymentSpec(d, row.ResourceType)
	if err != nil {
		return nil, fmt.Errorf("decode spec of deployment %s: %w", d.ID, err)
	}
	withObservabilityDefaults(spec)
	var commit *deploymentv1.SourceCommit
	if d.CommitSha != nil {
		commit = &deploymentv1.SourceCommit{Sha: *d.CommitSha, Dirty: d.CommitDirty, Message: row.CommitMessage}
	}
	placements := make([]*deploymentv1.DeploymentPlacement, 0, len(regions))
	for _, region := range regions {
		placement := &deploymentv1.DeploymentPlacement{
			ClusterId:       region.ClusterID.String(),
			Region:          region.Region,
			DesiredReplicas: region.DesiredReplicas,
			Status:          placementStatuses[region.Status],
			Image:           region.Image,
			StartedAt:       optionalTimestamp(region.StartedAt),
			CompletedAt:     optionalTimestamp(region.CompletedAt),
			CurrentRevision: region.Revision,
			Live:            region.Live,
		}
		if region.PreviousDeploymentID != uuid.Nil {
			placement.PreviousDeploymentId = region.PreviousDeploymentID.String()
		}
		if region.SupersededBy != nil {
			placement.SupersededBy = region.SupersededBy.String()
		}
		if err = setPlacementRollout(
			placement,
			d.ResourceID.String(),
			deploymentBuild(spec).GetBuildId(),
			region.Snapshot,
			region.Observed,
		); err != nil {
			return nil, err
		}
		placements = append(placements, placement)
	}
	requestedBy, err := principalSnapshot(row.RequestedBy)
	if err != nil {
		return nil, fmt.Errorf("decode requester of deployment %s: %w", d.ID, err)
	}
	var canceledBy *auditv1.PrincipalSnapshot
	if row.CanceledBy != nil {
		if canceledBy, err = principalSnapshot(row.CanceledBy); err != nil {
			return nil, fmt.Errorf("decode canceler of deployment %s: %w", d.ID, err)
		}
	}
	source := ""
	if d.SourceDeploymentID != nil {
		source = d.SourceDeploymentID.String()
	}
	return &deploymentv1.Deployment{
		Id:                 d.ID.String(),
		ResourceId:         d.ResourceID.String(),
		EnvironmentId:      d.EnvironmentID.String(),
		Status:             deploymentStatuses[d.Status],
		CreatedAt:          timestamppb.New(d.CreatedAt),
		UpdatedAt:          timestamppb.New(d.UpdatedAt),
		StartedAt:          optionalTimestamp(d.StartedAt),
		CompletedAt:        optionalTimestamp(d.CompletedAt),
		SpecVersion:        d.SpecVersion,
		Spec:               spec,
		Commit:             commit,
		Placements:         placements,
		Trigger:            deploymentTriggers[d.Trigger],
		SourceDeploymentId: source,
		ResourceName:       row.ResourceName,
		RequestedBy:        requestedBy,
		CanceledBy:         canceledBy,
	}, nil
}

// DeploymentServer implements the DeploymentService gRPC server
type DeploymentServer struct {
	notifier       *pgnotify.Notifier
	db             *pgxpool.Pool
	queries        genDb.Querier
	resolver       ImageResolver
	registryHost   string
	defaults       servicedefaults.Defaults
	authz          *authz.Authorizer
	silentAfter    time.Duration
	maxSecretBytes int32
	counts         *configv1.CountLimits
}

// NewDeploymentServer creates a new DeploymentServer instance
func NewDeploymentServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	resolver ImageResolver,
	registryHost string,
	defaults servicedefaults.Defaults,
	clusterSilentAfter time.Duration,
	maxSecretBytes int32,
	counts *configv1.CountLimits,
	notifier *pgnotify.Notifier,
) *DeploymentServer {
	return &DeploymentServer{
		notifier:       notifier,
		db:             db,
		queries:        queries,
		resolver:       resolver,
		registryHost:   registryHost,
		defaults:       defaults,
		authz:          authz.New(queries),
		silentAfter:    clusterSilentAfter,
		maxSecretBytes: maxSecretBytes,
		counts:         counts,
	}
}

func (s *DeploymentServer) ResolveImage(
	ctx context.Context,
	req *deploymentv1.ResolveImageRequest,
) (*deploymentv1.ResolveImageResponse, error) {
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.CreateResource, workspaceID); err != nil {
		return nil, err
	}
	source := &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: req.GetImage()}
	pinned, port, err := pinPublicImage(ctx, s.resolver, s.registryHost, source)
	if err != nil {
		return nil, err
	}
	return &deploymentv1.ResolveImageResponse{
		Image:      pinned.GetImage(),
		Entrypoint: pinned.GetEntrypoint(),
		Cmd:        pinned.GetCmd(),
		Port:       port,
	}, nil
}

var errSourceDeployment = rpcerr.NewCoded(
	connect.CodeInvalidArgument,
	"a redeploy or rollback names the deployment it copies, of the same resource and environment",
)

// CreateDeployment creates one deployment of the resource in the environment, placed in every
// requested region, or in every enabled region when the request names none.
func (s *DeploymentServer) CreateDeployment(
	ctx context.Context,
	req *deploymentv1.CreateDeploymentRequest,
) (*deploymentv1.CreateDeploymentResponse, error) {
	if _, err := principalFrom(ctx); err != nil {
		return nil, err
	}

	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}

	required := actions.New(actions.CreateDeployment, resourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, ErrResourceNotFound); authErr != nil {
		return nil, authErr
	}

	resource, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrResourceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}

	environmentID := uuid.MustParse(req.GetEnvironmentId())

	env, err := s.queries.GetEnvironmentByID(ctx, environmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrEnvironmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}
	if env.WorkspaceID != resource.WorkspaceID {
		return nil, ErrEnvironmentNotFound
	}
	idem, err := requestIdempotency(req, resource.ID, env.ID)
	if err != nil {
		return nil, err
	}
	response, err := s.deployOnce(ctx, req, resource, env, idem)
	if err == nil {
		return response, nil
	}
	// The request this one repeats may have committed meanwhile; its deployment answers this one.
	recorded, found, lookupErr := recordedDeployment(ctx, s.queries, resource.Type, idem)
	if lookupErr != nil || found {
		return recorded, lookupErr
	}
	return nil, err
}

// deployOnce resolves the request's image, then records its deployment, or returns the one an earlier
// request with its idempotency key recorded. The key's lock holds a retry until the request it repeats
// has finished, so the retry finds that deployment before it records a second one.
func (s *DeploymentServer) deployOnce(
	ctx context.Context,
	req *deploymentv1.CreateDeploymentRequest,
	resource genDb.Resource,
	env genDb.Environment,
	idem idempotency,
) (*deploymentv1.CreateDeploymentResponse, error) {
	trigger := deploymentTriggersFromProto[req.GetTrigger()]
	source, err := s.sourceDeployment(ctx, req, resource.ID, env.ID, trigger)
	if err != nil {
		return nil, err
	}
	if err = rejectStorage(resource, errBucketDeploy, errVolumeDeploy); err != nil {
		return nil, err
	}
	d := deploymentRequest{
		req: req, resource: resource, env: env, trigger: trigger, source: source, idem: idem,
		savesPort: savesPort(req, source),
	}
	if d.input, err = s.loadInput(ctx, s.queries, d); err != nil {
		return nil, err
	}
	var response *deploymentv1.CreateDeploymentResponse
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if idem.key != nil {
			if lockErr := lockIdempotencyKey(ctx, qtx, idem); lockErr != nil {
				return lockErr
			}
			recorded, found, lookupErr := recordedDeployment(ctx, qtx, resource.Type, idem)
			if lookupErr != nil || found {
				response = recorded
				return lookupErr
			}
		}
		deploymentID, deployErr := s.deploy(ctx, qtx, d)
		if deployErr != nil {
			return deployErr
		}
		response = &deploymentv1.CreateDeploymentResponse{
			DeploymentId: deploymentID.String(),
			Build:        deploymentBuild(d.input.spec),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

// deploymentRequest is one deployment of a resource to record in an environment: the request,
// what triggered it, the deployment a redeploy or rollback copies, the input loadInput pinned, and
// the request's idempotency key. savesPort stores the port in the environment's configuration; a
// deploy of the stored settings, and a rollout that copies a running deployment, leave the stored one.
// setsRun marks the rollout of saved run settings, whose missing volume detaches the attached one.
type deploymentRequest struct {
	req       *deploymentv1.CreateDeploymentRequest
	resource  genDb.Resource
	env       genDb.Environment
	trigger   genDb.DeploymentTrigger
	source    *genDb.Deployment
	input     deploymentInput
	idem      idempotency
	savesPort bool
	setsRun   bool
}

// savesPort is whether a deployment stores its port: an edit of a running deployment does only when
// its save_mask names the port.
func savesPort(req *deploymentv1.CreateDeploymentRequest, source *genDb.Deployment) bool {
	if req.GetBaseDeploymentId() != "" {
		return slices.Contains(req.GetSaveMask().GetPaths(), portPath)
	}
	return req.GetSpec() != nil || source != nil
}

// loadInput reads the snapshot a service or job deployment records and pins its image. A deploy
// without a spec runs the resource's stored run settings.
func (s *DeploymentServer) loadInput(
	ctx context.Context,
	q genDb.Querier,
	d deploymentRequest,
) (deploymentInput, error) {
	req := d.req
	var runRevision int64
	if d.source == nil && req.GetSpec() == nil {
		spec, revision, err := storedDeploymentSpec(ctx, q, d.resource, d.env.ID)
		if err != nil {
			return deploymentInput{}, err
		}
		req = proto.CloneOf(req)
		req.Spec, runRevision = spec, revision
	}
	load := s.loadDeploymentInput
	if d.resource.Type == genDb.ResourceTypeJob {
		load = s.loadJobDeploymentInput
	}
	input, err := load(ctx, q, req, d.source, d.resource)
	input.runRevision = runRevision
	return input, err
}

// deploy records the deployment of a service or job in qtx.
func (s *DeploymentServer) deploy(ctx context.Context, qtx *genDb.Queries, d deploymentRequest) (uuid.UUID, error) {
	if d.resource.Type == genDb.ResourceTypeJob {
		return s.deployJob(ctx, qtx, d)
	}
	return s.deployService(ctx, qtx, d)
}

// deployService records one deployment of the service, placed in every requested region, or in
// every enabled region when the request names none.
func (s *DeploymentServer) deployService(
	ctx context.Context,
	qtx *genDb.Queries,
	d deploymentRequest,
) (uuid.UUID, error) {
	req, source, input := d.req, d.source, d.input
	requestSpec := input.spec
	platform := input.platform
	clusters, err := eligibleClusters(ctx, qtx, s.silentAfter, platform)
	if err != nil {
		return uuid.Nil, fmt.Errorf("get active clusters: %w", err)
	}
	_, counts, err := workspaceLimits(ctx, qtx, s.counts, d.resource.WorkspaceID)
	if err != nil {
		return uuid.Nil, err
	}
	lockedResource, err := lockDeploymentInput(ctx, qtx, d.resource, d.env.ID, input)
	if err != nil {
		return uuid.Nil, err
	}
	d.resource = lockedResource

	regions := req.GetRegions()
	if source != nil && len(regions) == 0 {
		regions = slices.Sorted(maps.Keys(requestSpec.GetService().GetRegions()))
	}
	config, err := s.deploymentEnvironment(ctx, qtx, lockedResource, d.env, requestSpec.GetService(), regions)
	if err != nil {
		return uuid.Nil, err
	}
	resourceSpec, err := converter.DeserializeResourceSpec(config.Spec, lockedResource.Type)
	if err != nil {
		return uuid.Nil, fmt.Errorf("decode resource environment spec: %w", err)
	}
	if err = checkRunRevision(config, input.runRevision); err != nil {
		return uuid.Nil, err
	}
	if err = checkBaseDeployment(ctx, qtx, config, req); err != nil {
		return uuid.Nil, err
	}
	render, err := newPlacementRenderer(ctx, qtx, lockedResource, d.env.ID, s.defaults)
	if err != nil {
		return uuid.Nil, err
	}
	if len(regions) == 0 {
		regions = regiontarget.Enabled(resourceSpec.GetService().GetRegions())
	}
	if err = settleVolume(ctx, authz.New(qtx), config, requestSpec, d); err != nil {
		return uuid.Nil, err
	}
	targets, err := deploymentTargets(
		ctx, qtx, clusters, d.env.ID, deploymentVolume(requestSpec), regions, string(platform), s.silentAfter,
	)
	if err != nil {
		return uuid.Nil, err
	}

	if req.GetRemoveHealthCheck() {
		if err = removeHealthCheck(ctx, qtx, lockedResource.ID, d.env.ID, resourceSpec.GetService()); err != nil {
			return uuid.Nil, err
		}
	}
	requestSpec.GetService().Platform = string(platform)
	mergedServiceSpec, err := prepareDeploymentSnapshot(
		resourceSpec,
		requestSpec,
		regions,
		config,
		source,
		s.defaults,
	)
	if err != nil {
		return uuid.Nil, err
	}

	resolved, err := s.resolveVariables(
		ctx,
		qtx,
		lockedResource,
		d.env.ID,
		varref.Target{Port: mergedServiceSpec.GetPort(), PublicHost: render.hostname},
		mergedServiceSpec.GetEnv(),
		source,
	)
	if err != nil {
		return uuid.Nil, err
	}

	run, err := requestedRun(config, req, mergedServiceSpec)
	if err != nil {
		return uuid.Nil, err
	}
	requested := uuid.Must(uuid.NewV7())
	deploymentID, err := createDeployment(ctx, qtx, &counts, newDeployment{
		params: genDb.CreateDeploymentParams{
			ResourceID:         lockedResource.ID,
			EnvironmentID:      d.env.ID,
			RequestedByAuditID: requested,
			CommitSha:          sourceCommitSHA(input.commit),
			CommitDirty:        input.commit.GetDirty(),
			Trigger:            d.trigger,
			SourceDeploymentID: sourceID(source),
			IdempotencyKey:     d.idem.key,
			RequestHash:        d.idem.hash,
		},
		service:  mergedServiceSpec,
		resolved: resolved,
		targets:  targets,
		render:   render.payload,
		run:      run,
	})
	if err != nil {
		return uuid.Nil, err
	}
	if d.savesPort {
		if err = savePort(ctx, qtx, config, resourceSpec.GetService(), mergedServiceSpec); err != nil {
			return uuid.Nil, err
		}
	}
	if err = checkVolumeSettings(ctx, qtx, lockedResource.ID, d.env.ID, s.defaults); err != nil {
		return uuid.Nil, err
	}
	if err = bumpEnvironmentRevision(ctx, qtx, d.env.ID); err != nil {
		return uuid.Nil, err
	}
	err = recordDeploymentCreated(ctx, qtx, requested, lockedResource, d.env.ID, deploymentID, regions, d.trigger)
	if err != nil {
		return uuid.Nil, err
	}
	return deploymentID, nil
}

// savePort stores the port a deployment runs with in the environment's configuration, beside the
// run settings the deployment stores. A deployment without a port clears only the port: the next one
// with a port uses the stored routing and health check.
func savePort(
	ctx context.Context,
	qtx *genDb.Queries,
	config genDb.ResourceEnvironment,
	spec *resourcev1.ServiceSpec,
	deployed *deploymentv1.ServiceDeploymentSpec,
) error {
	if spec.GetRouting().GetPort() == deployed.GetPort() {
		return nil
	}
	if spec.GetRouting() == nil {
		spec.Routing = &resourcev1.RoutingConfig{}
	}
	spec.Routing.Port = deployed.Port
	data, err := protojson.Marshal(spec)
	if err != nil {
		return fmt.Errorf("marshal resource spec: %w", err)
	}
	if _, err = qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: config.ResourceID, EnvironmentID: config.EnvironmentID, Spec: data,
	}); err != nil {
		return fmt.Errorf("save the service's port: %w", err)
	}
	return nil
}

// removeHealthCheck clears only this environment's default. Existing deployments keep their snapshots.
func removeHealthCheck(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
	spec *resourcev1.ServiceSpec,
) error {
	if spec.GetHealthCheck() == nil {
		return nil
	}
	spec.HealthCheck = nil
	specJSON, err := protojson.Marshal(spec)
	if err != nil {
		return fmt.Errorf("marshal resource spec: %w", err)
	}
	if _, err := qtx.UpdateResourceEnvironmentSpec(
		ctx,
		genDb.UpdateResourceEnvironmentSpecParams{ResourceID: resourceID, EnvironmentID: environmentID, Spec: specJSON},
	); err != nil {
		return fmt.Errorf("remove resource health check: %w", err)
	}
	if err := bumpEnvironmentRevision(ctx, qtx, environmentID); err != nil {
		return err
	}
	return audit.Record(ctx, qtx, audit.Action{
		Name:          audit.ResourceUpdated,
		EnvironmentID: new(environmentID),
		ResourceID:    new(resourceID),
		Target:        audit.Target{Type: events.SubjectResource, ID: new(resourceID)},
	})
}

// mergeRequestSpec fills a request's service spec for the target regions and checks its sizes.
func mergeRequestSpec(
	resourceSpec *resourcev1.ResourceSpec,
	requestSpec *deploymentv1.DeploymentSpec,
	regions []string,
	defaults servicedefaults.Defaults,
) (*deploymentv1.ServiceDeploymentSpec, error) {
	merged, err := converter.MergeDeploymentSpec(resourceSpec, requestSpec, regions, defaults)
	if errors.Is(err, converter.ErrRegionNotFound) || errors.Is(err, converter.ErrRegionDisabled) ||
		errors.Is(err, converter.ErrRegionNotTargeted) {
		return nil, &invalidInputError{public: publicInvalidRequest, err: err}
	}
	if err != nil {
		return nil, fmt.Errorf("%w: merge deployment spec: %w", errDesiredSpec, err)
	}
	if quantityErr := validateQuantities(merged.GetService()); quantityErr != nil {
		return nil, &invalidInputError{public: publicInvalidRequest, err: quantityErr}
	}
	return merged.GetService(), nil
}

type deploymentInput struct {
	spec     *deploymentv1.DeploymentSpec
	commit   *deploymentv1.SourceCommit
	platform workloadplatform.Platform
	// runRevision is the run_revision of the stored settings a deploy without a spec runs, 0 for
	// a deploy with a spec.
	runRevision int64
}

// lockDeploymentInput holds the runtime's lock order before reading metadata used by its snapshot.
func lockDeploymentInput(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	input deploymentInput,
) (genDb.Resource, error) {
	if err := lockOrganization(ctx, qtx, resource.WorkspaceID); err != nil {
		return genDb.Resource{}, err
	}
	if _, err := lockEnvironment(ctx, qtx, environmentID); err != nil {
		return genDb.Resource{}, err
	}
	locked, err := qtx.LockResourceRow(ctx, resource.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Resource{}, ErrResourceNotFound
	}
	if err != nil {
		return genDb.Resource{}, fmt.Errorf("lock resource: %w", err)
	}
	if err := lockPinnedBuildImage(ctx, qtx, deploymentBuild(input.spec)); err != nil {
		return genDb.Resource{}, err
	}
	return locked, nil
}

// loadDeploymentInput reads the authoritative snapshot and pins its image before the transaction.
func (s *DeploymentServer) loadDeploymentInput(
	ctx context.Context,
	q genDb.Querier,
	req *deploymentv1.CreateDeploymentRequest,
	source *genDb.Deployment,
	resource genDb.Resource,
) (deploymentInput, error) {
	input := deploymentInput{spec: req.GetSpec(), commit: req.GetCommit(), platform: s.defaults.TargetPlatform}
	if source != nil {
		changesSnapshot := req.GetSpec() != nil || req.GetCommit() != nil || req.GetRemoveHealthCheck()
		if changesSnapshot {
			return deploymentInput{}, rpcerr.NewCoded(
				connect.CodeInvalidArgument,
				"redeploy and rollback use source_deployment_id without spec, commit or remove_health_check",
			)
		}
		var err error
		input.spec, err = converter.StoredDeploymentSpec(*source, resource.Type)
		if err != nil {
			return deploymentInput{}, fmt.Errorf("decode source deployment snapshot: %w", err)
		}
		input.commit = nil
		if source.CommitSha != nil {
			input.commit = &deploymentv1.SourceCommit{Sha: *source.CommitSha, Dirty: source.CommitDirty}
		}
		input.platform = workloadplatform.Platform(input.spec.GetService().GetPlatform())
	}
	if input.spec.GetService() == nil {
		return deploymentInput{}, errOnlyServiceResources
	}
	build, err := pinBuildSource(
		ctx,
		q,
		s.resolver,
		s.registryHost,
		resource.ID,
		input.spec.GetService().GetBuild(),
		input.platform,
	)
	if err != nil {
		return deploymentInput{}, err
	}
	input.spec = proto.CloneOf(input.spec)
	input.spec.GetService().Build = build
	return input, nil
}

func prepareDeploymentSnapshot(
	resourceSpec *resourcev1.ResourceSpec,
	requestSpec *deploymentv1.DeploymentSpec,
	regions []string,
	config genDb.ResourceEnvironment,
	source *genDb.Deployment,
	defaults servicedefaults.Defaults,
) (*deploymentv1.ServiceDeploymentSpec, error) {
	if source != nil {
		return deploymentSnapshotForRegions(requestSpec.GetService(), regions)
	}
	service, err := mergeRequestSpec(resourceSpec, requestSpec, regions, defaults)
	if err != nil {
		return nil, err
	}
	if err = freezeDeploymentDefaults(service, config, defaults); err != nil {
		return nil, err
	}
	return service, nil
}

func deploymentSnapshotForRegions(
	service *deploymentv1.ServiceDeploymentSpec,
	regions []string,
) (*deploymentv1.ServiceDeploymentSpec, error) {
	snapshot := proto.CloneOf(service)
	snapshot.Regions = make(map[string]*deploymentv1.RegionDeploymentTarget, len(regions))
	for _, region := range regions {
		target := service.GetRegions()[region]
		if target == nil {
			return nil, &invalidInputError{
				public: publicInvalidRequest,
				err:    fmt.Errorf("%w: %s", converter.ErrRegionNotFound, region),
			}
		}
		snapshot.Regions[region] = target
	}
	if err := validateQuantities(snapshot); err != nil {
		return nil, &invalidSpecError{err: err}
	}
	if _, err := deploymentFailurePolicy(snapshot.GetFailurePolicy()); err != nil {
		return nil, &invalidSpecError{err: err}
	}
	return snapshot, nil
}

// sourceDeployment is the deployment a redeploy or rollback copies, which must belong to the
// same resource and environment; a deploy names none.
func (s *DeploymentServer) sourceDeployment(
	ctx context.Context,
	req *deploymentv1.CreateDeploymentRequest,
	resourceID, environmentID uuid.UUID,
	trigger genDb.DeploymentTrigger,
) (*genDb.Deployment, error) {
	if trigger == genDb.DeploymentTriggerDeploy {
		if req.GetSourceDeploymentId() != "" {
			return nil, errSourceDeployment
		}
		return nil, nil
	}
	if req.GetSourceDeploymentId() == "" {
		return nil, errSourceDeployment
	}
	source, err := s.queries.GetDeploymentByID(ctx, uuid.MustParse(req.GetSourceDeploymentId()))
	if errors.Is(err, pgx.ErrNoRows) || err == nil &&
		(source.ResourceID != resourceID || source.EnvironmentID != environmentID) {
		return nil, errSourceDeployment
	}
	if err != nil {
		return nil, fmt.Errorf("get source deployment: %w", err)
	}
	return &source, nil
}

func sourceID(source *genDb.Deployment) *uuid.UUID {
	if source == nil {
		return nil
	}
	return &source.ID
}

// GetDeployment retrieves a deployment by ID
func (s *DeploymentServer) GetDeployment(
	ctx context.Context,
	req *deploymentv1.GetDeploymentRequest,
) (*deploymentv1.GetDeploymentResponse, error) {
	deploymentID := uuid.MustParse(req.GetDeploymentId())
	row, regions, err := genDb.GetDeploymentSnapshot(ctx, s.db, deploymentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDeploymentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get deployment: %w", err)
	}
	required := actions.New(actions.GetDeployment, row.Deployment.ResourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, ErrDeploymentNotFound); authErr != nil {
		return nil, authErr
	}
	deployment, err := deploymentProto(row, regions)
	if err != nil {
		return nil, err
	}
	return &deploymentv1.GetDeploymentResponse{Deployment: deployment}, nil
}

// ListDeployments lists deployments the caller can read for a resource or workspace environment.
func (s *DeploymentServer) ListDeployments(
	ctx context.Context,
	req *deploymentv1.ListDeploymentsRequest,
) (*deploymentv1.ListDeploymentsResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	var resourceID, workspaceID, environmentID *uuid.UUID
	for _, field := range []struct {
		name   string
		value  string
		target **uuid.UUID
	}{
		{"resource_id", req.GetResourceId(), &resourceID},
		{"workspace_id", req.GetWorkspaceId(), &workspaceID},
		{"environment_id", req.GetEnvironmentId(), &environmentID},
	} {
		if field.value == "" {
			continue
		}
		id, parseErr := parseID(field.name, field.value)
		if parseErr != nil {
			return nil, parseErr
		}
		*field.target = &id
	}
	var since, until *time.Time
	if req.GetStartTime() != nil {
		if err = req.GetStartTime().CheckValid(); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "invalid start_time").WithCause(err)
		}
		value := req.GetStartTime().AsTime()
		since = &value
	}
	if req.GetEndTime() != nil {
		if err = req.GetEndTime().CheckValid(); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "invalid end_time").WithCause(err)
		}
		value := req.GetEndTime().AsTime()
		until = &value
	}
	statuses := deploymentStatusNames(req.GetStatuses())
	var buildID *uuid.UUID
	if req.GetBuildId() != "" {
		id, parseErr := parseID("build_id", req.GetBuildId())
		if parseErr != nil {
			return nil, parseErr
		}
		buildID = &id
	}
	readable := s.authz.ReadableEntities(p.Scopes)
	reached := actions.New(actions.ListResources, uuid.Nil)
	if resourceID != nil {
		reached = actions.New(actions.GetResource, *resourceID)
	} else if workspaceID != nil {
		reached.EntityID = *workspaceID
	}
	systemRead, err := systemReach(ctx, s.authz, p, reached)
	if err != nil {
		return nil, err
	}
	pageSize := normalizePageSize(req.GetPageSize())
	cursor, cursorErr := decodePositionCursor(req.GetPageToken())
	if cursorErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(cursorErr)
	}
	var deployments []*deploymentv1.Deployment
	var token string
	err = readSnapshot(ctx, s.db, func(tx pgx.Tx) error {
		q := genDb.New(tx)
		var rows []genDb.ListEnvironmentDeploymentsRow
		var readErr error
		if resourceID != nil {
			var resourceRows []genDb.ListResourceDeploymentsRow
			resourceRows, readErr = q.ListResourceDeployments(ctx, genDb.ListResourceDeploymentsParams{
				ResourceID:      *resourceID,
				EnvironmentID:   environmentID,
				SystemRead:      systemRead,
				OrganizationIds: readable.Organizations,
				WorkspaceIds:    readable.Workspaces,
				ResourceIds:     readable.Resources,
				Since:           since,
				Until:           until,
				Statuses:        statuses,
				BuildID:         buildID,
				PageSize:        pageSize + 1,
				PageToken:       cursor.ID,
				PageCreatedAt:   cursor.CreatedAt,
			})
			for _, row := range resourceRows {
				rows = append(rows, genDb.ListEnvironmentDeploymentsRow(row))
			}
		} else {
			planned := genDb.New(plannedPerCall{tx})
			rows, readErr = planned.ListEnvironmentDeployments(ctx, genDb.ListEnvironmentDeploymentsParams{
				WorkspaceID:     *workspaceID,
				EnvironmentID:   *environmentID,
				SystemRead:      systemRead,
				OrganizationIds: readable.Organizations,
				WorkspaceIds:    readable.Workspaces,
				ResourceIds:     readable.Resources,
				Since:           since,
				Until:           until,
				Statuses:        statuses,
				BuildID:         buildID,
				PageSize:        pageSize + 1,
				PageToken:       cursor.ID,
				PageCreatedAt:   cursor.CreatedAt,
			})
		}
		if readErr != nil {
			return fmt.Errorf("list deployments: %w", readErr)
		}
		rows, token = trimPage(rows, pageSize, func(row genDb.ListEnvironmentDeploymentsRow) (uuid.UUID, time.Time) {
			return row.Deployment.ID, row.Deployment.CreatedAt
		})
		views := make([]genDb.GetDeploymentViewRow, len(rows))
		for i, row := range rows {
			views[i] = genDb.GetDeploymentViewRow(row)
		}
		deployments, readErr = deploymentsToProto(ctx, q, views)
		return readErr
	})
	if err != nil {
		return nil, err
	}
	for _, deployment := range deployments {
		for _, placement := range deployment.GetPlacements() {
			placement.Replicas = nil
		}
		if req.GetView() != deploymentv1.DeploymentListView_DEPLOYMENT_LIST_VIEW_FULL {
			deployment.Build = deploymentBuild(deployment.GetSpec())
			deployment.Spec = nil
		}
	}
	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		return genDb.New(plannedPerCall{s.db}).CountDeployments(ctx, genDb.CountDeploymentsParams{
			ResourceID: resourceID, WorkspaceID: workspaceID, EnvironmentID: environmentID,
			SystemRead: systemRead, OrganizationIds: readable.Organizations,
			WorkspaceIds: readable.Workspaces, ResourceIds: readable.Resources,
			Since: since, Until: until, Statuses: statuses, BuildID: buildID, RowLimit: limit,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("count deployments: %w", err)
	}
	return &deploymentv1.ListDeploymentsResponse{Deployments: deployments, NextPageToken: token, TotalCount: total}, nil
}

// DeleteDeployment takes a deployment out of service and removes its Placements.
func (s *DeploymentServer) DeleteDeployment(
	ctx context.Context,
	req *deploymentv1.DeleteDeploymentRequest,
) (*deploymentv1.DeleteDeploymentResponse, error) {
	deploymentID := uuid.MustParse(req.GetDeploymentId())

	deployment, err := s.queries.GetDeploymentByID(ctx, deploymentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDeploymentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get deployment: %w", err)
	}

	required := actions.New(actions.DeleteDeployment, deployment.ResourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, ErrDeploymentNotFound); authErr != nil {
		return nil, authErr
	}

	resource, err := s.queries.GetResourceByID(ctx, deployment.ResourceID)
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	if err = rejectStorage(resource, errBucketDeploy, errVolumeDeploy); err != nil {
		return nil, err
	}

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if _, lockErr := lockEnvironment(ctx, qtx, deployment.EnvironmentID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resource.ID); lockErr != nil {
			return lockErr
		}
		live, listErr := listLiveDeploymentsForEnvironment(ctx, qtx, resource.ID, deployment.EnvironmentID)
		if listErr != nil {
			return listErr
		}
		for _, region := range live {
			if region.ID != deploymentID {
				continue
			}
			if retireErr := retireDeployment(ctx, qtx, resource, region); retireErr != nil {
				return retireErr
			}
		}
		return bumpEnvironmentRevision(ctx, qtx, deployment.EnvironmentID)
	})
	if err != nil {
		return nil, fmt.Errorf("delete deployment: %w", err)
	}

	return &deploymentv1.DeleteDeploymentResponse{}, nil
}

// deploymentRouting reads the routing frozen into the deployment.
func deploymentRouting(deploymentService *deploymentv1.ServiceDeploymentSpec) *resourcev1.RoutingConfig {
	return &resourcev1.RoutingConfig{
		PathPrefix:  deploymentService.GetRouting().GetPathPrefix(),
		IdleTimeout: deploymentService.GetRouting().GetIdleTimeout(),
	}
}

func validateQuantities(service *deploymentv1.ServiceDeploymentSpec) error {
	for _, target := range service.GetRegions() {
		if err := validateSize(target.GetCpu(), target.GetMemory()); err != nil {
			return err
		}
	}
	return nil
}

// validateSize rejects a cpu or memory that is not a Kubernetes quantity.
func validateSize(cpu, memory string) error {
	if _, err := servicedefaults.ParseCPU(cpu); err != nil {
		return err
	}
	_, err := servicedefaults.ParseMemory(memory)
	return err
}

// optionalTimestamp converts a nullable database time, mapping nil to a nil timestamp.
func optionalTimestamp(ts *time.Time) *timestamppb.Timestamp {
	if ts == nil {
		return nil
	}
	return timestamppb.New(*ts)
}

func sourceCommitSHA(commit *deploymentv1.SourceCommit) *string {
	if commit == nil {
		return nil
	}
	return new(commit.GetSha())
}

// workspaceLimits returns the organization of a workspace and its limits.
func workspaceLimits(
	ctx context.Context,
	q genDb.Querier,
	defaults *configv1.CountLimits,
	workspaceID uuid.UUID,
) (uuid.UUID, limits.Effective, error) {
	organizationID, err := q.GetOrganizationIDByWorkspaceID(ctx, workspaceID)
	if err != nil {
		return uuid.UUID{}, limits.Effective{}, fmt.Errorf("get workspace organization: %w", err)
	}
	counts, err := limits.ForOrg(ctx, q, defaults, organizationID)
	if err != nil {
		return uuid.UUID{}, limits.Effective{}, err
	}
	return organizationID, counts, nil
}

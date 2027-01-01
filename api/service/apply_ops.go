package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/api/purge"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/tracespan"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	specVersion = 1
)

var errNoBuildToDeploy = errors.New("the service has no build to deploy")

// applier performs the operations of one plan inside one transaction. builds are the builds it
// deploys per service; repositoryBuilds are the services whose builds start after the operations,
// which deploy them only then; deployed records the services the operations have deployed;
// provisioning creates services without deploying them.
type applier struct {
	// scaling marks the deployments of a region edit, which record the scale trigger.
	scaling          bool
	env              genDb.Environment
	organizationID   uuid.UUID
	partial          string
	file             *locofile.File
	live             liveEnvironment
	desired          map[string]configplan.State
	resolved         map[string]varref.Resolved
	builds           map[string]*deploymentv1.BuildSource
	repositoryBuilds map[string]configplan.SourceResult
	deployed         map[string]bool
	clusters         []appdomain.Cluster
	defaults         servicedefaults.Defaults
	started          []*planv1.StartedDeployment
	provisioning     bool
	silentAfter      time.Duration
	commit           *deploymentv1.SourceCommit
	// sources are the file's resolved repositories; nil leaves saved sources alone.
	sources map[configplan.Source]configplan.SourceResult
	// keepSavedSources leaves the saved source of each service without a repository alone.
	keepSavedSources bool
	// deleted lists the resources the operations deleted, whose telemetry the apply purges.
	deleted []uuid.UUID
	counts  limits.Effective
	placer  *StoragePlacer
	// bucketKeys is the environment's data key, unwrapped when the operations add buckets.
	bucketKeys bucketKeys
	// referencesStale is set once an operation adds a bucket, whose outputs resolved lacks.
	referencesStale bool
	// tx is the apply's transaction, which queues the telemetry purge of the buckets it deletes.
	tx     pgx.Tx
	purges *purge.Queue
}

// newApplier returns an applier for one environment with the organization's limits; the caller
// sets what the operations read.
func newApplier(
	env genDb.Environment,
	organizationID uuid.UUID,
	counts limits.Effective,
	defaults servicedefaults.Defaults,
	silentAfter time.Duration,
) *applier {
	return &applier{
		env:            env,
		organizationID: organizationID,
		counts:         counts,
		defaults:       defaults,
		silentAfter:    silentAfter,
		deployed:       map[string]bool{},
	}
}

func (a *applier) apply(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	switch op.Kind {
	case configplan.KindCreate:
		return a.create(ctx, qtx, op)
	case configplan.KindImport:
		return a.importService(ctx, qtx, op)
	case configplan.KindUpdate:
		return a.update(ctx, qtx, op)
	case configplan.KindDelete:
		return a.delete(ctx, qtx, op)
	default:
		panic(fmt.Errorf("%w: %d", errUnknownOperation, op.Kind))
	}
}

func (a *applier) create(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	if op.Desired.Stores() {
		return a.createStorage(ctx, qtx, op)
	}
	principal, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	regions := slices.Sorted(maps.Keys(op.Desired.Regions))
	specJSON, err := resourceSpecJSON(op.Desired)
	if err != nil {
		return err
	}
	resourceType := genDb.ResourceTypeService
	if op.Desired.Job != nil {
		resourceType = genDb.ResourceTypeJob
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
	partialParams := genDb.SetResourcePartialParams{ID: resourceID, Partial: &a.partial}
	if partialErr := qtx.SetResourcePartial(ctx, partialParams); partialErr != nil {
		return fmt.Errorf("set resource partial: %w", partialErr)
	}
	actionID := uuid.Must(uuid.NewV7())
	if _, configErr := qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{
		ResourceID: resourceID, EnvironmentID: a.env.ID, WorkspaceID: a.env.WorkspaceID,
		Spec: specJSON, SpecVersion: specVersion, PausedByAuditID: &actionID,
	}); configErr != nil {
		return fmt.Errorf("create resource environment: %w", configErr)
	}
	res, err := qtx.GetResourceByID(ctx, resourceID)
	if err != nil {
		return fmt.Errorf("get resource: %w", err)
	}
	a.live.resources[op.Service] = res
	if sourceErr := a.syncSource(ctx, qtx, res, op.Desired); sourceErr != nil {
		return sourceErr
	}
	if op.Desired.Job == nil {
		if deployErr := setDeployPolicy(ctx, qtx, resourceID, a.env.ID, op.Desired.Deploy); deployErr != nil {
			return deployErr
		}
	}
	if bumpErr := bumpResourceEnvironmentRevisions(ctx, qtx, resourceID); bumpErr != nil {
		return bumpErr
	}
	if domainErr := a.syncDomains(ctx, qtx, resourceID, op.Desired.Domains); domainErr != nil {
		return domainErr
	}
	if eventErr := audit.Record(ctx, qtx, audit.Action{
		ID:          actionID,
		Name:        audit.ResourceCreated,
		WorkspaceID: new(a.env.WorkspaceID),
		Target:      audit.Target{Type: events.SubjectResource, ID: new(resourceID)},
		Data:        map[string]any{events.FieldName: op.Service, events.FieldPartial: a.partial},
	}); eventErr != nil {
		return eventErr
	}
	if a.defersDeploy(op) {
		return nil
	}
	return a.deploy(ctx, qtx, res, op.Desired, regions)
}

// defersDeploy reports whether the operation leaves its service undeployed: provisioning deploys
// nothing, a repository build deploys the service after the operations, and a source service
// without a build waits for one.
func (a *applier) defersDeploy(op configplan.Operation) bool {
	_, building := a.repositoryBuilds[op.Service]
	unbuilt := op.NeedsDeploy && a.builds[op.Service] == nil
	return a.provisioning || building || unbuilt
}

func (a *applier) importService(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	res := a.live.resources[op.Service]
	if err := qtx.SetResourcePartial(ctx, genDb.SetResourcePartialParams{ID: res.ID, Partial: &a.partial}); err != nil {
		return fmt.Errorf("set resource partial: %w", err)
	}
	if err := bumpResourceEnvironmentRevisions(ctx, qtx, res.ID); err != nil {
		return err
	}
	if err := recordPartialTransfer(ctx, qtx, res, a.partial, ""); err != nil {
		return err
	}
	return a.update(ctx, qtx, op)
}

// delete removes the service from the environment, and deletes its resource when no other
// environment runs it. It reads where else the service runs under the resource lock.
func (a *applier) delete(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	res := a.live.resources[op.Service]
	if res.Type == genDb.ResourceTypeVolume {
		return a.deleteVolume(ctx, qtx, res)
	}
	configs, err := qtx.ListResourceEnvironments(ctx, []uuid.UUID{res.ID})
	if err != nil {
		return fmt.Errorf("list resource environments: %w", err)
	}
	for _, config := range configs {
		if config.EnvironmentID != a.env.ID {
			return a.removeFromEnvironment(ctx, qtx, res)
		}
	}
	// The plan refuses a delete that breaks a reference in its own environment. The file holds the
	// variables of a service it turns off in another.
	planned := func(row genDb.ListReferenceCandidatesRow) bool {
		return row.EnvironmentID == a.env.ID ||
			slices.Contains(locofile.Disabled(a.file, row.EnvironmentSlug), row.Slug)
	}
	if err := checkUnreferenced(ctx, qtx, res.ID, planned); err != nil {
		return err
	}
	if res.Type == genDb.ResourceTypeBucket {
		if err := purgeBuckets(ctx, a.tx, qtx, a.purges, []uuid.UUID{res.ID}); err != nil {
			return err
		}
	}
	if err := removeResourcePlacements(ctx, qtx, res.ID); err != nil {
		return err
	}
	if err := bumpResourceEnvironmentRevisions(ctx, qtx, res.ID); err != nil {
		return err
	}
	if err := qtx.DeleteResource(ctx, res.ID); err != nil {
		return fmt.Errorf("delete resource: %w", err)
	}
	a.deleted = append(a.deleted, res.ID)
	return recordResourceDeleted(ctx, qtx, audit.Action{
		WorkspaceID: new(res.WorkspaceID),
		Target:      audit.Target{Type: events.SubjectResource, ID: new(res.ID), Name: res.Name},
		Data:        map[string]any{events.FieldName: res.Name, events.FieldPartial: a.partial},
	})
}

// removeFromEnvironment deletes what the environment holds of a service another environment
// still runs: its deployments and placements and its domains. The resource stays.
func (a *applier) removeFromEnvironment(ctx context.Context, qtx *genDb.Queries, res genDb.Resource) error {
	if res.Type == genDb.ResourceTypeBucket {
		if err := a.purgeBucketHere(ctx, qtx, res); err != nil {
			return err
		}
	}
	for _, deployment := range a.live.deployments[res.ID] {
		if err := retireDeployment(ctx, qtx, res, deployment); err != nil {
			return err
		}
	}
	for _, domain := range a.live.domains[res.ID] {
		if err := qtx.DeleteResourceDomain(ctx, domain.ID); err != nil {
			return fmt.Errorf("delete domain %s: %w", domain.Domain, err)
		}
		if err := audit.Record(ctx, qtx, audit.Action{
			Name:          audit.DomainDeleted,
			EnvironmentID: new(a.env.ID),
			WorkspaceID:   new(res.WorkspaceID),
			ResourceID:    new(res.ID),
			Target:        audit.Target{Type: events.SubjectDomain, ID: new(domain.ID)},
			Data:          domainEventData(domain.Domain, domain.DomainSource, nil),
		}); err != nil {
			return err
		}
	}
	if err := qtx.DeleteResourceEnvironmentDeployments(ctx, genDb.DeleteResourceEnvironmentDeploymentsParams{
		ResourceID: res.ID, EnvironmentID: a.env.ID,
	}); err != nil {
		return fmt.Errorf("delete the environment's deployments: %w", err)
	}
	if _, err := qtx.DeleteResourceEnvironment(
		ctx,
		genDb.DeleteResourceEnvironmentParams{ResourceID: res.ID, EnvironmentID: a.env.ID},
	); err != nil {
		return fmt.Errorf("delete resource environment: %w", err)
	}
	return bumpEnvironmentRevision(ctx, qtx, a.env.ID)
}

// purgeBucketHere queues the telemetry purge of the bucket res has in the apply's environment, by
// its S3 name, which the bucket's records carry in place of a workspace and resource ID. A bucket
// with no row here has nothing to purge.
func (a *applier) purgeBucketHere(ctx context.Context, qtx *genDb.Queries, res genDb.Resource) error {
	bucket, err := qtx.GetBucket(ctx, genDb.GetBucketParams{ResourceID: res.ID, EnvironmentID: a.env.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get bucket: %w", err)
	}
	for _, job := range purge.Buckets([]string{bucket.BucketName}) {
		if err = a.purges.Enqueue(ctx, a.tx, job); err != nil {
			return err
		}
	}
	return nil
}

func (a *applier) createDomain(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID uuid.UUID,
	domain string,
) error {
	appDomain, label, err := appdomain.Match(domain, a.clusters, previewSlugOf(a.env))
	if err != nil {
		return &invalidInputError{public: publicInvalidRequest, err: err}
	}
	domainID, err := qtx.CreateResourceDomain(ctx, genDb.CreateResourceDomainParams{
		ResourceID:     resourceID,
		EnvironmentID:  a.env.ID,
		Domain:         domain,
		DomainSource:   genDb.DomainSourceApp,
		SubdomainLabel: &label,
		AppDomain:      &appDomain,
	})
	if isDomainTaken(err) {
		return errDomainInUse
	}
	if err != nil {
		return fmt.Errorf("create domain %s: %w", domain, err)
	}
	return audit.Record(ctx, qtx, audit.Action{
		Name:          audit.DomainCreated,
		EnvironmentID: new(a.env.ID),
		WorkspaceID:   new(a.env.WorkspaceID),
		ResourceID:    new(resourceID),
		Target:        audit.Target{Type: events.SubjectDomain, ID: new(domainID)},
		Data: domainEventData(domain, genDb.DomainSourceApp,
			map[string]any{events.FieldResourceID: resourceID.String()}),
	})
}

func (a *applier) deploy(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	state configplan.State,
	regions []string,
) error {
	build, err := a.currentBuild(ctx, qtx, res, state)
	if err != nil {
		return err
	}
	if lockErr := lockPinnedBuildImage(ctx, qtx, build); lockErr != nil {
		return lockErr
	}
	a.deployed[res.Slug] = true
	render, err := newPlacementRenderer(ctx, qtx, res, a.env.ID, a.defaults)
	if err != nil {
		return err
	}

	clusters, err := eligibleClusters(ctx, qtx, a.silentAfter, a.defaults.TargetPlatform)
	if err != nil {
		return err
	}
	config, configErr := resourceEnvironment(ctx, qtx, res.ID, a.env.ID)
	if configErr != nil {
		return configErr
	}
	stored, err := decodeRun(config.Run)
	if err != nil {
		return err
	}
	mount := stored.GetVolume()
	if !a.scaling {
		mount = a.mount(state)
	}
	targets, err := deploymentTargets(
		ctx, qtx, clusters, a.env.ID, mount, regions, string(a.defaults.TargetPlatform), a.silentAfter,
	)
	if err != nil {
		return err
	}
	requested := uuid.Must(uuid.NewV7())
	version := newDeployment{
		params: genDb.CreateDeploymentParams{
			ResourceID:         res.ID,
			EnvironmentID:      a.env.ID,
			RequestedByAuditID: requested,
			CommitSha:          sourceCommitSHA(a.commit),
			CommitDirty:        a.commit.GetDirty(),
			Trigger:            a.trigger(),
		},
		resolved: a.resolved[res.Slug],
		targets:  targets,
		render:   render.payload,
	}
	if state.Job != nil {
		version.job, err = a.jobVersion(res, config, state, regions, build)
	} else {
		version.service, err = a.serviceVersion(config, state, regions, build)
	}
	if err != nil {
		return err
	}
	if version.job != nil {
		version.job.Volume = mount
	} else {
		version.service.Volume = mount
	}
	// An apply stores what it deploys; a region edit's rollout does not.
	if !a.scaling {
		version.run = version.runSettings()
	}
	deploymentID, err := createDeployment(ctx, qtx, &a.counts, version)
	if err != nil {
		return err
	}
	if bumpErr := bumpEnvironmentRevision(ctx, qtx, a.env.ID); bumpErr != nil {
		return bumpErr
	}
	eventErr := recordDeploymentCreated(ctx, qtx, requested, res, a.env.ID, deploymentID, regions, a.trigger())
	if eventErr != nil {
		return eventErr
	}
	a.started = append(a.started, &planv1.StartedDeployment{
		Service:      res.Slug,
		Regions:      regions,
		DeploymentId: deploymentID.String(),
	})
	return nil
}

// serviceVersion is the deployment snapshot of a service: the desired state with the
// environment's frozen defaults.
func (a *applier) serviceVersion(
	config genDb.ResourceEnvironment,
	state configplan.State,
	regions []string,
	build *deploymentv1.BuildSource,
) (*deploymentv1.ServiceDeploymentSpec, error) {
	service := deploymentSpecFor(state, regions, build)
	service.Platform = string(a.defaults.TargetPlatform)
	if err := freezeDeploymentDefaults(service, config, a.defaults); err != nil {
		return nil, err
	}
	if err := validateQuantities(service); err != nil {
		return nil, &invalidSpecError{err: err}
	}
	return service, nil
}

// trigger is what the deployments of this apply record as their cause.
func (a *applier) trigger() genDb.DeploymentTrigger {
	if a.scaling {
		return genDb.DeploymentTriggerScale
	}
	return genDb.DeploymentTriggerDeploy
}

// recordDeploymentCreated records the request for the deployment, as the audit record requested,
// and its deployment.created event.
func recordDeploymentCreated(
	ctx context.Context,
	qtx *genDb.Queries,
	requested uuid.UUID,
	res genDb.Resource,
	environmentID, deploymentID uuid.UUID,
	regions []string,
	trigger genDb.DeploymentTrigger,
) error {
	created := deploymentCreatedEvent(res, environmentID, deploymentID, regions, trigger)
	created.Data = withPushData(ctx, created.Data)
	if err := audit.Record(ctx, qtx, audit.Action{
		ID:            requested,
		Name:          audit.DeploymentRequested,
		EnvironmentID: created.EnvironmentID,
		WorkspaceID:   created.WorkspaceID,
		ResourceID:    created.ResourceID,
		Target:        audit.Target{Type: events.SubjectDeployment, ID: created.SubjectID},
		Data:          created.Data,
	}); err != nil {
		return err
	}
	return events.Observe(ctx, qtx, created)
}

// deploymentCreatedEvent is the deployment.created event, which names what triggered the deployment.
func deploymentCreatedEvent(
	res genDb.Resource,
	environmentID, deploymentID uuid.UUID,
	regions []string,
	trigger genDb.DeploymentTrigger,
) events.Observation {
	return events.Observation{
		Type:          events.DeploymentCreated,
		EnvironmentID: new(environmentID),
		WorkspaceID:   new(res.WorkspaceID),
		ResourceID:    new(res.ID),
		SubjectType:   events.SubjectDeployment,
		SubjectID:     new(deploymentID),
		Data: map[string]any{
			events.FieldResourceID:    res.ID.String(),
			events.FieldEnvironmentID: environmentID.String(),
			events.FieldRegions:       regions,
			events.FieldTrigger:       string(trigger),
		},
	}
}

// currentBuild is the image a deployment of the state runs. A region edit runs the one of its live version,
// with what the image config declares.
func (a *applier) currentBuild(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	state configplan.State,
) (*deploymentv1.BuildSource, error) {
	if state.Image != "" && !a.scaling {
		return stateImage(state), nil
	}
	source := a.builds[res.Slug]
	if source == nil {
		if deployments := a.live.deployments[res.ID]; len(deployments) > 0 {
			deploymentSpec, err := converter.StoredDeploymentSpec(deployments[0].Deployment, res.Type)
			if err != nil {
				return nil, fmt.Errorf("deployment %s spec: %w", deployments[0].ID, err)
			}
			source = deploymentBuild(deploymentSpec)
		} else {
			latest, built := a.live.builds[res.ID]
			if !built {
				return nil, fmt.Errorf("%w: %s", errNoBuildToDeploy, res.Slug)
			}
			source = &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: new(latest.ID.String())}
		}
	}
	if state.Image != "" {
		return source, nil
	}
	return pinDockerfileBuild(ctx, qtx, res.ID, source, a.defaults.TargetPlatform)
}

// deployBuilds deploys each service with a build the operations did not deploy, then stores the
// run settings of the services the apply leaves undeployed.
func (a *applier) deployBuilds(ctx context.Context, qtx *genDb.Queries, operations []configplan.Operation) error {
	for _, service := range slices.Sorted(maps.Keys(a.builds)) {
		if a.deployed[service] {
			continue
		}
		res := a.live.resources[service]
		desired := a.desired[service]
		regions := slices.Sorted(maps.Keys(desired.Regions))
		deployCtx, span := startServiceSpan(ctx, service)
		deployErr := a.deploy(deployCtx, qtx, res, desired, regions)
		tracespan.End(span, deployErr)
		if deployErr != nil {
			return deployErr
		}
	}
	if err := a.storeUndeployedRuns(ctx, qtx, operations); err != nil {
		return err
	}
	for _, op := range operations {
		if !declaresRun(op) {
			continue
		}
		if err := checkVolumeSettings(
			ctx, qtx, a.live.resources[op.Service].ID, a.env.ID, a.defaults,
		); err != nil {
			return err
		}
	}
	return nil
}

func deploymentSpecJSON(spec proto.Message) ([]byte, error) {
	specJSON, err := protojson.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("marshal deployment spec: %w", err)
	}
	return specJSON, nil
}

// resourceSpecJSON is the environment configuration of a service or job as stored.
func resourceSpecJSON(state configplan.State) ([]byte, error) {
	var spec proto.Message = serviceSpecFor(state)
	if state.Job != nil {
		spec = jobSpecFor(state)
	}
	specJSON, err := protojson.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("marshal resource spec: %w", err)
	}
	return specJSON, nil
}

func serviceSpecFor(state configplan.State) *resourcev1.ServiceSpec {
	routing := &resourcev1.RoutingConfig{Port: state.Port}
	if state.Routing != nil {
		routing.PathPrefix = state.Routing.PathPrefix
		routing.IdleTimeout = state.Routing.IdleTimeout
	}
	regions := make(map[string]*resourcev1.RegionTarget, len(state.Regions))
	for name, region := range state.Regions {
		regions[name] = &resourcev1.RegionTarget{
			Enabled:     true,
			Cpu:         region.CPU,
			Memory:      region.Memory,
			MinReplicas: region.MinReplicas,
			MaxReplicas: region.MaxReplicas,
			Scalers:     scalersFor(region.Autoscaling),
		}
	}
	return &resourcev1.ServiceSpec{
		Observability: state.Observability.Proto(),
		Routing:       routing,
		HealthCheck:   healthCheckFor(state.Health),
		Regions:       regions,
	}
}

func deploymentSpecFor(
	state configplan.State,
	regions []string,
	build *deploymentv1.BuildSource,
) *deploymentv1.ServiceDeploymentSpec {
	targets := make(map[string]*deploymentv1.RegionDeploymentTarget, len(regions))
	for _, region := range regions {
		target := state.Regions[region]
		targets[region] = &deploymentv1.RegionDeploymentTarget{
			Cpu:         &target.CPU,
			Memory:      &target.Memory,
			MinReplicas: &target.MinReplicas,
			MaxReplicas: &target.MaxReplicas,
			Scalers:     scalersFor(target.Autoscaling),
		}
	}
	return &deploymentv1.ServiceDeploymentSpec{
		Observability: state.Observability.Proto(),
		Build:         build,
		Command:       state.Command,
		Args:          state.Args,
		HealthCheck:   healthCheckFor(state.Health),
		Regions:       targets,
		Env:           state.Env,
		Port:          state.Port,
		Routing:       deploymentRoutingFor(state.Routing),
	}
}

func deploymentRoutingFor(routing *configplan.Routing) *deploymentv1.ServiceRouting {
	if routing == nil {
		return &deploymentv1.ServiceRouting{}
	}
	return &deploymentv1.ServiceRouting{PathPrefix: routing.PathPrefix, IdleTimeout: routing.IdleTimeout}
}

func healthCheckFor(health *configplan.Health) *deploymentv1.HealthCheckConfig {
	if health == nil {
		return nil
	}
	return &deploymentv1.HealthCheckConfig{
		Path:                health.Path,
		InitialDelaySeconds: health.StartupGracePeriod,
		IntervalSeconds:     health.Interval,
		TimeoutSeconds:      health.Timeout,
		FailureThreshold:    health.FailThreshold,
	}
}

func scalersFor(autoscaling *configplan.Autoscaling) *deploymentv1.Scalers {
	if autoscaling == nil {
		return nil
	}
	return &deploymentv1.Scalers{
		Enabled:   true,
		CpuTarget: &autoscaling.CPUTarget,
	}
}

func deployPolicy(
	resourceID, environmentID uuid.UUID,
	deploy *locofile.Deploy,
) genDb.SetResourceEnvironmentDeployPolicyParams {
	params := genDb.SetResourceEnvironmentDeployPolicyParams{ResourceID: resourceID, EnvironmentID: environmentID}
	if deploy != nil {
		if deploy.Restart != "" {
			params.RestartPolicy = &deploy.Restart
		}
		params.MaxRestarts = deploy.MaxRestarts
		params.DeployTimeoutSeconds = deploy.Timeout
	}
	return params
}

// setDeployPolicy changes only the selected environment's next-deployment policy.
func setDeployPolicy(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
	deploy *locofile.Deploy,
) error {
	params := deployPolicy(resourceID, environmentID, deploy)
	rows, err := qtx.SetResourceEnvironmentDeployPolicy(ctx, params)
	if err != nil {
		return fmt.Errorf("set resource environment deploy policy: %w", err)
	}
	if rows != 1 {
		return errResourceEnvironmentNotFound
	}
	return nil
}

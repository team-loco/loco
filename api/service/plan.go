package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/purge"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/gen/go/loco/plan/v1/planv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/observabilityconfig"
	"github.com/team-loco/loco/internal/tracespan"
)

const (
	planParseSpan         = "plan.parse"
	planMergeSpan         = "plan.merge"
	planLoadLiveSpan      = "plan.load_live"
	planResolveImagesSpan = "plan.resolve_images"
	planComputeSpan       = "plan.compute"
)

// imageLookups is how many images one plan resolves at once.
const imageLookups = 16

const publicPlanOutOfTime = "the plan ran out of time resolving the file's images; " +
	"try again, or split the file into partials"

// PlanServer implements the PlanService: it diffs a loco.yaml file against an environment.
type PlanServer struct {
	planv1connect.UnimplementedPlanServiceHandler
	db           *pgxpool.Pool
	queries      genDb.Querier
	authz        *authz.Authorizer
	resolver     ImageResolver
	registryHost string
	defaults     servicedefaults.Defaults
	secrets      SecretConfig
	silentAfter  time.Duration
	counts       *configv1.CountLimits
	purges       *purge.Queue
	placer       *StoragePlacer
	// github is nil on a server without the GitHub App.
	github *githubapp.App
	builds buildRecorder
	// jobs queues the downloads of repository builds; nil on a server that does not build GitHub sources.
	jobs *river.Client[pgx.Tx]
}

// NewPlanServer creates a PlanServer; secrets supplies the per-placement size limit the plan
// checks each service's declared secrets against, github resolves the repositories services
// build from, builds starts their builds, and placer creates and changes the file's buckets.
func NewPlanServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	resolver ImageResolver,
	registryHost string,
	defaults servicedefaults.Defaults,
	secrets SecretConfig,
	clusterSilentAfter time.Duration,
	counts *configv1.CountLimits,
	purges *purge.Queue,
	github *githubapp.App,
	builds BuildConfig,
	jobs *river.Client[pgx.Tx],
	placer *StoragePlacer,
) *PlanServer {
	return &PlanServer{
		placer:       placer,
		github:       github,
		builds:       buildRecorder{config: builds, counts: counts},
		jobs:         jobs,
		purges:       purges,
		db:           db,
		queries:      queries,
		authz:        authz.New(queries),
		resolver:     resolver,
		registryHost: registryHost,
		defaults:     defaults,
		secrets:      secrets,
		silentAfter:  clusterSilentAfter,
		counts:       counts,
	}
}

// plannedFile is a loco.yaml file planned against one environment: the parsed file, the
// environment, the services the environment runs and the plan.
type plannedFile struct {
	file     *locofile.File
	env      genDb.Environment
	live     liveEnvironment
	clusters []appdomain.Cluster
	images   map[string]string
	sources  map[configplan.Source]configplan.SourceResult
	plan     configplan.Plan
}

// liveEnvironment is every service of the workspace as the environment runs it, with the rows
// the apply writes against.
type liveEnvironment struct {
	services       []configplan.Service
	resources      map[string]genDb.Resource
	configurations map[uuid.UUID]genDb.ResourceEnvironment
	domains        map[uuid.UUID][]genDb.ResourceDomain
	deployments    map[uuid.UUID][]liveDeployment
	builds         map[uuid.UUID]genDb.ListLatestSucceededBuildsForResourcesRow
	sources        map[uuid.UUID]genDb.GithubSource
	elsewhere      map[uuid.UUID]bool
	// volumes are the environment's volumes by slug.
	volumes map[string]genDb.ListEnvironmentVolumesRow
}

// Plan returns the operations an apply of the file would perform in the environment. It writes
// nothing and needs workspace read.
func (s *PlanServer) Plan(
	ctx context.Context,
	req *planv1.PlanRequest,
) (*planv1.PlanResponse, error) {
	planned, err := s.loadPlan(ctx, req.GetFile(), req.GetEnvironmentId(), actions.Plan, req.GetKeepSavedSources())
	if err != nil {
		return nil, err
	}
	return &planv1.PlanResponse{
		Revision:   planned.env.Revision,
		Operations: planOperationsToProto(planned.plan.Operations),
		Errors:     planErrorsToProto(planned.plan.Errors),
		Images:     planned.images,
	}, nil
}

func (s *PlanServer) loadPlan(
	ctx context.Context,
	rawFile []byte,
	rawEnvironmentID string,
	action actions.Action,
	keepSavedSources bool,
) (*plannedFile, error) {
	_, parseSpan := tracing.Start(ctx, planParseSpan)
	file, err := locofile.Parse(rawFile)
	parseSpan.End()
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}

	environmentID := uuid.MustParse(rawEnvironmentID)
	env, err := visibleEnvironment(ctx, s.queries, s.authz, environmentID, action)
	if err != nil {
		return nil, err
	}

	_, mergeSpan := tracing.Start(ctx, planMergeSpan)
	key := overrideKey(env)
	services, err := locofile.Resolve(file, key)
	var jobs map[string]locofile.Job
	if err == nil {
		jobs, err = locofile.ResolveJobs(file, key)
	}
	var buckets map[string]locofile.Bucket
	if err == nil {
		buckets, err = locofile.ResolveBuckets(file, key)
	}
	var volumes map[string]locofile.Volume
	if err == nil {
		volumes, err = locofile.ResolveVolumes(file, key)
	}
	var disabled map[string]configplan.Disabled
	if err == nil {
		disabled, err = disabledServices(file, key)
	}
	mergeSpan.End()
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}

	if err = s.checkServiceCount(file, len(volumes)); err != nil {
		return nil, err
	}

	environments, err := s.queries.ListWorkspaceEnvironments(ctx, genDb.ListWorkspaceEnvironmentsParams{
		WorkspaceID: env.WorkspaceID,
	})
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	clusters, err := eligibleClusters(ctx, s.queries, s.silentAfter, s.defaults.TargetPlatform)
	if err != nil {
		return nil, fmt.Errorf("list clusters: %w", err)
	}
	var kept map[string]bool
	if keepSavedSources {
		kept = withoutRepo(services, jobs)
	}
	live, err := s.liveEnvironment(ctx, env, kept)
	if err != nil {
		return nil, fmt.Errorf("load the environment's services: %w", err)
	}
	references, err := loadVariableReferences(ctx, s.queries, env.WorkspaceID, env.ID)
	if err != nil {
		return nil, err
	}

	environmentNames := []string{locofile.PreviewEnvironment}
	for _, environment := range environments {
		environmentNames = append(environmentNames, environment.Slug)
	}
	targets, err := volumeClusters(ctx, s.queries, clusters, len(volumes) > 0)
	if err != nil {
		return nil, err
	}
	var domainErrs []configplan.Error
	if isPreview(env) {
		if domainErrs, err = s.previewDomains(ctx, env, services); err != nil {
			return nil, err
		}
		preview, previewErr := s.queries.GetPreview(ctx, env.ID)
		if previewErr != nil {
			return nil, fmt.Errorf("get preview: %w", previewErr)
		}
		previewBranches(services, jobs, preview)
	}

	sources, err := s.resolveSources(ctx, env.WorkspaceID, services, jobs)
	if err != nil {
		return nil, err
	}
	images := s.resolveImages(ctx, fileImages(services, jobs))
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, connect.NewError(connect.CodeDeadlineExceeded, publicPlanOutOfTime).WithCause(ctx.Err())
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	_, computeSpan := tracing.Start(ctx, planComputeSpan)
	plan, err := configplan.Compute(configplan.Input{
		Partial:          file.Partial,
		Services:         services,
		Jobs:             jobs,
		Buckets:          buckets,
		Volumes:          volumes,
		Disabled:         disabled,
		FileEnvironments: locofile.EnvironmentNames(file),
		Environments:     environmentNames,
		Clusters:         targets,
		References:       references.environment,
		SecretSizes:      references.sizes,
		MaxSecretBytes:   int64(s.secrets.MaxPlacementBytes),
		Live:             live.services,
		Defaults:         s.defaults,
		Images:           images,
		Sources:          sources,
		Now:              time.Now(),
		VolumeRetention:  volumeRetention,
		Preview:          previewSlugOf(env),
	})
	tracespan.End(computeSpan, err)
	if err != nil {
		return nil, fmt.Errorf("compute plan: %w", err)
	}
	plan.Errors = append(plan.Errors, domainErrs...)
	plan.Errors = append(plan.Errors, nameErrors(plan.Operations, live.resources)...)
	plan.Errors = append(plan.Errors, deleteErrors(plan, disabled, references.targets)...)
	if err = warnOfFolders(ctx, s.queries, plan.Operations, live); err != nil {
		return nil, err
	}
	imageErrs, err := imageMountErrors(ctx, s.queries, plan.Operations)
	if err != nil {
		return nil, err
	}
	useErrs, err := volumeUseErrors(ctx, s.queries, plan.Operations, live, env.ID)
	if err != nil {
		return nil, err
	}
	plan.Errors = slices.Concat(plan.Errors, imageErrs, useErrs)
	if len(plan.Errors) == 0 {
		roomErrs, roomErr := roomErrors(
			ctx,
			s.queries,
			applyOrder(plan.Operations),
			clusters,
			live,
			env.ID,
			s.defaults.TargetPlatform,
		)
		if roomErr != nil {
			return nil, roomErr
		}
		plan.Errors = roomErrs
	}
	if len(plan.Errors) > 0 {
		plan.Operations = nil
		plan.Desired = nil
	}
	return &plannedFile{
		file:     file,
		env:      env,
		live:     live,
		clusters: targets,
		images:   pinnedImages(images),
		sources:  sources,
		plan:     plan,
	}, nil
}

// overrideKey is the key of the file's environment overrides env resolves: its slug, or
// locofile.PreviewEnvironment for every preview environment.
func overrideKey(env genDb.Environment) string {
	if isPreview(env) {
		return locofile.PreviewEnvironment
	}
	return env.Slug
}

// errDomainNotInBase refuses a preview's domain that its base environment does not hold, so a
// preview only takes hostnames derived from its workspace's own.
var errDomainNotInBase = errors.New("a preview takes only the domains its base environment holds")

// previewDomains moves each service's domains to the preview's hostname of the same label:
// storefront.example.com becomes storefront-pr-12.example.com in the preview pr-12. It drops
// and reports each domain the preview's base environment does not hold.
func (s *PlanServer) previewDomains(
	ctx context.Context,
	env genDb.Environment,
	services map[string]locofile.Service,
) ([]configplan.Error, error) {
	preview, err := s.queries.GetPreview(ctx, env.ID)
	if err != nil {
		return nil, fmt.Errorf("get preview: %w", err)
	}
	var wanted []string
	for _, service := range services {
		wanted = append(wanted, service.Domains...)
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	held, err := s.queries.ListEnvironmentDomainNames(ctx, genDb.ListEnvironmentDomainNamesParams{
		EnvironmentID: preview.BaseEnvironmentID, Domains: wanted,
	})
	if err != nil {
		return nil, fmt.Errorf("list the base environment's domains: %w", err)
	}
	var errs []configplan.Error
	for _, name := range slices.Sorted(maps.Keys(services)) {
		service := services[name]
		domains := make([]string, 0, len(service.Domains))
		for _, domain := range service.Domains {
			if !slices.Contains(held, domain) {
				errs = append(errs, configplan.Error{
					Service: name, Path: "domains", Err: fmt.Errorf("%w: %s", errDomainNotInBase, domain),
				})
				continue
			}
			domains = append(domains, locofile.PreviewDomain(domain, env.Slug))
		}
		service.Domains = domains
		services[name] = service
	}
	return errs, nil
}

// previewBranches builds each service and job of a pull request's preview that builds from the
// pull request's repository from the pull request's branch, and turns its push deploys off: the
// preview follows the pull request's events instead. A preview from the CLI has no repository and
// builds the branches the file names.
func previewBranches(
	services map[string]locofile.Service,
	jobs map[string]locofile.Job,
	preview genDb.PreviewEnvironment,
) {
	if preview.Repository == "" {
		return
	}
	fromPullRequest := func(repo string) bool {
		owner, name, err := githubapp.ParseRepository(repo)
		return err == nil && strings.EqualFold(owner+"/"+name, preview.Repository)
	}
	for name, service := range services {
		if fromPullRequest(service.Repo) {
			service.Branch, service.AutoDeploy = preview.GitRef, new(false)
			services[name] = service
		}
	}
	for name, job := range jobs {
		if fromPullRequest(job.Repo) {
			job.Branch, job.AutoDeploy = preview.GitRef, new(false)
			jobs[name] = job
		}
	}
}

// nameErrors reports each service the plan creates whose key is not a valid slug, or whose key,
// which also becomes its name, matches another resource's name in the workspace, ignoring case.
func nameErrors(operations []configplan.Operation, resources map[string]genDb.Resource) []configplan.Error {
	names := make(map[string]bool, len(resources))
	for _, res := range resources {
		names[strings.ToLower(res.Name)] = true
	}
	var errs []configplan.Error
	for _, op := range operations {
		if op.Kind != configplan.KindCreate {
			continue
		}
		switch {
		case !validResourceSlug(op.Service):
			errs = append(errs, configplan.Error{Service: op.Service, Path: "name", Err: errInvalidResourceSlug})
		case names[strings.ToLower(op.Service)]:
			errs = append(errs, configplan.Error{
				Service: op.Service, Path: "name", Err: ErrResourceNameNotUnique.Detail("%s", op.Service),
			})
		}
	}
	return errs
}

// deleteErrors reports each service the plan deletes that the stored variables of a resource outside
// the file refer to. The file holds the variables of a service it declares, one it turns off
// included, and the plan resolves those of each service it turns on.
func deleteErrors(
	plan configplan.Plan,
	disabled map[string]configplan.Disabled,
	targets []environmentTarget,
) []configplan.Error {
	planned := map[string]bool{}
	for name := range plan.Desired {
		planned[name] = true
	}
	for name := range disabled {
		planned[name] = true
	}
	var deleted []string
	for _, op := range plan.Operations {
		if op.Kind == configplan.KindDelete {
			planned[op.Service] = true
			deleted = append(deleted, op.Service)
		}
	}
	users := resourceUsers(slices.DeleteFunc(slices.Clone(targets), func(target environmentTarget) bool {
		return planned[target.slug]
	}))
	var errs []configplan.Error
	for _, name := range deleted {
		var slugs []string
		for _, user := range users[name] {
			slugs = append(slugs, user.GetResourceSlug())
		}
		if err := resourceInUse(slugs); err != nil {
			errs = append(errs, configplan.Error{Service: name, Err: err})
		}
	}
	return errs
}

// disabledServices are the services and jobs the file turns off in env.
func disabledServices(file *locofile.File, env string) (map[string]configplan.Disabled, error) {
	disabled := map[string]configplan.Disabled{}
	for _, name := range locofile.Disabled(file, env) {
		mount, err := locofile.DisabledVolume(file, name, env)
		if err != nil {
			return nil, err
		}
		resourceType := resourcev1.ResourceType_RESOURCE_TYPE_SERVICE
		if _, isJob := file.Jobs[name]; isJob {
			resourceType = resourcev1.ResourceType_RESOURCE_TYPE_JOB
		}
		disabled[name] = configplan.Disabled{Type: resourceType, Mount: mount}
	}
	return disabled, nil
}

// fileImages returns, sorted and once each, the public images the services and jobs run.
func fileImages(services map[string]locofile.Service, jobs map[string]locofile.Job) []string {
	images := make([]string, 0, len(services)+len(jobs))
	for _, service := range services {
		images = append(images, service.Image)
	}
	for _, job := range jobs {
		images = append(images, job.Image)
	}
	slices.Sort(images)
	return slices.DeleteFunc(slices.Compact(images), func(image string) bool { return image == "" })
}

func pinnedImages(images map[string]configplan.ImageResult) map[string]string {
	pinned := make(map[string]string, len(images))
	for reference, result := range images {
		if result.Err != nil {
			continue
		}
		pinned[reference] = result.Pinned
	}
	return pinned
}

// checkServiceCount refuses a file with more entries than the limit, before any
// image lookup. volumes counts the ones its services and jobs define too.
func (s *PlanServer) checkServiceCount(file *locofile.File, volumes int) error {
	limit, err := limits.ServicesPerFile.Get(limits.Install(s.counts))
	if err != nil {
		return err
	}
	declared := len(file.Services) + len(file.Jobs) + len(file.Buckets) + volumes
	if declared <= int(limit) {
		return nil
	}
	return limits.ErrLimitReached.Detail(
		"the file declares %d services, jobs, buckets and volumes and the limit is %d; "+
			"split it into partials or ask a Loco administrator to raise %s",
		declared, limit, limits.ServicesPerFile.Env,
	)
}

// resolveImages pins each distinct image, up to imageLookups at once.
func (s *PlanServer) resolveImages(
	ctx context.Context,
	distinct []string,
) map[string]configplan.ImageResult {
	ctx, span := tracing.Start(ctx, planResolveImagesSpan)
	defer span.End()
	images := make(map[string]configplan.ImageResult, len(distinct))
	var mu sync.Mutex
	var lookups sync.WaitGroup
	slots := make(chan struct{}, imageLookups)
	for _, image := range distinct {
		slots <- struct{}{}
		lookups.Go(func() {
			defer func() { <-slots }()
			result := s.resolveImage(ctx, image)
			mu.Lock()
			images[image] = result
			mu.Unlock()
		})
	}
	lookups.Wait()
	return images
}

func (s *PlanServer) resolveImage(ctx context.Context, image string) configplan.ImageResult {
	src := &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: image}
	pinned, _, err := pinPublicImage(ctx, s.resolver, s.registryHost, src)
	if err != nil {
		if public, ok := errors.AsType[*connect.Error](err); ok {
			err = errors.New(public.Message())
		}
		return configplan.ImageResult{Err: err}
	}
	return configplan.ImageResult{Pinned: pinned.GetImage(), Volumes: pinned.GetVolumes().GetPaths()}
}

// liveEnvironment loads what the environment runs; kept names the services whose saved source the plan leaves out.
func (s *PlanServer) liveEnvironment(
	ctx context.Context,
	env genDb.Environment,
	kept map[string]bool,
) (_ liveEnvironment, err error) {
	ctx, span := tracing.Start(ctx, planLoadLiveSpan)
	defer func() { tracespan.End(span, err) }()
	resources, err := s.queries.ListWorkspacePlannedResources(ctx, env.WorkspaceID)
	if err != nil {
		return liveEnvironment{}, fmt.Errorf("list resources: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(resources))
	for _, res := range resources {
		ids = append(ids, res.ID)
	}

	domains, err := s.queries.ListEnvironmentResourceDomains(ctx, genDb.ListEnvironmentResourceDomainsParams{
		ResourceIds:   ids,
		EnvironmentID: env.ID,
	})
	if err != nil {
		return liveEnvironment{}, fmt.Errorf("list domains: %w", err)
	}
	rows, err := s.queries.ListLiveDeploymentsForEnvironment(ctx, env.ID)
	if err != nil {
		return liveEnvironment{}, fmt.Errorf("list deployments: %w", err)
	}
	deployments := make([]genDb.ListLiveDeploymentsForResourceRow, 0, len(rows))
	for _, row := range rows {
		deployments = append(deployments, genDb.ListLiveDeploymentsForResourceRow(row))
	}
	latestBuilds, err := s.queries.ListLatestSucceededBuildsForResources(
		ctx, genDb.ListLatestSucceededBuildsForResourcesParams{ResourceIds: ids, EnvironmentID: new(env.ID)},
	)
	if err != nil {
		return liveEnvironment{}, fmt.Errorf("list latest builds: %w", err)
	}
	configurations, err := s.queries.ListResourceEnvironmentsWithRun(ctx, ids)
	if err != nil {
		return liveEnvironment{}, fmt.Errorf("list resource environments: %w", err)
	}
	sources, err := s.queries.ListEnvironmentGitHubSources(ctx, genDb.ListEnvironmentGitHubSourcesParams{
		ResourceIds: ids, EnvironmentID: env.ID,
	})
	if err != nil {
		return liveEnvironment{}, fmt.Errorf("list GitHub sources: %w", err)
	}

	volumes, err := s.queries.ListEnvironmentVolumes(ctx, genDb.ListEnvironmentVolumesParams{
		EnvironmentID: env.ID, SilentAfterSeconds: s.silentAfter.Seconds(),
	})
	if err != nil {
		return liveEnvironment{}, fmt.Errorf("list volumes: %w", err)
	}
	if err = setVolumeRooms(ctx, s.queries, volumes); err != nil {
		return liveEnvironment{}, err
	}

	live := liveEnvironment{
		volumes:        make(map[string]genDb.ListEnvironmentVolumesRow, len(volumes)),
		services:       make([]configplan.Service, 0, len(resources)),
		resources:      make(map[string]genDb.Resource, len(resources)),
		domains:        map[uuid.UUID][]genDb.ResourceDomain{},
		deployments:    map[uuid.UUID][]liveDeployment{},
		builds:         map[uuid.UUID]genDb.ListLatestSucceededBuildsForResourcesRow{},
		sources:        make(map[uuid.UUID]genDb.GithubSource, len(sources)),
		elsewhere:      make(map[uuid.UUID]bool),
		configurations: make(map[uuid.UUID]genDb.ResourceEnvironment),
	}
	for _, config := range configurations {
		if config.EnvironmentID == env.ID {
			live.configurations[config.ResourceID] = config
		} else {
			live.elsewhere[config.ResourceID] = true
		}
	}
	volumeSlugs := make(map[string]string, len(volumes))
	for _, volume := range volumes {
		live.volumes[volume.Slug] = volume
		volumeSlugs[volume.ID.String()] = volume.Slug
	}
	for _, domain := range domains {
		live.domains[domain.ResourceID] = append(live.domains[domain.ResourceID], domain)
	}
	for _, deployment := range liveDeployments(deployments) {
		live.deployments[deployment.ResourceID] = append(live.deployments[deployment.ResourceID], deployment)
	}
	for _, build := range latestBuilds {
		live.builds[build.ResourceID] = build
	}
	for _, source := range sources {
		live.sources[source.ResourceID] = source
	}

	for _, res := range resources {
		latest, built := live.builds[res.ID]
		state, stateErr := liveState(
			ctx,
			s.queries,
			s.defaults,
			res,
			live.configurations[res.ID],
			live.domains[res.ID],
			live.deployments[res.ID],
			volumeSlugs,
		)
		if stateErr != nil {
			return liveEnvironment{}, fmt.Errorf("resource %s: %w", res.Slug, stateErr)
		}
		running, runningErr := runningStates(ctx, s.queries, res, state, live.deployments[res.ID], volumeSlugs)
		if runningErr != nil {
			return liveEnvironment{}, fmt.Errorf("resource %s: %w", res.Slug, runningErr)
		}
		// A source service's state always has a context, so an empty one means no deployment named its build.
		sourceUnknown := state.Image == "" && state.Context == ""
		if built && sourceUnknown {
			state.Dockerfile = derefString(latest.DockerfilePath)
			state.Context = latest.Context
		}
		// A saved repository is a source service's configured source; a source saved since its last build needs one.
		source, saved := live.sources[res.ID]
		if configured := saved && state.Image == "" && !kept[res.Slug]; configured {
			state.Repository = source.Repository
			state.Branch = source.Branch
			state.AutoDeploy = source.AutoDeploy
			state.Context = source.Folder
			state.Dockerfile = derefString(source.DockerfilePath)
			built = built && builtFrom(latest, source)
		}
		resourceType, typeErr := resourceTypeProto(string(res.Type))
		if typeErr != nil {
			return liveEnvironment{}, typeErr
		}
		disk := live.disk(res.Slug)
		// The settings are read before the volumes, so a volume removed in between is gone.
		if disk == nil {
			state.Volume = nil
		}
		live.resources[res.Slug] = res
		live.services = append(live.services, configplan.Service{
			Name:           res.Slug,
			Type:           resourceType,
			Partial:        derefString(res.Partial),
			Built:          built,
			RunningRegions: deploymentRegions(live.deployments[res.ID]),
			Elsewhere:      live.elsewhere[res.ID],
			State:          state,
			RunningStates:  running,
			Disk:           disk,
		})
	}
	return live, nil
}

// builtFrom reports whether a build is of the saved source, or an upload made in its place.
func builtFrom(build genDb.ListLatestSucceededBuildsForResourcesRow, source genDb.GithubSource) bool {
	if build.SourceType != buildSourceTypeGitHub {
		return true
	}
	sameBranch := derefString(build.GitRepository) == source.Repository && derefString(build.GitBranch) == source.Branch
	sameDockerfile := source.DockerfilePath == nil || derefString(build.DockerfilePath) == *source.DockerfilePath
	sameFolder := build.Context == source.Folder && sameDockerfile
	return sameBranch && sameFolder
}

// disk is where the environment holds the volume of that slug, nil when it holds none.
func (e liveEnvironment) disk(slug string) *configplan.Disk {
	volume, held := e.volumes[slug]
	if !held {
		return nil
	}
	return &configplan.Disk{
		Deleting:         volume.VolumeDeleteAfter != nil,
		Storage:          volume.ClusterVolumes,
		SizeGiB:          volume.VolumeSizeGib,
		LargestFreeBytes: volume.VolumeLargestFreeBytes,
	}
}

func deploymentRegions(deployments []liveDeployment) []string {
	regions := make([]string, 0, len(deployments))
	for _, deployment := range deployments {
		regions = append(regions, deployment.Region)
	}
	slices.Sort(regions)
	return slices.Compact(regions)
}

// liveState is a resource as the environment holds it; volumes holds the slug of each volume by its ID.
func liveState(
	ctx context.Context,
	queries genDb.Querier,
	defaults servicedefaults.Defaults,
	res genDb.Resource,
	config genDb.ResourceEnvironment,
	domains []genDb.ResourceDomain,
	deployments []liveDeployment,
	volumes map[string]string,
) (configplan.State, error) {
	if config.ResourceID == uuid.Nil {
		return configplan.State{}, nil
	}
	resourceSpec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return configplan.State{}, fmt.Errorf("resource spec: %w", err)
	}
	if job := resourceSpec.GetJob(); job != nil {
		return liveJobState(ctx, queries, res, config, job, deployments, volumes)
	}
	if bucket := resourceSpec.GetBucket(); bucket != nil {
		return liveBucketState(bucket), nil
	}
	if volume := resourceSpec.GetVolume(); volume != nil {
		size := configplan.Volume{Region: volume.GetRegion(), SizeGiB: volume.GetSizeGib()}
		return configplan.State{Volume: &size}, nil
	}
	spec := resourceSpec.GetService()

	state := configplan.State{
		Observability: observabilityconfig.Resolve(spec.GetObservability(), nil),
		Health:        liveHealth(spec.GetHealthCheck()),
		Regions:       make(map[string]configplan.Region, len(spec.GetRegions())),
	}
	if routing := spec.GetRouting(); routing != nil {
		state.Port = routing.Port
	}
	if config.RestartPolicy != nil || config.MaxRestarts != nil || config.DeployTimeoutSeconds != nil {
		state.Deploy = &locofile.Deploy{MaxRestarts: config.MaxRestarts, Timeout: config.DeployTimeoutSeconds}
		if config.RestartPolicy != nil {
			state.Deploy.Restart = *config.RestartPolicy
		}
	}
	if routing := spec.GetRouting(); routing.GetPort() != 0 {
		pathPrefix, idleTimeout := defaults.Routing(routing.GetPathPrefix(), routing.GetIdleTimeout())
		state.Routing = &configplan.Routing{PathPrefix: pathPrefix, IdleTimeout: idleTimeout}
	}
	for _, domain := range domains {
		state.Domains = append(state.Domains, domain.Domain)
	}
	if err = setStoredRunState(ctx, queries, &state, config, volumes); err != nil {
		return configplan.State{}, err
	}
	for region, target := range spec.GetRegions() {
		if !target.GetEnabled() {
			continue
		}
		state.Regions[region] = configplan.Region{
			CPU:         target.GetCpu(),
			Memory:      target.GetMemory(),
			MinReplicas: target.GetMinReplicas(),
			MaxReplicas: target.GetMaxReplicas(),
			Autoscaling: liveAutoscaling(target.GetScalers()),
		}
	}

	seenRegions := map[string]bool{}
	for index, deployment := range deployments {
		if seenRegions[deployment.Region] {
			continue
		}
		seenRegions[deployment.Region] = true
		deploymentSpec, specErr := converter.StoredDeploymentSpec(deployment.Deployment, res.Type)
		if specErr != nil {
			return configplan.State{}, fmt.Errorf("deployment %s spec: %w", deployment.ID, specErr)
		}
		service := deploymentSpec.GetService()
		target := spec.GetRegions()[deployment.Region]
		if !target.GetEnabled() {
			target = nil
		}
		resources := defaults.Fill(target, service.GetRegions()[deployment.Region])
		state.Regions[deployment.Region] = configplan.Region{
			CPU:         resources.CPU,
			Memory:      resources.Memory,
			MinReplicas: resources.MinReplicas,
			MaxReplicas: resources.MaxReplicas,
			Autoscaling: liveAutoscaling(resources.Scalers),
		}
		if index > 0 {
			continue
		}
		state.Observability = observabilityconfig.Resolve(spec.GetObservability(), service.GetObservability())
		state.Port = service.Port
		state.Routing = nil
		if service.Port != nil {
			path, timeout := defaults.Routing(
				service.GetRouting().GetPathPrefix(),
				service.GetRouting().GetIdleTimeout(),
			)
			state.Routing = &configplan.Routing{PathPrefix: path, IdleTimeout: timeout}
		}
		state.Health = liveHealth(service.GetHealthCheck())
	}
	if len(deployments) > 0 {
		maps.DeleteFunc(state.Regions, func(region string, _ configplan.Region) bool {
			return !seenRegions[region]
		})
	}
	return state, nil
}

// runningStates is state with the run settings of each live deployment, one per deployment whose
// settings differ from the stored ones state holds.
func runningStates(
	ctx context.Context,
	queries genDb.Querier,
	res genDb.Resource,
	state configplan.State,
	deployments []liveDeployment,
	volumes map[string]string,
) ([]configplan.State, error) {
	if res.Type == genDb.ResourceTypeBucket || res.Type == genDb.ResourceTypeVolume {
		return nil, nil
	}
	var states []configplan.State
	seen := map[uuid.UUID]bool{}
	for _, deployment := range deployments {
		if seen[deployment.ID] {
			continue
		}
		seen[deployment.ID] = true
		snapshot, err := converter.StoredDeploymentSpec(deployment.Deployment, res.Type)
		if err != nil {
			return nil, fmt.Errorf("deployment %s spec: %w", deployment.ID, err)
		}
		var running proto.Message = snapshot.GetService()
		if job := snapshot.GetJob(); job != nil {
			running = job
		}
		runs := state
		if err = setRunState(ctx, queries, &runs, snapshotRun(running), volumes); err != nil {
			return nil, err
		}
		if len(configplan.Diff(&state, &runs)) > 0 {
			states = append(states, runs)
		}
	}
	return states, nil
}

// setStoredRunState sets the state's image or build source, variables, command, args and volume from the
// run settings stored in config.
func setStoredRunState(
	ctx context.Context,
	queries genDb.Querier,
	state *configplan.State,
	config genDb.ResourceEnvironment,
	volumes map[string]string,
) error {
	run, err := decodeRun(config.Run)
	if err != nil {
		return err
	}
	return setRunState(ctx, queries, state, run, volumes)
}

// setRunState sets the state's image or build source, variables, command, args and volume from run
// settings.
func setRunState(
	ctx context.Context,
	queries genDb.Querier,
	state *configplan.State,
	run *resourcev1.RunSettings,
	volumes map[string]string,
) error {
	state.Mount = mountState(run.GetVolume(), volumes)
	state.Command, state.Args, state.Env = run.GetCommand(), run.GetArgs(), maps.Clone(run.GetEnv())
	// The run's build replaces the source the state held, an image or a build alike.
	state.Image, state.Dockerfile, state.Context = "", "", ""
	if err := setLiveSource(ctx, queries, state, run.GetBuild()); err != nil {
		return fmt.Errorf("stored build: %w", err)
	}
	return nil
}

// setLiveSource sets the state's image, or the Dockerfile and context of the build it runs.
func setLiveSource(
	ctx context.Context,
	queries genDb.Querier,
	state *configplan.State,
	build *deploymentv1.BuildSource,
) error {
	switch build.GetType() {
	case buildSourceTypeImage:
		state.Image = build.GetImage()
	case buildSourceTypeDockerfile:
		deployed, err := deployedBuild(ctx, queries, build)
		if err != nil {
			return err
		}
		state.Dockerfile = derefString(deployed.DockerfilePath)
		state.Context = deployed.Context
	}
	return nil
}

func deployedBuild(ctx context.Context, queries genDb.Querier, build *deploymentv1.BuildSource) (genDb.Build, error) {
	buildID, err := uuid.Parse(build.GetBuildId())
	if err != nil {
		return genDb.Build{}, fmt.Errorf("parse build id %q: %w", build.GetBuildId(), err)
	}
	deployed, err := queries.GetBuildByID(ctx, buildID)
	if err != nil {
		return genDb.Build{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	return deployed, nil
}

func liveHealth(health *deploymentv1.HealthCheckConfig) *configplan.Health {
	if health == nil {
		return nil
	}
	return &configplan.Health{
		Path:               health.GetPath(),
		Interval:           health.GetIntervalSeconds(),
		Timeout:            health.GetTimeoutSeconds(),
		FailThreshold:      health.GetFailureThreshold(),
		StartupGracePeriod: health.GetInitialDelaySeconds(),
	}
}

func liveAutoscaling(scalers *deploymentv1.Scalers) *configplan.Autoscaling {
	if !scalers.GetEnabled() {
		return nil
	}
	return &configplan.Autoscaling{CPUTarget: scalers.GetCpuTarget()}
}

func planOperationsToProto(operations []configplan.Operation) []*planv1.PlanOperation {
	result := make([]*planv1.PlanOperation, 0, len(operations))
	for _, op := range operations {
		changes := make([]*planv1.FieldChange, 0, len(op.Changes))
		for _, change := range op.Changes {
			changes = append(changes, &planv1.FieldChange{
				Path:   change.Path,
				Before: change.Before,
				After:  change.After,
			})
		}
		result = append(result, &planv1.PlanOperation{
			Kind:        planKindToProto(op.Kind),
			Service:     op.Service,
			Changes:     changes,
			Destructive: op.Destructive,
			NeedsDeploy: op.NeedsDeploy,
			Type:        op.Type,
			Warnings:    op.Warnings,
		})
	}
	return result
}

func planKindToProto(kind configplan.Kind) planv1.PlanOperationKind {
	switch kind {
	case configplan.KindCreate:
		return planv1.PlanOperationKind_PLAN_OPERATION_KIND_CREATE
	case configplan.KindUpdate:
		return planv1.PlanOperationKind_PLAN_OPERATION_KIND_UPDATE
	case configplan.KindDelete:
		return planv1.PlanOperationKind_PLAN_OPERATION_KIND_DELETE
	case configplan.KindImport:
		return planv1.PlanOperationKind_PLAN_OPERATION_KIND_IMPORT
	default:
		panic(fmt.Errorf("%w: %d", errUnknownOperation, kind))
	}
}

func planErrorsToProto(planErrors []configplan.Error) []*planv1.PlanError {
	result := make([]*planv1.PlanError, 0, len(planErrors))
	for _, planErr := range planErrors {
		result = append(result, &planv1.PlanError{
			Service: planErr.Service,
			Path:    planErr.Path,
			Message: planErr.Err.Error(),
		})
	}
	return result
}

// withoutRepo names the services and jobs of the file that build without a repository or run an image.
func withoutRepo(services map[string]locofile.Service, jobs map[string]locofile.Job) map[string]bool {
	names := map[string]bool{}
	for name, service := range services {
		if service.Repo == "" {
			names[name] = true
		}
	}
	for name, job := range jobs {
		if job.Repo == "" {
			names[name] = true
		}
	}
	return names
}

package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/locofile"

	"github.com/team-loco/loco/internal/logquery"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/protobuf/types/known/timestamppb"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	"github.com/team-loco/loco/gen/go/loco/domain/v1/domainv1connect"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	"github.com/team-loco/loco/gen/go/loco/github/v1/githubv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/gen/go/loco/preview/v1/previewv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	"github.com/team-loco/loco/gen/go/loco/secret/v1/secretv1connect"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
	webhookv1connect "github.com/team-loco/loco/gen/go/loco/webhook/v1/webhookv1connect"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	fakeWorkspaceID     = "2"
	fakeEnvironmentID   = "00000000-0000-7000-8000-0000000000e1"
	fakeClusterID       = "00000000-0000-7000-8000-0000000000c1"
	fakeImageRepo       = "registry.loco.test/ws/app"
	fakeImageDigest     = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	fakeStartCommand    = "node server.js"
	fakeDeletedDigest   = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	fakeDockerfile      = "Dockerfile"
	fakeAppDomain       = "onloco.test"
	fakeDefaultRegion   = "us-ca-1"
	fakeSecondaryRegion = "us-va-1"
	fakeFullRegion      = "us-tx-1"
	uploadModeOK        = "ok"
	uploadModeDenied    = "forbidden"
	uploadModeReset     = "reset"
	outcomeSucceeded    = "succeeded"
	outcomeFailed       = "failed"
	outcomeRunning      = "running"
	uploadPathPrefix    = "/upload/"
	sourceTypeUpload    = "upload"
	sourceTypeImage     = "image"
)

// fakeVolumeEnvironment is the slug of the environment the fake refuses to delete for a volume.
const fakeVolumeEnvironment = "disks"

var (
	errFakeResourceNotFound    = errors.New("resource not found")
	errFakeEnvironmentNotFound = errors.New("environment not found")
	errFakeEnvironmentExists   = errors.New("environment already exists")
	errFakeEnvironmentHeld     = errors.New("it still holds volumes, including deleted ones that can be restored; " +
		"delete each of them for good first: pgdata in disks")
	errFakeEnvironmentInUse = errors.New("the environment cannot be deleted; " +
		"destroy its services, jobs and buckets with loco resource destroy first: 2 left")
)

type fakeUpload struct {
	body          []byte
	contentLength string
	contentType   string
}

type fakePlatform struct {
	baseURL           string
	resources         []*resourcev1.Resource
	environments      []*environmentv1.Environment
	audit             []*auditv1.AuditRecord
	builds            []*buildv1.Build
	polls             map[string]int
	outcome           string
	uploadMode        string
	sourceLimit       int64
	buildsUnavailable string
	// buildsSuperseded makes StartBuild answer that newerBuild superseded the build.
	buildsSuperseded bool
	uploads          map[string]fakeUpload
	logQueries       []*observabilityv1.QueryLogsRequest
	eventPageSizes   []int32
	buildPageSizes   []int32
	message          string
	plan             *planv1.PlanResponse
	planned          [][]byte
	applies          []*planv1.ApplyRequest
	// deployedBuilds are the builds the last apply deployed by service, uploaded or from a repository.
	deployedBuilds map[string]string
	revisionMoves  bool
	imagesMove     bool
	clusterHeld    bool
	noAppDomain    bool
	secrets        map[fakeSecretKey]fakeSecret
	revision       int64
	restarts       []*resourcev1.RestartResourceRequest
	scales         []*resourcev1.ScaleResourceRequest
	// deploymentOutcomes holds the last status WatchDeployment sends per deployment ID.
	deploymentOutcomes map[string]deploymentv1.DeploymentStatus
	// deploymentPlacements holds the final placements WatchDeployment sends per deployment ID.
	deploymentPlacements map[string][]*deploymentv1.DeploymentPlacement
	// deploymentCanceledBy holds who canceled a deployment per deployment ID.
	deploymentCanceledBy map[string]string
	// cancelRefused makes CancelDeployment fail as the API does for a deployment that already finished.
	cancelRefused bool
	// canceledDeployments lists the IDs CancelDeployment accepted.
	canceledDeployments []string
	// createdDeployments lists the requests CreateDeployment accepted.
	createdDeployments []*deploymentv1.CreateDeploymentRequest
	// retention holds the workspace's own days; a nil signal uses the limit.
	retention *workspacev1.RetentionDays
	// orgs are the organizations ListUserOrgs returns outside login.
	orgs        []*orgv1.Organization
	invitations []*orgv1.Invitation
	members     []*orgv1.OrgMember
	tokens      []*tokenv1.Token
	webhooks    fakeWebhooks
	workspaces  []*workspacev1.Workspace
	job         fakeJob
	bucket      fakeBucket
	volumeUsage []*resourcev1.VolumeUsage
	// volumeBackups is what ListVolumeBackups answers by resource ID.
	volumeBackups map[string]*resourcev1.ListVolumeBackupsResponse
	// listedDeployments are the deployments the deployment list and get commands read, in the
	// list summary's shape: the build identity in Build and no Spec.
	listedDeployments []*deploymentv1.Deployment
	events            fakeEvents
	github            fakeGitHub
	traces            fakeTraces
	// tailEnds ends each TailLogs stream after its line, so the CLI reconnects.
	tailEnds bool
}

func newFakePlatform() *fakePlatform {
	return &fakePlatform{
		volumeBackups: map[string]*resourcev1.ListVolumeBackupsResponse{},
		members: []*orgv1.OrgMember{
			{
				User:        &orgv1.User{Id: "1", Email: fakeUserEmail, Name: "Test User"},
				Scopes:      fakeAdminScopes,
				JoinedAt:    &timestamppb.Timestamp{Seconds: 1767268800},
				LastLoginAt: &timestamppb.Timestamp{Seconds: 1798761600},
			},
			{
				User:     &orgv1.User{Id: "2", Email: "dev@example.com", Name: "Dev Example"},
				Scopes:   fakeMemberScopes,
				JoinedAt: &timestamppb.Timestamp{Seconds: 1769947200},
			},
		},
		environments: []*environmentv1.Environment{{
			Id:          fakeEnvironmentID,
			WorkspaceId: fakeWorkspaceID,
			Slug:        fakeEnvironmentName,
		}},
		polls:                map[string]int{},
		outcome:              outcomeSucceeded,
		uploadMode:           uploadModeOK,
		sourceLimit:          200 << 20,
		uploads:              map[string]fakeUpload{},
		secrets:              map[fakeSecretKey]fakeSecret{},
		deploymentOutcomes:   map[string]deploymentv1.DeploymentStatus{},
		deploymentPlacements: map[string][]*deploymentv1.DeploymentPlacement{},
		deploymentCanceledBy: map[string]string{},
		retention:            &workspacev1.RetentionDays{},
		github: fakeGitHub{
			repos: map[string]*githubv1.Repository{}, sources: map[string]*githubv1.SetSourceRequest{},
		},
		workspaces: []*workspacev1.Workspace{
			{Id: fakeWorkspaceID, OrgId: fakeOrgID, OrgName: fakeOrgName, Name: fakeWorkspaceName},
		},
	}
}

func (f *fakeAPI) registerPlatform(mux *http.ServeMux) {
	server := connect.NewServer()
	eventv1connect.RegisterEventServiceHandler(server, &fakeEventService{api: f})
	resourcev1connect.RegisterResourceServiceHandler(server, &fakeResourceService{api: f})
	domainv1connect.RegisterDomainServiceHandler(server, &fakeDomainService{api: f})
	environmentv1connect.RegisterEnvironmentServiceHandler(server, &fakeEnvironmentService{api: f})
	previewv1connect.RegisterPreviewServiceHandler(server, &fakePreviewService{api: f})
	auditv1connect.RegisterAuditServiceHandler(server, &fakeAuditService{api: f})
	buildv1connect.RegisterBuildServiceHandler(server, &fakeBuildService{api: f})
	githubv1connect.RegisterGitHubServiceHandler(server, &fakeGitHubService{api: f})
	observabilityv1connect.RegisterObservabilityServiceHandler(server, &fakeProxyService{api: f})
	secretv1connect.RegisterSecretServiceHandler(server, &fakeSecretService{api: f})
	deploymentv1connect.RegisterDeploymentServiceHandler(server, &fakeDeploymentService{api: f})
	tokenv1connect.RegisterTokenServiceHandler(server, &fakeTokenService{api: f})
	webhookv1connect.RegisterWebhookServiceHandler(server, &fakeWebhookService{api: f})
	connecthttp.Mount(mux, server)

	mux.HandleFunc(uploadPathPrefix, f.handleUpload)
	mux.HandleFunc(fakeStorePath, f.handleStore)
	f.registerPlan(mux)
}

func (p *fakePlatform) addResource(name string) {
	for _, res := range p.resources {
		if res.GetSlug() == name {
			return
		}
	}
	id := fmt.Sprintf("00000000-0000-7000-8000-%012d", len(p.resources)+1)
	res := &resourcev1.Resource{Id: id, WorkspaceId: fakeWorkspaceID, Slug: name, Name: name}
	p.resources = append(p.resources, res)
}

// addDomain routes host to the service in the environment and reports whether both exist.
func (p *fakePlatform) addDomain(service, environment, host string) bool {
	resource := p.resourceBySlug(service)
	environmentID, ok := p.environmentID(environment)
	if resource == nil || !ok {
		return false
	}
	resource.Domains = append(resource.Domains, &domainv1.ResourceDomain{
		ResourceId: resource.GetId(), EnvironmentId: environmentID, Domain: host,
	})
	return true
}

func (p *fakePlatform) addEnvironment(name string) {
	id := fmt.Sprintf("00000000-0000-7000-8000-0000000e%04d", len(p.environments)+1)
	env := &environmentv1.Environment{Id: id, WorkspaceId: fakeWorkspaceID, Slug: name}
	p.environments = append(p.environments, env)
}

func (p *fakePlatform) environmentID(name string) (string, bool) {
	for _, env := range p.environments {
		if env.GetSlug() == name {
			return env.GetId(), true
		}
	}
	return "", false
}

func (p *fakePlatform) resourceID(name string) (string, bool) {
	resource := p.resourceBySlug(name)
	if resource == nil {
		return "", false
	}
	return resource.GetId(), true
}

func (p *fakePlatform) resourceBySlug(name string) *resourcev1.Resource {
	for _, resource := range p.resources {
		if resource.GetSlug() == name {
			return resource
		}
	}
	return nil
}

func (f *fakeAPI) findBuild(id string) *buildv1.Build {
	for _, b := range f.platform.builds {
		if b.GetId() == id {
			return b
		}
	}
	return nil
}

func (f *fakeAPI) handleUpload(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	mode := f.platform.uploadMode
	f.calls = append(f.calls, apiCall{method: "Upload"})
	f.mu.Unlock()

	switch mode {
	case uploadModeDenied:
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "<Error><Code>SignatureDoesNotMatch</Code></Error>")
		return
	case uploadModeReset:
		resetConnection(w)
		return
	default:
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, uploadPathPrefix)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.platform.uploads[id] = fakeUpload{
		body:          body,
		contentLength: r.Header.Get("Content-Length"),
		contentType:   r.Header.Get("Content-Type"),
	}
	w.WriteHeader(http.StatusOK)
}

func resetConnection(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cannot hijack", http.StatusInternalServerError)
		return
	}
	conn, _, err := hijacker.Hijack()
	if err != nil {
		return
	}
	if tcp, isTCP := conn.(*net.TCPConn); isTCP {
		if lingerErr := tcp.SetLinger(0); lingerErr != nil {
			return
		}
	}
	if closeErr := conn.Close(); closeErr != nil {
		return
	}
}

func (f *fakeAPI) uploadedEntries() ([]string, fakeUpload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.platform.builds) == 0 {
		return nil, fakeUpload{}, errors.New("no build was created")
	}
	latest := f.platform.builds[len(f.platform.builds)-1].GetId()
	upload, ok := f.platform.uploads[latest]
	if !ok {
		return nil, fakeUpload{}, fmt.Errorf("build %s has no upload", latest)
	}
	gz, err := gzip.NewReader(bytes.NewReader(upload.body))
	if err != nil {
		return nil, upload, err
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			return names, upload, nil
		}
		if nextErr != nil {
			return nil, upload, nextErr
		}
		names = append(names, hdr.Name)
	}
}

type fakeResourceService struct {
	resourcev1connect.UnimplementedResourceServiceHandler

	api *fakeAPI
}

func (s *fakeResourceService) GetResource(
	ctx context.Context,
	req *resourcev1.GetResourceRequest,
) (*resourcev1.GetResourceResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: resourcev1connect.ResourceServiceGetResourceProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, res := range f.platform.resources {
		byName := req.GetSlugKey().GetSlug() != "" && res.GetSlug() == req.GetSlugKey().GetSlug()
		byID := req.GetResourceId() != "" && res.GetId() == req.GetResourceId()
		if byName || byID {
			return &resourcev1.GetResourceResponse{Resource: res}, nil
		}
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
}

func (s *fakeResourceService) ListRegions(
	ctx context.Context,
	req *resourcev1.ListRegionsRequest,
) (*resourcev1.ListRegionsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: resourcev1connect.ResourceServiceListRegionsProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	knownEnvironment := slices.ContainsFunc(f.platform.environments, func(env *environmentv1.Environment) bool {
		return env.GetId() == req.GetEnvironmentId()
	})
	if !knownEnvironment {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeEnvironmentNotFound)
	}
	regions := []*resourcev1.RegionInfo{
		{Region: fakeSecondaryRegion},
		{
			Region: fakeDefaultRegion, Availability: resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE,
			Volumes: true, VolumeBackups: true,
		},
		{
			Region: fakeFullRegion, Availability: resourcev1.RegionAvailability_REGION_AVAILABILITY_FULL,
			Volumes: true,
		},
	}
	return &resourcev1.ListRegionsResponse{Regions: regions}, nil
}

func (s *fakeResourceService) TransferPartial(
	ctx context.Context,
	req *resourcev1.TransferPartialRequest,
) (*resourcev1.TransferPartialResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: resourcev1connect.ResourceServiceTransferPartialProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, res := range f.platform.resources {
		if res.GetId() == req.GetResourceId() {
			partial := req.GetPartial()
			res.Partial = &partial
			return &resourcev1.TransferPartialResponse{}, nil
		}
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
}

func (s *fakeResourceService) ScaleResource(
	ctx context.Context,
	req *resourcev1.ScaleResourceRequest,
) (*resourcev1.ScaleResourceResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: resourcev1connect.ResourceServiceScaleResourceProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	knownEnvironment := slices.ContainsFunc(f.platform.environments, func(env *environmentv1.Environment) bool {
		return env.GetId() == req.GetEnvironmentId()
	})
	if !knownEnvironment {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeEnvironmentNotFound)
	}
	f.platform.scales = append(f.platform.scales, req)
	return &resourcev1.ScaleResourceResponse{}, nil
}

func (s *fakeResourceService) RestartResource(
	ctx context.Context,
	req *resourcev1.RestartResourceRequest,
) (*resourcev1.RestartResourceResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: resourcev1connect.ResourceServiceRestartResourceProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.platform.restarts = append(f.platform.restarts, req)
	return &resourcev1.RestartResourceResponse{}, nil
}

type fakeDomainService struct {
	domainv1connect.UnimplementedDomainServiceHandler

	api *fakeAPI
}

func (s *fakeDomainService) ListAppDomains(
	ctx context.Context,
	_ *domainv1.ListAppDomainsRequest,
) (*domainv1.ListAppDomainsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	if _, _, err := s.api.authenticate(
		connect.Spec{Procedure: domainv1connect.DomainServiceListAppDomainsProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	resp := &domainv1.ListAppDomainsResponse{}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	if !s.api.platform.noAppDomain {
		appDomain := &domainv1.AppDomain{Domain: fakeAppDomain, Regions: []string{fakeDefaultRegion}}
		resp.AppDomains = []*domainv1.AppDomain{appDomain}
	}
	return resp, nil
}

func (s *fakeDomainService) CheckDomainAvailability(
	ctx context.Context,
	_ *domainv1.CheckDomainAvailabilityRequest,
) (*domainv1.CheckDomainAvailabilityResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	if _, _, err := s.api.authenticate(
		connect.Spec{Procedure: domainv1connect.DomainServiceCheckDomainAvailabilityProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	return &domainv1.CheckDomainAvailabilityResponse{IsAvailable: true}, nil
}

type fakeEnvironmentService struct {
	environmentv1connect.UnimplementedEnvironmentServiceHandler

	api *fakeAPI
}

func (s *fakeEnvironmentService) ListEnvironments(
	ctx context.Context,
	_ *environmentv1.ListEnvironmentsRequest,
) (*environmentv1.ListEnvironmentsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: environmentv1connect.EnvironmentServiceListEnvironmentsProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return &environmentv1.ListEnvironmentsResponse{Environments: f.platform.environments}, nil
}

func (s *fakeEnvironmentService) CreateEnvironment(
	ctx context.Context,
	req *environmentv1.CreateEnvironmentRequest,
) (*environmentv1.CreateEnvironmentResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: environmentv1connect.EnvironmentServiceCreateEnvironmentProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	slug := cmp.Or(req.GetSlug(), locofile.Slug(req.GetName()))
	if _, exists := f.platform.environmentID(slug); exists {
		return nil, rpcerr.New(connect.CodeAlreadyExists, errFakeEnvironmentExists)
	}
	f.platform.addEnvironment(slug)
	env := f.platform.environments[len(f.platform.environments)-1]
	env.Name = req.GetName()
	env.Description = req.Description
	return &environmentv1.CreateEnvironmentResponse{EnvironmentId: env.GetId()}, nil
}

func (s *fakeEnvironmentService) DeleteEnvironment(
	ctx context.Context,
	req *environmentv1.DeleteEnvironmentRequest,
) (*environmentv1.DeleteEnvironmentResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: environmentv1connect.EnvironmentServiceDeleteEnvironmentProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, env := range f.platform.environments {
		if env.GetId() != req.GetEnvironmentId() || env.GetDeployedResourceCount() == 0 {
			continue
		}
		refusal := errFakeEnvironmentInUse
		if env.GetSlug() == fakeVolumeEnvironment {
			refusal = errFakeEnvironmentHeld
		}
		return nil, rpcerr.New(connect.CodeFailedPrecondition, refusal)
	}
	before := len(f.platform.environments)
	f.platform.environments = slices.DeleteFunc(f.platform.environments, func(env *environmentv1.Environment) bool {
		return env.GetId() == req.GetEnvironmentId()
	})
	if len(f.platform.environments) == before {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeEnvironmentNotFound)
	}
	return &environmentv1.DeleteEnvironmentResponse{}, nil
}

type fakeBuildService struct {
	buildv1connect.UnimplementedBuildServiceHandler

	api *fakeAPI
}

func (s *fakeBuildService) CreateBuild(
	ctx context.Context,
	req *buildv1.CreateBuildRequest,
) (*buildv1.CreateBuildResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: buildv1connect.BuildServiceCreateBuildProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.platform.buildsUnavailable == "CreateBuild" {
		return nil, fakeBuildsUnavailable()
	}
	size := req.GetSourceSize()
	if size > f.platform.sourceLimit {
		tooLarge := fmt.Errorf("source is %d bytes, over the %d byte limit", size, f.platform.sourceLimit)
		return nil, rpcerr.New(connect.CodeInvalidArgument, tooLarge)
	}
	id := fmt.Sprintf("0199b6c4-5d1e-7f00-8000-%012d", len(f.platform.builds)+1)
	f.platform.builds = append(f.platform.builds, &buildv1.Build{
		Id:                  id,
		ResourceId:          req.GetResourceId(),
		OriginEnvironmentId: req.OriginEnvironmentId,
		Status:              buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD,
		SourceType:          sourceTypeUpload,
		SourceSize:          size,
		DockerfilePath:      req.DockerfilePath,
		Context:             req.GetContext(),
		ImageRepository:     fakeImageRepo,
		CreatedAt:           timestamppb.Now(),
		GitCommit:           req.GitCommit,
		GitBranch:           req.GitBranch,
		GitCommitMessage:    req.GitCommitMessage,
	})
	return &buildv1.CreateBuildResponse{
		BuildId:   id,
		UploadUrl: f.platform.baseURL + uploadPathPrefix + id,
	}, nil
}

func (s *fakeBuildService) StartBuild(
	ctx context.Context,
	req *buildv1.StartBuildRequest,
) (*buildv1.StartBuildResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: buildv1connect.BuildServiceStartBuildProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.platform.buildsUnavailable == "StartBuild" {
		return nil, fakeBuildsUnavailable()
	}
	build := f.findBuild(req.GetBuildId())
	if build == nil {
		return nil, connect.NewError(connect.CodeNotFound, "build not found")
	}
	if _, ok := f.platform.uploads[build.GetId()]; !ok {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "source not uploaded")
	}
	if f.platform.buildsSuperseded {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "superseded by build "+newerBuild)
	}
	build.Status = buildv1.BuildStatus_BUILD_STATUS_QUEUED
	return &buildv1.StartBuildResponse{Build: build}, nil
}

// newerBuild supersedes the builds of a fake with supersede-builds.
const newerBuild = "0199b6c4-5d1e-7f00-8000-0000000000b9"

func fakeBuildsUnavailable() *connect.Error {
	reason := errors.New("no cluster in this install accepts builds")
	connectErr := rpcerr.New(connect.CodeFailedPrecondition, reason)
	detail, err := connectproto.NewErrorDetail(&buildv1.BuildsUnavailable{})
	if err != nil {
		panic(err)
	}
	connectErr = connectErr.WithDetail(detail)
	return connectErr
}

func (f *fakeAPI) advance(build *buildv1.Build) {
	f.platform.polls[build.GetId()]++
	if f.platform.polls[build.GetId()] == 1 {
		cluster := fakeClusterID
		build.ClusterId = &cluster
		build.StartedAt = timestamppb.Now()
		build.Status = buildv1.BuildStatus_BUILD_STATUS_RUNNING
		return
	}
	switch f.platform.outcome {
	case outcomeSucceeded:
		digest := fakeImageDigest
		build.ImageDigest = &digest
		build.Status = buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED
		if build.DockerfilePath == nil {
			build.StartCommand = new(fakeStartCommand)
		}
		build.FinishedAt = timestamppb.Now()
	case outcomeFailed:
		build.Status = buildv1.BuildStatus_BUILD_STATUS_FAILED
		build.Message = fakeBuildFailure
		build.FinishedAt = timestamppb.Now()
	default:
	}
}

func (s *fakeBuildService) GetBuild(
	ctx context.Context,
	req *buildv1.GetBuildRequest,
) (*buildv1.GetBuildResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: buildv1connect.BuildServiceGetBuildProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	build := f.findBuild(req.GetBuildId())
	if build == nil {
		return nil, connect.NewError(connect.CodeNotFound, "build not found")
	}
	if build.GetStatus() == buildv1.BuildStatus_BUILD_STATUS_QUEUED ||
		build.GetStatus() == buildv1.BuildStatus_BUILD_STATUS_RUNNING {
		f.advance(build)
	}
	return &buildv1.GetBuildResponse{Build: build}, nil
}

func (s *fakeBuildService) ListBuilds(
	ctx context.Context,
	req *buildv1.ListBuildsRequest,
) (*buildv1.ListBuildsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: buildv1connect.BuildServiceListBuildsProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.platform.buildPageSizes = append(f.platform.buildPageSizes, req.GetPageSize())
	var builds []*buildv1.Build
	for _, b := range slices.Backward(f.platform.builds) {
		if b.GetResourceId() == req.GetResourceId() {
			builds = append(builds, b)
		}
	}
	const apiBuildPageSize = 2
	offset := 0
	if token := req.GetPageToken(); token != "" {
		var err error
		if offset, err = strconv.Atoi(token); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "bad page token")
		}
	}
	end := min(offset+apiBuildPageSize, len(builds))
	next := ""
	if end < len(builds) {
		next = strconv.Itoa(end)
	}
	return &buildv1.ListBuildsResponse{Builds: builds[offset:end], NextPageToken: next}, nil
}

func (s *fakeBuildService) CancelBuild(
	ctx context.Context,
	req *buildv1.CancelBuildRequest,
) (*buildv1.CancelBuildResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: buildv1connect.BuildServiceCancelBuildProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	build := f.findBuild(req.GetBuildId())
	if build == nil {
		return nil, connect.NewError(connect.CodeNotFound, "build not found")
	}
	build.Status = buildv1.BuildStatus_BUILD_STATUS_CANCELED
	build.Message = "canceled by a user"
	build.FinishedAt = timestamppb.Now()
	return &buildv1.CancelBuildResponse{Build: build}, nil
}

type fakeProxyService struct {
	observabilityv1connect.UnimplementedObservabilityServiceHandler

	api *fakeAPI
}

// fakeLogEntries answers a build's build query with build output and any other query with the lines
// of each resource the scope names, or of every resource for an empty scope, that contain every
// free-text term of the query.
func fakeLogEntries(query string, resourceIDs []string) ([]*observabilityv1.LogEntry, error) {
	expr, err := logquery.Parse(query)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	var terms []logquery.Expr
	switch expr := expr.(type) {
	case logquery.And:
		terms = expr.Terms
	case nil:
	default:
		terms = []logquery.Expr{expr}
	}
	base := time.Date(2026, 10, 7, 6, 0, 0, 0, time.UTC)
	var entries []*observabilityv1.LogEntry
	add := func(resourceID, body string) {
		ts := base.Add(time.Duration(len(entries)) * time.Second)
		entry := &observabilityv1.LogEntry{Timestamp: timestamppb.New(ts), ResourceId: resourceID, Body: body}
		entries = append(entries, entry)
	}
	var texts []string
	for _, term := range terms {
		switch term := term.(type) {
		case logquery.Field:
			if term.Key == "build" {
				add("", "#1 [internal] load build definition from Dockerfile")
				add("", "#5 DONE "+term.Value)
				return entries, nil
			}
		case logquery.Text:
			texts = append(texts, term.Value)
		}
	}
	for _, id := range resourceIDs {
		for _, line := range []string{"listening on :8080", "GET /healthz 200"} {
			if !slices.ContainsFunc(texts, func(text string) bool { return !strings.Contains(line, text) }) {
				add(id, line)
			}
		}
	}
	return entries, nil
}

// scopeResourceIDs returns the resources a request's scope names, or every resource for an empty scope.
func (p *fakePlatform) scopeResourceIDs(scope *observabilityv1.Scope) []string {
	if len(scope.GetResourceIds()) > 0 {
		return scope.GetResourceIds()
	}
	ids := make([]string, 0, len(p.resources))
	for _, res := range p.resources {
		ids = append(ids, res.GetId())
	}
	return ids
}

func (s *fakeProxyService) QueryLogs(
	ctx context.Context,
	req *observabilityv1.QueryLogsRequest,
) (*observabilityv1.QueryLogsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: observabilityv1connect.ObservabilityServiceQueryLogsProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.platform.logQueries = append(f.platform.logQueries, req)
	ids := f.platform.scopeResourceIDs(req.GetScope())
	f.mu.Unlock()
	entries, err := fakeLogEntries(req.GetParams().GetQuery(), ids)
	if err != nil {
		return nil, err
	}
	if req.GetParams().GetOrder() == observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST {
		slices.Reverse(entries)
	}
	return &observabilityv1.QueryLogsResponse{Entries: entries}, nil
}

func (s *fakeProxyService) TailLogs(
	ctx context.Context,
	req *observabilityv1.TailLogsRequest,
	stream observabilityv1connect.ObservabilityServiceTailLogsServerStream,
) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	if _, _, err := s.api.authenticate(
		connect.Spec{Procedure: observabilityv1connect.ObservabilityServiceTailLogsProcedure},
		info.RequestHeader(),
	); err != nil {
		return err
	}
	s.api.mu.Lock()
	ids := s.api.platform.scopeResourceIDs(req.GetScope())
	ends := s.api.platform.tailEnds
	s.api.mu.Unlock()
	entry := &observabilityv1.LogEntry{Timestamp: timestamppb.Now(), Body: "tailed line"}
	if len(ids) > 0 {
		entry.ResourceId = ids[0]
	}
	resp := &observabilityv1.TailLogsResponse{Entries: []*observabilityv1.LogEntry{entry}}
	if err := stream.Send(resp); err != nil || ends {
		return err
	}
	<-ctx.Done()
	return nil
}

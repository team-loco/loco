package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/gen/go/loco/plan/v1/planv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	fakePlanRevision = 7
	fakeMovedSuffix  = "-moved"
)

var (
	errFakeUnknownEnvironment = errors.New("fakeapi: unknown environment")
	errFakeApplyRefused       = errors.New("fakeapi: apply refused")
	errFakeBuildNotSucceeded  = errors.New("fakeapi: the build has not succeeded")
	errFakeProvisionMixed     = errors.New("fakeapi: an apply provisions services or deploys builds, not both")
	errFakeNotProvisionable   = errors.New("fakeapi: the plan does not create the service")
	errFakeNoRepository       = errors.New("fakeapi: the file does not build the service from a repository")
	errFakeClusterHeld        = errors.New(
		"each environment needs its own cluster, and this cluster already runs the service for another environment",
	)
)

type fakePlanService struct {
	planv1connect.UnimplementedPlanServiceHandler

	api *fakeAPI
}

func (f *fakeAPI) registerPlan(mux *http.ServeMux) {
	server := connect.NewServer()
	planv1connect.RegisterPlanServiceHandler(server, &fakePlanService{api: f})
	connecthttp.Mount(mux, server)
}

func (p *fakePlatform) setPlan(data string) error {
	plan := &planv1.PlanResponse{}
	if err := protojson.Unmarshal([]byte(data), plan); err != nil {
		return err
	}
	p.plan = plan
	return nil
}

func (p *fakePlatform) currentPlan() *planv1.PlanResponse {
	if p.plan == nil {
		return &planv1.PlanResponse{Revision: fakePlanRevision}
	}
	plan, ok := proto.Clone(p.plan).(*planv1.PlanResponse)
	if !ok {
		panic("fakeapi: plan clone is not a PlanResponse")
	}
	return plan
}

func (s *fakePlanService) Plan(
	ctx context.Context,
	req *planv1.PlanRequest,
) (*planv1.PlanResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: planv1connect.PlanServicePlanProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	if !f.plannable(req.GetEnvironmentId()) {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeUnknownEnvironment)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.platform.planned = append(f.platform.planned, req.GetFile())
	if _, err := f.platform.fileSources(req.GetFile()); err != nil {
		return nil, err
	}
	return f.platform.currentPlan(), nil
}

func (s *fakePlanService) Apply(
	ctx context.Context,
	req *planv1.ApplyRequest,
) (*planv1.ApplyResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: planv1connect.PlanServiceApplyProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	if !f.plannable(req.GetEnvironmentId()) {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeUnknownEnvironment)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	plan := f.platform.currentPlan()
	if len(plan.GetErrors()) > 0 {
		return nil, fakeApplyRefused(&planv1.ApplyRefusal{Errors: plan.GetErrors()})
	}
	revision := plan.GetRevision() + int64(len(f.platform.applies))
	if f.platform.revisionMoves {
		revision++
	}
	if req.GetRevision() != revision {
		return nil, fakeApplyRefused(&planv1.ApplyRefusal{Revision: revision})
	}
	images := f.platform.currentImages(plan)
	if !maps.Equal(req.GetImages(), images) {
		return nil, fakeApplyRefused(&planv1.ApplyRefusal{Images: images})
	}
	sources, err := f.platform.fileSources(req.GetFile())
	if err != nil {
		return nil, err
	}
	if req.GetKeepSavedSources() {
		maps.DeleteFunc(sources, func(_ string, source *githubv1.SetSourceRequest) bool { return source == nil })
	}
	if len(req.GetProvision()) > 0 {
		return f.provision(req, plan, revision, sources)
	}
	if f.platform.clusterHeld {
		return nil, rpcerr.New(connect.CodeFailedPrecondition, errFakeClusterHeld)
	}
	builds, err := f.checkBuilds(req, sources)
	if err != nil {
		return nil, err
	}
	var unconfirmed []*planv1.PlanOperation
	var deployments []*planv1.StartedDeployment
	deployed := map[string]bool{}
	for _, op := range plan.GetOperations() {
		isImport := op.GetKind() == planv1.PlanOperationKind_PLAN_OPERATION_KIND_IMPORT
		if (op.GetDestructive() && !req.GetConfirmDestructive()) || (isImport && !req.GetConfirmImport()) {
			unconfirmed = append(unconfirmed, op)
			continue
		}
		if op.GetKind() == planv1.PlanOperationKind_PLAN_OPERATION_KIND_DELETE {
			continue
		}
		if op.GetKind() == planv1.PlanOperationKind_PLAN_OPERATION_KIND_CREATE {
			f.platform.addResource(op.GetService())
		}
		repositoryBuild := slices.Contains(req.GetRepositoryBuilds(), op.GetService())
		if repositoryBuild || (op.GetNeedsDeploy() && builds[op.GetService()] == "") {
			continue
		}
		deployed[op.GetService()] = true
		deployments = append(deployments, fakeStartedDeployment(op.GetService()))
	}
	if len(unconfirmed) > 0 {
		return nil, fakeApplyRefused(&planv1.ApplyRefusal{Unconfirmed: unconfirmed})
	}
	f.platform.saveSources(sources, slices.Collect(maps.Keys(sources)))
	started := f.platform.startRepositoryBuilds(req.GetRepositoryBuilds(), builds)
	for _, service := range slices.Sorted(maps.Keys(builds)) {
		if !deployed[service] {
			deployments = append(deployments, fakeStartedDeployment(service))
		}
	}
	f.platform.deployedBuilds = builds
	f.platform.applies = append(f.platform.applies, req)
	return &planv1.ApplyResponse{
		Revision:    revision + 1,
		Operations:  plan.GetOperations(),
		Deployments: deployments,
		Builds:      started,
	}, nil
}

// checkBuilds refuses a repository build of a service without repo and an uploaded build that
// cannot deploy, and returns the uploaded builds by service.
func (f *fakeAPI) checkBuilds(
	req *planv1.ApplyRequest, sources map[string]*githubv1.SetSourceRequest,
) (map[string]string, error) {
	for _, service := range req.GetRepositoryBuilds() {
		if sources[service] == nil {
			return nil, rpcerr.New(connect.CodeInvalidArgument, errFakeNoRepository)
		}
	}
	builds := map[string]string{}
	for service, buildID := range req.GetBuilds() {
		build := f.findBuild(buildID)
		if build == nil ||
			build.GetStatus() == buildv1.BuildStatus_BUILD_STATUS_FAILED ||
			build.GetStatus() == buildv1.BuildStatus_BUILD_STATUS_CANCELED {
			return nil, rpcerr.New(connect.CodeFailedPrecondition, errFakeBuildNotSucceeded)
		}
		builds[service] = buildID
	}
	return builds, nil
}

// startRepositoryBuilds builds each named service from its saved source and adds the build to builds.
func (p *fakePlatform) startRepositoryBuilds(services []string, builds map[string]string) []*planv1.StartedBuild {
	started := make([]*planv1.StartedBuild, 0, len(services))
	for _, service := range slices.Sorted(slices.Values(services)) {
		build := p.repositoryBuild(service)
		builds[service] = build.GetId()
		started = append(started, &planv1.StartedBuild{
			Service: service, BuildId: build.GetId(), Repository: build.GetGitRepository(),
			Branch: build.GetGitBranch(), Commit: build.GetGitCommit(), Folder: build.GetContext(),
		})
	}
	return started
}

func (p *fakePlatform) currentImages(plan *planv1.PlanResponse) map[string]string {
	images := maps.Clone(plan.GetImages())
	if !p.imagesMove {
		return images
	}
	for reference, pinned := range images {
		images[reference] = pinned + fakeMovedSuffix
	}
	return images
}

func (f *fakeAPI) provision(
	req *planv1.ApplyRequest,
	plan *planv1.PlanResponse,
	revision int64,
	sources map[string]*githubv1.SetSourceRequest,
) (*planv1.ApplyResponse, error) {
	if len(req.GetBuilds()) > 0 || len(req.GetRepositoryBuilds()) > 0 {
		return nil, rpcerr.New(connect.CodeInvalidArgument, errFakeProvisionMixed)
	}
	var operations []*planv1.PlanOperation
	for _, service := range req.GetProvision() {
		index := slices.IndexFunc(plan.GetOperations(), func(op *planv1.PlanOperation) bool {
			return op.GetService() == service && op.GetKind() == planv1.PlanOperationKind_PLAN_OPERATION_KIND_CREATE
		})
		if index < 0 {
			refused := &planv1.PlanError{Service: service, Message: errFakeNotProvisionable.Error()}
			return nil, fakeApplyRefused(&planv1.ApplyRefusal{Errors: []*planv1.PlanError{refused}})
		}
		operations = append(operations, plan.GetOperations()[index])
		f.platform.addResource(service)
	}
	f.platform.saveSources(sources, req.GetProvision())
	f.platform.applies = append(f.platform.applies, req)
	return &planv1.ApplyResponse{Revision: revision + 1, Operations: operations}, nil
}

func fakeStartedDeployment(service string) *planv1.StartedDeployment {
	return &planv1.StartedDeployment{
		Service:      service,
		Regions:      []string{fakeDefaultRegion},
		DeploymentId: "dep-" + service,
	}
}

func fakeApplyRefused(refusal *planv1.ApplyRefusal) error {
	refused := rpcerr.New(connect.CodeFailedPrecondition, errFakeApplyRefused)
	detail, err := connectproto.NewErrorDetail(refusal)
	if err != nil {
		panic(err)
	}
	refused = refused.WithDetail(detail)
	return refused
}

// plannable reports whether the fake plans and applies to the environment: the default one, or a
// preview CreatePreview made.
func (f *fakeAPI) plannable(environmentID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, env := range f.platform.environments {
		if env.GetId() == environmentID && env.GetKind() == environmentv1.EnvironmentKind_ENVIRONMENT_KIND_PREVIEW {
			return true
		}
	}
	return environmentID == fakeEnvironmentID
}

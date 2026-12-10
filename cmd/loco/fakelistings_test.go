package main

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	"github.com/team-loco/loco/internal/rpcerr"
)

// fakeListPageSize makes list RPCs return several pages.
const fakeListPageSize = 2

// listDeployments filters by resource, environment, workspace and statuses, newest first, and pages
// by fakeListPageSize or the request's page size.
func listDeployments(
	deployments []*deploymentv1.Deployment, req *deploymentv1.ListDeploymentsRequest,
) (*deploymentv1.ListDeploymentsResponse, error) {
	byResource := req.GetResourceId() != "" && req.GetWorkspaceId() == ""
	byWorkspace := req.GetResourceId() == "" && req.GetWorkspaceId() != "" && req.GetEnvironmentId() != ""
	if !byResource && !byWorkspace {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"provide resource_id or workspace_id with environment_id",
		)
	}
	var matches []*deploymentv1.Deployment
	for _, d := range deployments {
		if req.GetResourceId() != "" && d.GetResourceId() != req.GetResourceId() {
			continue
		}
		if req.GetEnvironmentId() != "" && d.GetEnvironmentId() != req.GetEnvironmentId() {
			continue
		}
		if len(req.GetStatuses()) > 0 && !slices.Contains(req.GetStatuses(), d.GetStatus()) {
			continue
		}
		matches = append(matches, d)
	}
	slices.SortStableFunc(matches, func(a, b *deploymentv1.Deployment) int {
		return b.GetCreatedAt().AsTime().Compare(a.GetCreatedAt().AsTime())
	})
	start := fakePageStart(req.GetPageToken())
	size := fakeListPageSize
	if req.GetPageSize() > 0 {
		size = int(req.GetPageSize())
	}
	end := min(start+size, len(matches))
	resp := &deploymentv1.ListDeploymentsResponse{Deployments: matches[start:end]}
	if end < len(matches) {
		resp.NextPageToken = strconv.Itoa(end)
	}
	return resp, nil
}

func (s *fakeDeploymentService) GetDeployment(
	ctx context.Context,
	req *deploymentv1.GetDeploymentRequest,
) (*deploymentv1.GetDeploymentResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: deploymentv1connect.DeploymentServiceGetDeploymentProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.platform.listedDeployments {
		if d.GetId() == req.GetDeploymentId() {
			return &deploymentv1.GetDeploymentResponse{Deployment: fakeFullDeployment(d)}, nil
		}
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
}

func (s *fakeResourceService) ListWorkspaceResources(
	ctx context.Context,
	req *resourcev1.ListWorkspaceResourcesRequest,
) (*resourcev1.ListWorkspaceResourcesResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: resourcev1connect.ResourceServiceListWorkspaceResourcesProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var matches []*resourcev1.Resource
	for _, res := range f.platform.resources {
		if !strings.Contains(res.GetSlug(), req.GetQuery()) {
			continue
		}
		if req.GetType() != resourcev1.ResourceType_RESOURCE_TYPE_UNSPECIFIED && res.GetType() != req.GetType() {
			continue
		}
		if req.GetStatus() != resourcev1.ResourceStatus_RESOURCE_STATUS_UNSPECIFIED &&
			!slices.ContainsFunc(res.GetEnvironmentStatuses(), func(s *resourcev1.EnvironmentStatus) bool {
				return s.GetEnvironmentId() == req.GetEnvironmentId() && s.GetStatus() == req.GetStatus()
			}) {
			continue
		}
		matches = append(matches, res)
	}
	start := fakePageStart(req.GetPageToken())
	end := min(start+fakeListPageSize, len(matches))
	resp := &resourcev1.ListWorkspaceResourcesResponse{Resources: matches[start:end]}
	if end < len(matches) {
		resp.NextPageToken = strconv.Itoa(end)
	}
	return resp, nil
}

// cmdFakeListings handles the fakeapi commands that seed list output and reports whether it did.
//
//	fakeapi listed-resource <name> <type> <status> <region> [@<environment>]
//	fakeapi listed-deployment <id> <resource> <status> <created> <image> [<requested-by>] [@<environment>]
//
// The environment defaults to the workspace's first.
func cmdFakeListings(ts *testscript.TestScript, api *fakeAPI, neg bool, allArgs []string) bool {
	args := allArgs
	switch args[0] {
	case "listed-resource":
		var environmentID string
		args, environmentID = fakeEnvironmentArg(ts, api, args)
		requireArgs(ts, neg, args, 5, "fakeapi listed-resource <name> <type> <status> <region> [@<environment>]")
		resourceType, typeOK := resourcev1.ResourceType_value["RESOURCE_TYPE_"+strings.ToUpper(args[2])]
		status, statusOK := resourcev1.ResourceStatus_value["RESOURCE_STATUS_"+strings.ToUpper(args[3])]
		if !typeOK || !statusOK {
			ts.Fatalf("fakeapi: unknown resource type %q or status %q", args[2], args[3])
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		api.platform.addResource(args[1])
		res := api.platform.resourceBySlug(args[1])
		res.Type = resourcev1.ResourceType(resourceType)
		res.EnvironmentStatuses = append(
			slices.DeleteFunc(res.GetEnvironmentStatuses(), func(s *resourcev1.EnvironmentStatus) bool {
				return s.GetEnvironmentId() == environmentID
			}),
			&resourcev1.EnvironmentStatus{
				EnvironmentId: environmentID,
				Status:        resourcev1.ResourceStatus(status),
				StatusSince:   timestamppb.New(time.Date(2026, 10, 7, 6, 0, 0, 0, time.UTC)),
				Regions:       []*resourcev1.RegionStatus{{Region: args[4]}},
			},
		)
	case "listed-deployment":
		var environmentID string
		args, environmentID = fakeEnvironmentArg(ts, api, args)
		if neg || len(args) < 6 || len(args) > 7 {
			ts.Fatalf("usage: fakeapi listed-deployment <id> <resource> <status> <created> <image> " +
				"[<requested-by>] [@<environment>]")
		}
		status, ok := deploymentv1.DeploymentStatus_value["DEPLOYMENT_STATUS_"+strings.ToUpper(args[3])]
		if !ok {
			ts.Fatalf("fakeapi: unknown deployment status %q", args[3])
		}
		created, err := time.Parse(time.RFC3339, args[4])
		if err != nil {
			ts.Fatalf("fakeapi: %v", err)
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		api.platform.addResource(args[2])
		d := &deploymentv1.Deployment{
			Id:            args[1],
			ResourceId:    api.platform.resourceBySlug(args[2]).GetId(),
			ResourceName:  args[2],
			EnvironmentId: environmentID,
			Status:        deploymentv1.DeploymentStatus(status),
			CreatedAt:     timestamppb.New(created),
			Build:         &deploymentv1.BuildSource{Type: "image", Image: args[5]},
			Placements: []*deploymentv1.DeploymentPlacement{
				{
					Region:          fakeDefaultRegion,
					DesiredReplicas: 1,
					Status:          deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING,
				},
			},
		}
		if len(args) == 7 {
			d.RequestedBy = &auditv1.PrincipalSnapshot{Type: "user", Name: args[6]}
		} else {
			d.Trigger = deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_PUSH
		}
		api.platform.listedDeployments = append(api.platform.listedDeployments, d)
	default:
		return false
	}
	return true
}

// fakePageStart is the index a page token names; an empty token starts at 0.
func fakePageStart(token string) int {
	start, err := strconv.Atoi(token)
	if err != nil {
		return 0
	}
	return start
}

// fakeEnvironmentArg removes a trailing @<environment> argument and returns the environment's ID.
func fakeEnvironmentArg(ts *testscript.TestScript, api *fakeAPI, args []string) ([]string, string) {
	last := args[len(args)-1]
	if !strings.HasPrefix(last, "@") {
		return args, fakeEnvironmentID
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	id, ok := api.platform.environmentID(strings.TrimPrefix(last, "@"))
	if !ok {
		ts.Fatalf("fakeapi: unknown environment %q", last)
	}
	return args[:len(args)-1], id
}

// fakeFullDeployment is a listed deployment as GetDeployment returns it: the build identity sits in
// the spec and Build is unset.
func fakeFullDeployment(listed *deploymentv1.Deployment) *deploymentv1.Deployment {
	full := proto.CloneOf(listed)
	full.Spec = &deploymentv1.DeploymentSpec{
		Spec: &deploymentv1.DeploymentSpec_Service{
			Service: &deploymentv1.ServiceDeploymentSpec{Build: listed.GetBuild()},
		},
	}
	full.Build = nil
	return full
}

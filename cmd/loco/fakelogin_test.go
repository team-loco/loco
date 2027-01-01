package main

import (
	"context"
	"net/http"

	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/rogpeppe/go-internal/testscript"
	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/gen/go/loco/workspace/v1/workspacev1connect"
)

const (
	fakeDeviceCode      = "fake-device-code"
	fakeUserCode        = "ABCD-EFGH"
	fakeVerificationURI = "https://loco.test/device"
	fakeOrgID           = "1"
	fakeOrgName         = "acme"
	fakeWorkspaceName   = "production"
	fakeEnvironmentName = "production"

	deviceLoginApproved = "approved"
	deviceLoginExpired  = "expired"
	// deviceLoginRecovers answers two polls with Unavailable, then approves.
	deviceLoginRecovers = "recovers"

	fakeApprovedExpiresIn = 60
	fakeExpiredExpiresIn  = 1
	fakeExpiredInterval   = 1
	fakeTokenExpiresIn    = 3600
)

func cmdFakeLogin(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	switch args[0] {
	case "identity-provider":
		requireArgs(ts, neg, args, 1, "fakeapi identity-provider")
		api.mu.Lock()
		api.identityProvider = true
		api.mu.Unlock()
	case "device-login":
		requireArgs(ts, neg, args, 2, "fakeapi device-login <approved|expired|recovers>")
		api.mu.Lock()
		api.deviceLogin = args[1]
		api.mu.Unlock()
	default:
		return false
	}
	return true
}

func (f *fakeAPI) registerLogin(mux *http.ServeMux) {
	server := connect.NewServer()
	orgv1connect.RegisterOrgServiceHandler(server, &fakeOrgService{api: f})
	workspacev1connect.RegisterWorkspaceServiceHandler(server, &fakeWorkspaceService{api: f})
	connecthttp.Mount(mux, server)
}

func (o *fakeAuthService) StartDeviceLogin(
	_ context.Context,
	_ *authv1.StartDeviceLoginRequest,
) (*authv1.StartDeviceLoginResponse, error) {
	f := o.api
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(connect.Spec{Procedure: authv1connect.AuthServiceStartDeviceLoginProcedure}, ""); err != nil {
		return nil, err
	}
	resp := &authv1.StartDeviceLoginResponse{
		DeviceCode:              fakeDeviceCode,
		UserCode:                fakeUserCode,
		VerificationUri:         fakeVerificationURI,
		VerificationUriComplete: fakeVerificationURI + "?code=" + fakeUserCode,
		ExpiresIn:               fakeApprovedExpiresIn,
	}
	if f.deviceLogin == deviceLoginExpired {
		resp.ExpiresIn = fakeExpiredExpiresIn
		resp.Interval = fakeExpiredInterval
	}
	return resp, nil
}

func (o *fakeAuthService) PollDeviceLogin(
	_ context.Context,
	req *authv1.PollDeviceLoginRequest,
) (*authv1.PollDeviceLoginResponse, error) {
	f := o.api
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(connect.Spec{Procedure: authv1connect.AuthServicePollDeviceLoginProcedure}, ""); err != nil {
		return nil, err
	}
	if f.deviceLogin == deviceLoginRecovers {
		if f.failedPolls < 2 {
			f.failedPolls++
			return nil, connect.NewError(connect.CodeUnavailable, "sign-in is temporarily unavailable")
		}
		f.deviceLogin = deviceLoginApproved
	}
	if req.GetDeviceCode() != fakeDeviceCode || f.deviceLogin != deviceLoginApproved {
		return &authv1.PollDeviceLoginResponse{}, nil
	}
	tokens := &authv1.CLITokens{
		AccessToken:  fakeAPIToken,
		RefreshToken: fakeAPIRefreshToken,
		ExpiresIn:    fakeTokenExpiresIn,
	}
	return &authv1.PollDeviceLoginResponse{Tokens: tokens}, nil
}

type fakeOrgService struct {
	orgv1connect.UnimplementedOrgServiceHandler

	api *fakeAPI
}

func (s *fakeOrgService) ListUserOrgs(
	ctx context.Context,
	req *orgv1.ListUserOrgsRequest,
) (*orgv1.ListUserOrgsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	if _, _, err := s.api.authenticate(
		connect.Spec{Procedure: orgv1connect.OrgServiceListUserOrgsProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	if req.GetPageSize() != 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "use the API page size")
	}
	if req.GetPageToken() == "" {
		return &orgv1.ListUserOrgsResponse{NextPageToken: "org-next"}, nil
	}
	if !req.GetCreateIfMissing() {
		s.api.mu.Lock()
		defer s.api.mu.Unlock()
		return &orgv1.ListUserOrgsResponse{Orgs: s.api.platform.orgs}, nil
	}
	org := &orgv1.Organization{Id: fakeOrgID, Name: fakeOrgName}
	return &orgv1.ListUserOrgsResponse{Orgs: []*orgv1.Organization{org}}, nil
}

type fakeWorkspaceService struct {
	workspacev1connect.UnimplementedWorkspaceServiceHandler

	api *fakeAPI
}

func (s *fakeWorkspaceService) GetWorkspace(
	ctx context.Context,
	req *workspacev1.GetWorkspaceRequest,
) (*workspacev1.GetWorkspaceResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	if _, _, err := s.api.authenticate(
		connect.Spec{Procedure: workspacev1connect.WorkspaceServiceGetWorkspaceProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	own, applied := s.api.platform.workspaceRetention()
	s.api.mu.Unlock()
	ws := &workspacev1.Workspace{
		Id: req.GetWorkspaceId(), OrgId: fakeOrgID, OrgName: fakeOrgName, Name: fakeWorkspaceName,
		Retention: own, EffectiveRetention: applied,
	}
	return &workspacev1.GetWorkspaceResponse{Workspace: ws}, nil
}

func (s *fakeWorkspaceService) ListOrgWorkspaces(
	ctx context.Context,
	req *workspacev1.ListOrgWorkspacesRequest,
) (*workspacev1.ListOrgWorkspacesResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	if _, _, err := s.api.authenticate(
		connect.Spec{Procedure: workspacev1connect.WorkspaceServiceListOrgWorkspacesProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	if req.GetPageSize() != 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "use the API page size")
	}
	if req.GetPageToken() == "" {
		return &workspacev1.ListOrgWorkspacesResponse{NextPageToken: "workspace-next"}, nil
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	var workspaces []*workspacev1.Workspace
	for _, ws := range s.api.platform.workspaces {
		if ws.GetOrgId() == req.GetOrgId() {
			workspaces = append(workspaces, ws)
		}
	}
	return &workspacev1.ListOrgWorkspacesResponse{Workspaces: workspaces}, nil
}

package main

import (
	"context"
	"errors"
	"slices"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	fakeMemberScopes = []string{"member"}
	fakeAdminScopes  = []string{"member", "read", "write", "admin"}
)

var errFakeInvitationNotFound = errors.New("fakeapi: invitation not found")

const (
	fakeInvitationID     = "0198c2d4-1111-7000-8000-000000000001"
	fakeInvitationExpiry = 1798761600
	fakeCreatedToken     = "loco_created_token"
)

func (f *fakeAPI) authorize(ctx context.Context, procedure string) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	_, _, err := f.authenticate(connect.Spec{Procedure: procedure}, info.RequestHeader())
	return err
}

func (s *fakeOrgService) CreateOrg(
	ctx context.Context,
	req *orgv1.CreateOrgRequest,
) (*orgv1.CreateOrgResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceCreateOrgProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	org := &orgv1.Organization{Id: "new-" + req.GetName(), Name: req.GetName()}
	s.api.platform.orgs = append(s.api.platform.orgs, org)
	return &orgv1.CreateOrgResponse{OrgId: org.GetId(), Name: org.GetName()}, nil
}

func (s *fakeOrgService) UpdateOrg(
	ctx context.Context,
	req *orgv1.UpdateOrgRequest,
) (*orgv1.UpdateOrgResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceUpdateOrgProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	for _, org := range s.api.platform.orgs {
		if org.GetId() == req.GetOrgId() {
			org.Name = req.GetName()
		}
	}
	return &orgv1.UpdateOrgResponse{}, nil
}

func (s *fakeOrgService) DeleteOrg(
	ctx context.Context,
	req *orgv1.DeleteOrgRequest,
) (*orgv1.DeleteOrgResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceDeleteOrgProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.platform.orgs = slices.DeleteFunc(s.api.platform.orgs, func(org *orgv1.Organization) bool {
		return org.GetId() == req.GetOrgId()
	})
	return &orgv1.DeleteOrgResponse{}, nil
}

func (s *fakeOrgService) InviteOrgMember(
	ctx context.Context,
	req *orgv1.InviteOrgMemberRequest,
) (*orgv1.InviteOrgMemberResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceInviteOrgMemberProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	invitation := &orgv1.Invitation{
		Id:        fakeInvitationID,
		OrgId:     req.GetOrgId(),
		Email:     req.GetEmail(),
		InvitedBy: &orgv1.User{Email: fakeUserEmail},
		ExpiresAt: &timestamppb.Timestamp{Seconds: fakeInvitationExpiry},
		Link:      "https://loco.test/invitations/" + fakeInvitationID,
	}
	s.api.platform.invitations = append(s.api.platform.invitations, invitation)
	return &orgv1.InviteOrgMemberResponse{Invitation: invitation}, nil
}

func (s *fakeOrgService) ListInvitations(
	ctx context.Context,
	req *orgv1.ListInvitationsRequest,
) (*orgv1.ListInvitationsResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceListInvitationsProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	var invitations []*orgv1.Invitation
	for _, invitation := range s.api.platform.invitations {
		if invitation.GetOrgId() == req.GetOrgId() {
			invitations = append(invitations, invitation)
		}
	}
	return &orgv1.ListInvitationsResponse{Invitations: invitations}, nil
}

func (s *fakeOrgService) RevokeInvitation(
	ctx context.Context,
	req *orgv1.RevokeInvitationRequest,
) (*orgv1.RevokeInvitationResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceRevokeInvitationProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.platform.invitations = slices.DeleteFunc(s.api.platform.invitations, func(i *orgv1.Invitation) bool {
		return i.GetId() == req.GetId()
	})
	return &orgv1.RevokeInvitationResponse{}, nil
}

func (s *fakeOrgService) ResendInvitation(
	ctx context.Context,
	req *orgv1.ResendInvitationRequest,
) (*orgv1.ResendInvitationResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceResendInvitationProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	for _, invitation := range s.api.platform.invitations {
		if invitation.GetId() == req.GetId() {
			return &orgv1.ResendInvitationResponse{Invitation: invitation}, nil
		}
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeInvitationNotFound)
}

func (s *fakeOrgService) ListOrgMembers(
	ctx context.Context,
	_ *orgv1.ListOrgMembersRequest,
) (*orgv1.ListOrgMembersResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceListOrgMembersProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	return &orgv1.ListOrgMembersResponse{Members: slices.Clone(s.api.platform.members)}, nil
}

func (s *fakeOrgService) SetOrgMemberRole(
	ctx context.Context,
	req *orgv1.SetOrgMemberRoleRequest,
) (*orgv1.SetOrgMemberRoleResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceSetOrgMemberRoleProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	for _, member := range s.api.platform.members {
		if member.GetUser().GetId() != req.GetUserId() {
			continue
		}
		member.Scopes = fakeMemberScopes
		if req.GetRole() == orgv1.OrgRole_ORG_ROLE_ADMIN {
			member.Scopes = fakeAdminScopes
		}
	}
	return &orgv1.SetOrgMemberRoleResponse{}, nil
}

func (s *fakeOrgService) RemoveOrgMember(
	ctx context.Context,
	req *orgv1.RemoveOrgMemberRequest,
) (*orgv1.RemoveOrgMemberResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceRemoveOrgMemberProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.platform.members = slices.DeleteFunc(s.api.platform.members, func(m *orgv1.OrgMember) bool {
		return m.GetUser().GetId() == req.GetUserId()
	})
	return &orgv1.RemoveOrgMemberResponse{}, nil
}

func (s *fakeOrgService) GetOrgLimits(
	ctx context.Context,
	_ *orgv1.GetOrgLimitsRequest,
) (*orgv1.GetOrgLimitsResponse, error) {
	if err := s.api.authorize(ctx, orgv1connect.OrgServiceGetOrgLimitsProcedure); err != nil {
		return nil, err
	}
	return &orgv1.GetOrgLimitsResponse{Limits: &orgv1.OrgLimits{
		Limits:     &configv1.CountLimits{WorkspacesPerOrg: 500, MembersPerOrg: 500, InvitationsPerOrg: 100},
		Overridden: []string{"workspaces_per_org"},
		Reason:     "large customer",
		UpdatedBy:  "admin@loco.build",
		UpdatedAt:  &timestamppb.Timestamp{Seconds: fakeInvitationExpiry},
	}}, nil
}

func (s *fakeResourceService) DeleteResource(
	ctx context.Context,
	req *resourcev1.DeleteResourceRequest,
) (*resourcev1.DeleteResourceResponse, error) {
	f := s.api
	if err := f.authorize(ctx, resourcev1connect.ResourceServiceDeleteResourceProcedure); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	before := len(f.platform.resources)
	f.platform.resources = slices.DeleteFunc(f.platform.resources, func(res *resourcev1.Resource) bool {
		return res.GetId() == req.GetResourceId()
	})
	if len(f.platform.resources) == before {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
	}
	return &resourcev1.DeleteResourceResponse{}, nil
}

type fakeTokenService struct {
	tokenv1connect.UnimplementedTokenServiceHandler

	api *fakeAPI
}

func (s *fakeTokenService) CreateToken(
	ctx context.Context,
	req *tokenv1.CreateTokenRequest,
) (*tokenv1.CreateTokenResponse, error) {
	if err := s.api.authorize(ctx, tokenv1connect.TokenServiceCreateTokenProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	meta := &tokenv1.Token{
		Name:       req.GetName(),
		EntityType: req.GetEntityType(),
		EntityId:   req.GetEntityId(),
		Scopes:     req.GetScopes(),
	}
	s.api.platform.tokens = append(s.api.platform.tokens, meta)
	return &tokenv1.CreateTokenResponse{Token: fakeCreatedToken, TokenMetadata: meta}, nil
}

func (s *fakeTokenService) ListTokens(
	ctx context.Context,
	_ *tokenv1.ListTokensRequest,
) (*tokenv1.ListTokensResponse, error) {
	if err := s.api.authorize(ctx, tokenv1connect.TokenServiceListTokensProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	return &tokenv1.ListTokensResponse{Tokens: slices.Clone(s.api.platform.tokens)}, nil
}

func (s *fakeTokenService) RevokeToken(
	ctx context.Context,
	req *tokenv1.RevokeTokenRequest,
) (*tokenv1.RevokeTokenResponse, error) {
	if err := s.api.authorize(ctx, tokenv1connect.TokenServiceRevokeTokenProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.platform.tokens = slices.DeleteFunc(s.api.platform.tokens, func(t *tokenv1.Token) bool {
		return t.GetName() == req.GetName()
	})
	return &tokenv1.RevokeTokenResponse{}, nil
}

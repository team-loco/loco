package service

import (
	"testing"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
)

func TestRequestRulesRejectMissingFields(t *testing.T) {
	t.Parallel()
	id, name := uuid.NewString(), "rules"
	createToken := func(edit func(*tokenv1.CreateTokenRequest)) *tokenv1.CreateTokenRequest {
		req := &tokenv1.CreateTokenRequest{
			Name:         name,
			EntityType:   tokenv1.EntityType_ENTITY_TYPE_WORKSPACE,
			EntityId:     id,
			ExpiresInSec: 60,
			Scopes: []*tokenv1.EntityScope{{
				Scope:      tokenv1.Scope_SCOPE_READ,
				EntityType: tokenv1.EntityType_ENTITY_TYPE_WORKSPACE,
				EntityId:   id,
			}},
		}
		edit(req)
		return req
	}
	listTokens := func(edit func(*tokenv1.ListTokensRequest)) *tokenv1.ListTokensRequest {
		req := &tokenv1.ListTokensRequest{EntityType: tokenv1.EntityType_ENTITY_TYPE_WORKSPACE, EntityId: id}
		edit(req)
		return req
	}
	revokeToken := func(edit func(*tokenv1.RevokeTokenRequest)) *tokenv1.RevokeTokenRequest {
		req := &tokenv1.RevokeTokenRequest{
			Name: name, EntityType: tokenv1.EntityType_ENTITY_TYPE_WORKSPACE, EntityId: id,
		}
		edit(req)
		return req
	}
	type allocationRequest = resourcev1.GetEnvironmentAllocationRequest
	allocation := func(edit func(*allocationRequest)) *allocationRequest {
		req := &allocationRequest{WorkspaceId: id, EnvironmentId: id}
		edit(req)
		return req
	}
	valid := []proto.Message{
		createToken(func(*tokenv1.CreateTokenRequest) {}),
		listTokens(func(*tokenv1.ListTokensRequest) {}),
		revokeToken(func(*tokenv1.RevokeTokenRequest) {}),
		allocation(func(*allocationRequest) {}),
	}
	for _, req := range valid {
		if err := protovalidate.Validate(req); err != nil {
			t.Fatalf("%T: %v, want the base request to pass", req, err)
		}
	}
	for rule, req := range map[string]proto.Message{
		"create token without a name": createToken(func(r *tokenv1.CreateTokenRequest) { r.Name = "" }),
		"create token without an entity type": createToken(func(r *tokenv1.CreateTokenRequest) {
			r.EntityType = tokenv1.EntityType_ENTITY_TYPE_UNSPECIFIED
		}),
		"create token without scopes":     createToken(func(r *tokenv1.CreateTokenRequest) { r.Scopes = nil }),
		"create token expiring after 0s":  createToken(func(r *tokenv1.CreateTokenRequest) { r.ExpiresInSec = 0 }),
		"create token expiring after -1s": createToken(func(r *tokenv1.CreateTokenRequest) { r.ExpiresInSec = -1 }),
		"list tokens without an entity type": listTokens(func(r *tokenv1.ListTokensRequest) {
			r.EntityType = tokenv1.EntityType_ENTITY_TYPE_UNSPECIFIED
		}),
		"revoke token without a name": revokeToken(func(r *tokenv1.RevokeTokenRequest) { r.Name = "" }),
		"revoke token without an entity type": revokeToken(func(r *tokenv1.RevokeTokenRequest) {
			r.EntityType = tokenv1.EntityType_ENTITY_TYPE_UNSPECIFIED
		}),
		"allocation without an environment": allocation(func(r *allocationRequest) {
			r.EnvironmentId = ""
		}),
	} {
		if err := protovalidate.Validate(req); err == nil {
			t.Errorf("%s: validation passed, want a rejection", rule)
		}
	}
}

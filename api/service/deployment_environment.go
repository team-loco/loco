package service

import (
	"context"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/internal/rpcerr"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// resolveVariables resolves the variables of a deployment of resource to the environment. The
// caller must be able to read every other resource the variables refer to directly, and to list
// the environment's secrets when the actual bindings read one. Source replays retain their
// captured bindings and check access to the original direct references. The checks run on qtx.
// Access to the resources and secrets the variables name directly is checked before they resolve.
func (s *DeploymentServer) resolveVariables(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	target varref.Target,
	env map[string]string,
	source *genDb.Deployment,
) (varref.Resolved, error) {
	if source == nil {
		if err := locoControllerV1.ValidateEnv(env); err != nil {
			return varref.Resolved{}, rpcerr.New(connect.CodeInvalidArgument, err)
		}
	}
	references, err := loadVariableReferences(ctx, qtx, resource.WorkspaceID, environmentID)
	if err != nil {
		return varref.Resolved{}, err
	}
	authorizer := authz.New(qtx)
	for _, name := range varref.ReferencedResources(env) {
		if name == resource.Slug {
			continue
		}
		id, exists := references.ids[name]
		if !exists {
			if source == nil {
				continue // Resolve names the variable that refers to it.
			}
			return varref.Resolved{}, varref.ErrUnknownResource.Detail("%s", name)
		}
		if authErr := authorize(ctx, authorizer, actions.GetResource, id); authErr != nil {
			return varref.Resolved{}, authErr
		}
	}
	var resolved varref.Resolved
	if source == nil {
		if len(varref.SecretNames(env)) > 0 {
			if authErr := authorize(ctx, authorizer, actions.ListSecrets, resource.WorkspaceID); authErr != nil {
				return varref.Resolved{}, authErr
			}
		}
		resolved, err = references.environment.Resolve(resource.Slug, target, env)
		if err != nil {
			return varref.Resolved{}, err
		}
	} else {
		resolved = storedResolution(*source)
	}
	if len(resolved.Secret) > 0 {
		if authErr := authorize(ctx, authorizer, actions.ListSecrets, resource.WorkspaceID); authErr != nil {
			return varref.Resolved{}, authErr
		}
	}
	if err = references.validateSecrets(resolved.Secret, s.maxSecretBytes); err != nil {
		return varref.Resolved{}, err
	}
	if err = authorizeBucketKeys(ctx, qtx, environmentID, resolved.Secret); err != nil {
		return varref.Resolved{}, err
	}
	return resolved, nil
}

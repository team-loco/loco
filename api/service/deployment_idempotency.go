package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

const pgDeploymentIdempotencyKeyUnique = "uniq_deployment_requests_idempotency_key"

var errIdempotencyKeyReused = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"idempotency_key belongs to a different deployment request of this resource and environment",
)

// idempotency is a CreateDeployment request's idempotency key and the SHA-256 of the request without
// it; both are nil for a request without a key.
type idempotency struct {
	key  *string
	hash []byte
}

func requestIdempotency(req *deploymentv1.CreateDeploymentRequest) (idempotency, error) {
	key := req.GetIdempotencyKey()
	if key == "" {
		return idempotency{}, nil
	}
	body := proto.CloneOf(req)
	body.IdempotencyKey = ""
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(body)
	if err != nil {
		return idempotency{}, fmt.Errorf("marshal deployment request: %w", err)
	}
	hash := sha256.Sum256(raw)
	return idempotency{key: &key, hash: hash[:]}, nil
}

// recordedDeployment answers a request with the deployment an earlier request with its idempotency key
// created in the environment; found is false when none did.
func (s *DeploymentServer) recordedDeployment(
	ctx context.Context,
	resource genDb.Resource,
	environmentID uuid.UUID,
	idem idempotency,
) (response *deploymentv1.CreateDeploymentResponse, found bool, err error) {
	if idem.key == nil {
		return nil, false, nil
	}
	recorded, err := s.queries.GetDeploymentByIdempotencyKey(ctx, genDb.GetDeploymentByIdempotencyKeyParams{
		ResourceID: resource.ID, EnvironmentID: environmentID, IdempotencyKey: *idem.key,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get deployment by idempotency key: %w", err)
	}
	if !bytes.Equal(recorded.RequestHash, idem.hash) {
		return nil, false, errIdempotencyKeyReused
	}
	spec, err := converter.StoredDeploymentSpec(recorded, resource.Type)
	if err != nil {
		return nil, false, fmt.Errorf("decode deployment %s: %w", recorded.ID, err)
	}
	return &deploymentv1.CreateDeploymentResponse{
		DeploymentId: recorded.ID.String(),
		Build:        deploymentBuild(spec),
	}, true, nil
}

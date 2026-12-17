package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var errIdempotencyKeyReused = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"idempotency_key belongs to a different deployment request of this resource and environment",
)

// idempotency is a CreateDeployment request's idempotency key in its resource and environment, and the
// SHA-256 of the request's canonical form; key and hash are nil for a request without a key.
type idempotency struct {
	resourceID, environmentID uuid.UUID
	key                       *string
	hash                      []byte
}

func requestIdempotency(
	req *deploymentv1.CreateDeploymentRequest,
	resourceID, environmentID uuid.UUID,
) (idempotency, error) {
	idem := idempotency{resourceID: resourceID, environmentID: environmentID}
	key := req.GetIdempotencyKey()
	if key == "" {
		return idem, nil
	}
	hash, err := requestHash(req)
	if err != nil {
		return idempotency{}, err
	}
	idem.key, idem.hash = &key, hash
	return idem, nil
}

// requestHash hashes the request without its key as compact JSON with sorted object keys and sorted
// target regions, so the hash depends on what the request asks for, not on how a client or this build
// encodes it.
func requestHash(req *deploymentv1.CreateDeploymentRequest) ([]byte, error) {
	body := proto.CloneOf(req)
	body.IdempotencyKey = ""
	body.Regions = slices.Sorted(slices.Values(body.GetRegions()))
	encoded, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode deployment request: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var tree any
	if err = decoder.Decode(&tree); err != nil {
		return nil, fmt.Errorf("decode deployment request: %w", err)
	}
	canonical, err := json.Marshal(tree)
	if err != nil {
		return nil, fmt.Errorf("encode canonical deployment request: %w", err)
	}
	hash := sha256.Sum256(canonical)
	return hash[:], nil
}

// lockIdempotencyKey holds, until qtx ends, every other request with the key in the resource's environment.
func lockIdempotencyKey(ctx context.Context, qtx *genDb.Queries, idem idempotency) error {
	err := qtx.LockDeploymentIdempotencyKey(ctx, genDb.LockDeploymentIdempotencyKeyParams{
		Class: advisorylock.DeploymentKey,
		Key:   idem.resourceID.String() + "/" + idem.environmentID.String() + "/" + *idem.key,
	})
	if err != nil {
		return fmt.Errorf("lock idempotency key: %w", err)
	}
	return nil
}

// recordedDeployment answers a request with the deployment an earlier request with its idempotency key
// created in the resource's environment; found is false when none did.
func recordedDeployment(
	ctx context.Context,
	q genDb.Querier,
	resourceType genDb.ResourceType,
	idem idempotency,
) (response *deploymentv1.CreateDeploymentResponse, found bool, err error) {
	if idem.key == nil {
		return nil, false, nil
	}
	recorded, err := q.GetDeploymentByIdempotencyKey(ctx, genDb.GetDeploymentByIdempotencyKeyParams{
		ResourceID: idem.resourceID, EnvironmentID: idem.environmentID, IdempotencyKey: *idem.key,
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
	spec, err := converter.StoredDeploymentSpec(recorded, resourceType)
	if err != nil {
		return nil, false, fmt.Errorf("decode deployment %s: %w", recorded.ID, err)
	}
	return &deploymentv1.CreateDeploymentResponse{
		DeploymentId: recorded.ID.String(),
		Build:        deploymentBuild(spec),
	}, true, nil
}

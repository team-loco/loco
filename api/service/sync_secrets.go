package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/varref"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

var (
	errSecretMissing       = errors.New("secret missing")
	errUnresolvedReference = errors.New("secret env holds a reference to a resource")
)

type listPlacementsFunc func(ctx context.Context, q *genDb.Queries) ([]syncPlacement, error)

// syncPlacement is a placement with the traceparent of the request that created its deployment.
type syncPlacement struct {
	genDb.Placement
	traceparent string
}

type secretSnapshot struct {
	provider     secretkeys.Provider
	environments map[uuid.UUID]genDb.Environment
	keys         map[uuid.UUID]genDb.EnvironmentKey
	ciphertexts  map[uuid.UUID][]genDb.ListSecretCiphertextsRow
	deks         map[uuid.UUID][]byte
}

func newSecretSnapshot(provider secretkeys.Provider) *secretSnapshot {
	return &secretSnapshot{
		provider:     provider,
		environments: make(map[uuid.UUID]genDb.Environment),
		keys:         make(map[uuid.UUID]genDb.EnvironmentKey),
		ciphertexts:  make(map[uuid.UUID][]genDb.ListSecretCiphertextsRow),
		deks:         make(map[uuid.UUID][]byte),
	}
}

func (s *AgentServer) readPlacements(
	ctx context.Context,
	list listPlacementsFunc,
) ([]syncPlacement, *secretSnapshot, error) {
	snapshot := newSecretSnapshot(s.provider)
	var placements []syncPlacement
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := pgx.BeginTxFunc(ctx, s.db, options, func(tx pgx.Tx) error {
		q := genDb.New(tx)
		listed, err := list(ctx, q)
		if err != nil {
			return err
		}
		for _, placement := range listed {
			if loadErr := snapshot.load(ctx, q, placement.Placement); loadErr != nil {
				return loadErr
			}
		}
		placements = listed
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return placements, snapshot, nil
}

func (snap *secretSnapshot) load(ctx context.Context, q *genDb.Queries, placement genDb.Placement) error {
	if placement.DesiredDeleted || len(placement.SecretEnv) == 0 {
		return nil
	}
	rows, err := placementSecretCiphertexts(ctx, q, placement)
	if err != nil {
		return err
	}
	snap.ciphertexts[placement.ID] = rows
	if _, ok := snap.environments[placement.EnvironmentID]; ok {
		return nil
	}
	env, err := q.GetEnvironmentByID(ctx, placement.EnvironmentID)
	if err != nil {
		return fmt.Errorf("get environment: %w", err)
	}
	snap.environments[env.ID] = env
	key, err := q.GetEnvironmentKey(ctx, env.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get environment key: %w", err)
	}
	snap.keys[env.ID] = key
	return nil
}

// placementSecretCiphertexts reads the secrets a placement's variables refer to: the values a cron
// version snapshotted, or a service's environment's current values.
func placementSecretCiphertexts(
	ctx context.Context,
	q *genDb.Queries,
	placement genDb.Placement,
) ([]genDb.ListSecretCiphertextsRow, error) {
	resource, err := q.GetResourceByID(ctx, placement.ResourceID)
	if err != nil {
		return nil, fmt.Errorf("get placement resource: %w", err)
	}
	if resource.Type != genDb.ResourceTypeCron {
		rows, listErr := q.ListSecretCiphertexts(ctx, genDb.ListSecretCiphertextsParams{
			EnvironmentID: placement.EnvironmentID,
			Names:         varref.SecretNames(placement.SecretEnv),
		})
		if listErr != nil {
			return nil, fmt.Errorf("list secrets: %w", listErr)
		}
		return rows, nil
	}
	if placement.DeploymentID == nil {
		return nil, fmt.Errorf("%w: the cron version is gone", errSecretMissing)
	}
	snapshotted, err := q.ListDeploymentSecretCiphertexts(ctx, *placement.DeploymentID)
	if err != nil {
		return nil, fmt.Errorf("list snapshotted secrets: %w", err)
	}
	rows := make([]genDb.ListSecretCiphertextsRow, 0, len(snapshotted))
	for _, row := range snapshotted {
		rows = append(rows, genDb.ListSecretCiphertextsRow(row))
	}
	return rows, nil
}

func (snap *secretSnapshot) zero() {
	for _, dek := range snap.deks {
		secretkeys.Zero(dek)
	}
	clear(snap.deks)
}

func (snap *secretSnapshot) dek(ctx context.Context, environmentID uuid.UUID) ([]byte, error) {
	if dek, ok := snap.deks[environmentID]; ok {
		return dek, nil
	}
	key, ok := snap.keys[environmentID]
	if !ok {
		return nil, ErrNoEnvironmentKey
	}
	if key.FormatVersion != secretFormatVersion {
		return nil, fmt.Errorf("%w: environment key has %d", ErrUnknownSecretFormat, key.FormatVersion)
	}
	dek, err := unwrapEnvironmentKey(ctx, snap.provider, key)
	if err != nil {
		return nil, fmt.Errorf("unwrap environment key: %w", err)
	}
	snap.deks[environmentID] = dek
	return dek, nil
}

// envSecret renders the placement's secret-bearing variables with the values of the secrets they
// refer to.
func (snap *secretSnapshot) envSecret(ctx context.Context, placement genDb.Placement) (*agentv1.EnvSecret, error) {
	rows := snap.ciphertexts[placement.ID]
	byName := make(map[string]genDb.ListSecretCiphertextsRow, len(rows))
	for _, row := range rows {
		byName[row.Name] = row
	}
	for _, name := range varref.SecretNames(placement.SecretEnv) {
		if _, ok := byName[name]; !ok {
			return nil, fmt.Errorf("%w: %s", errSecretMissing, name)
		}
	}
	dek, err := snap.dek(ctx, placement.EnvironmentID)
	if err != nil {
		return nil, err
	}
	target := secretTarget{env: snap.environments[placement.EnvironmentID]}
	values := make(map[string][]byte, len(byName))
	defer zeroEnvSecretData(values)
	for name, row := range byName {
		value, openErr := openSecret(dek, target, row)
		if openErr != nil {
			return nil, fmt.Errorf("decrypt %s: %w", name, openErr)
		}
		values[name] = value
	}
	data := make(map[string][]byte, len(placement.SecretEnv))
	for name, template := range placement.SecretEnv {
		rendered, renderErr := varref.Render(template, func(ref varref.Ref) (string, error) {
			if !ref.IsSecret() {
				return "", fmt.Errorf("%w: %s", errUnresolvedReference, ref)
			}
			return string(values[ref.Key]), nil
		})
		if renderErr != nil {
			zeroEnvSecretData(data)
			return nil, fmt.Errorf("render %s: %w", name, renderErr)
		}
		data[name] = []byte(rendered)
	}
	return &agentv1.EnvSecret{Revision: placement.DesiredRevision, Data: data}, nil
}

func zeroEnvSecretData(data map[string][]byte) {
	for _, value := range data {
		secretkeys.Zero(value)
	}
}

func isPlacementSecretError(err error) bool {
	return errors.Is(err, errSecretMissing) || errors.Is(err, secretkeys.ErrDecrypt)
}

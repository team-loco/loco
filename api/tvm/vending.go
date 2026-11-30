package tvm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/team-loco/loco/api/authz"
	queries "github.com/team-loco/loco/api/gen/db"
)

type VendingMachine struct {
	queries queries.Querier
	authz   *authz.Authorizer
	Cfg     Config
}

type Config struct {
	// API tokens
	MaxAPITokenDuration time.Duration // maximum allowed duration when issuing an API token

	// Session tokens
	SessionAccessTokenDuration  time.Duration // duration of the access token issued at login
	SessionRefreshTokenDuration time.Duration // duration of the refresh token issued at login
	// A consumed refresh token presented again within this window is a concurrent refresh, not a replay.
	RefreshReuseGrace time.Duration

	// How often last_used_at is written to the DB (throttles writes on the hot path)
	LastUsedUpdateInterval time.Duration
}

// NewVendingMachine creates a new VendingMachine with the given queries and configuration.
func NewVendingMachine(q queries.Querier, cfg Config) *VendingMachine {
	return &VendingMachine{
		queries: q,
		authz:   authz.New(q),
		Cfg:     cfg,
	}
}

func (tvm *VendingMachine) WithQueries(q queries.Querier) *VendingMachine {
	scoped := *tvm
	scoped.queries = q
	scoped.authz = authz.New(q)
	return &scoped
}

// Cleanup deletes expired tokens, cluster assertions and sign-in state, keeping expired API tokens for
// their organization's retention, retentionDays by default. One failed delete does not stop the others.
func (tvm *VendingMachine) Cleanup(ctx context.Context, retentionDays int32) error {
	var errs []error
	if err := tvm.queries.DeleteExpiredSessionTokens(ctx); err != nil {
		errs = append(errs, fmt.Errorf("delete expired session tokens: %w", err))
	}
	if err := tvm.queries.DeleteExpiredUsedRefreshTokens(ctx); err != nil {
		errs = append(errs, fmt.Errorf("delete expired used refresh tokens: %w", err))
	}
	if err := tvm.queries.DeleteExpiredAPITokens(ctx, retentionDays); err != nil {
		errs = append(errs, fmt.Errorf("delete expired api tokens: %w", err))
	}
	if err := tvm.queries.DeleteExpiredClusterAssertions(ctx); err != nil {
		errs = append(errs, fmt.Errorf("delete expired cluster assertions: %w", err))
	}
	if err := tvm.queries.DeleteExpiredAuthStates(ctx); err != nil {
		errs = append(errs, fmt.Errorf("delete expired sign-in state: %w", err))
	}
	return errors.Join(errs...)
}

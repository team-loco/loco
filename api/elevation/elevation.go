// Package elevation keeps break-glass elevations of installation roles: an installation role
// reaches organizations' data only while its holder is elevated, and each elevation's first reach
// into an organization writes that organization's audit record.
package elevation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
)

// DefaultDuration is how long an elevation lasts when the caller names no duration.
const DefaultDuration = time.Hour

// Load returns p's active elevation, or nil when p has none. Only a signed-in user who holds an
// installation role can be elevated; an API token never is.
func Load(ctx context.Context, q genDb.Querier, p reqctx.Principal) (*reqctx.Elevation, error) {
	if p.ActorType != genDb.DeploymentActorTypeUser || !HoldsSystemRole(p.Scopes) {
		return nil, nil
	}
	row, err := q.GetActiveSystemElevation(ctx, p.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the system elevation of user %s: %w", p.UserID, err)
	}
	return &reqctx.Elevation{ID: row.ID, Reason: row.Reason, EndsAt: row.EndsAt}, nil
}

// End ends userID's active elevation and returns it, or reports false when the user has none.
func End(ctx context.Context, q genDb.Querier, userID uuid.UUID) (genDb.SystemElevation, bool, error) {
	ended, err := q.EndSystemElevation(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.SystemElevation{}, false, nil
	}
	if err != nil {
		return genDb.SystemElevation{}, false, fmt.Errorf("end the elevation of user %s: %w", userID, err)
	}
	return ended, true, nil
}

// EndAndRecord ends userID's active elevation, when there is one, and records that it ended with
// record, such as audit.Record or audit.RecordSystem.
func EndAndRecord(
	ctx context.Context,
	q genDb.Querier,
	userID uuid.UUID,
	record func(context.Context, genDb.Querier, audit.Action) error,
) error {
	ended, ok, err := End(ctx, q, userID)
	if err != nil || !ok {
		return err
	}
	action, err := Action(ctx, q, audit.SystemElevationEnded, ended)
	if err != nil {
		return err
	}
	if err := record(ctx, q, action); err != nil {
		return fmt.Errorf("record the elevation ended for user %s: %w", userID, err)
	}
	return nil
}

// Action is the audit record named name of row, such as audit.SystemElevationEnded.
func Action(ctx context.Context, q genDb.Querier, name string, row genDb.SystemElevation) (audit.Action, error) {
	user, err := audit.UserTarget(ctx, q, row.UserID)
	if err != nil {
		return audit.Action{}, err
	}
	return audit.Action{
		Name:   name,
		Target: user,
		Data: map[string]any{
			events.FieldElevationID: row.ID,
			events.FieldReason:      row.Reason,
			events.FieldExpiresAt:   row.EndsAt,
		},
	}, nil
}

// HoldsSystemRole reports whether scopes hold an installation role.
func HoldsSystemRole(scopes []genDb.EntityScope) bool {
	return slices.ContainsFunc(scopes, func(scope genDb.EntityScope) bool {
		return scope.EntityType == genDb.EntityTypeSystem
	})
}

// NewRecorder returns the reach recorder of one request. The first reach of an elevation into an
// organization writes the organization's OrgOperatorAccessed record in the same transaction as the
// reach, so the record exists exactly when the reach does; a later reach writes nothing.
func NewRecorder(pool *pgxpool.Pool) reqctx.ReachRecorder {
	type reach struct{ elevation, org uuid.UUID }
	var mu sync.Mutex
	recorded := map[reach]bool{}
	return func(ctx context.Context, orgID uuid.UUID) error {
		p, ok := reqctx.PrincipalFrom(ctx)
		if !ok || p.Elevation == nil {
			return errors.New("a reach needs an elevated principal")
		}
		key := reach{elevation: p.Elevation.ID, org: orgID}
		mu.Lock()
		defer mu.Unlock()
		if recorded[key] {
			return nil
		}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			q := genDb.New(tx)
			added, err := q.AddSystemElevationReach(ctx, genDb.AddSystemElevationReachParams{
				ElevationID: p.Elevation.ID, OrgID: orgID,
			})
			if err != nil {
				return fmt.Errorf("add the reach: %w", err)
			}
			if added == 0 {
				return nil
			}
			data := map[string]any{
				events.FieldElevationID: p.Elevation.ID,
				events.FieldReason:      p.Elevation.Reason,
				events.FieldExpiresAt:   p.Elevation.EndsAt,
			}
			if request, ok := reqctx.RequestFrom(ctx); ok {
				data[events.FieldProcedure] = request.Procedure
			}
			return audit.RecordOperatorAccess(ctx, q, orgID, data)
		})
		if err != nil {
			return err
		}
		recorded[key] = true
		return nil
	}
}

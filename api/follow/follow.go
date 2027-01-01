// Package follow finds the event and audit rows saved since an earlier read.
package follow

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	genDb "github.com/team-loco/loco/api/gen/db"
)

const (
	// TransactionTimeout is how long PostgreSQL lets a transaction that can save a row run before it ends the
	// connection.
	TransactionTimeout = time.Minute
	// Settle is the age at which a row's seq is a floor: every transaction that drew a lower seq has
	// ended, since the row's own transaction and one that drew a seq just before it may each run for
	// TransactionTimeout.
	Settle = 2*TransactionTimeout + 5*time.Second
	// maxSeen bounds a cursor. Past it the oldest seqs become the floor, so a scope that saves more than
	// maxSeen rows per Settle waits less than Settle for a slow transaction.
	maxSeen = 8_000
)

// ErrInvalidCursor reports a cursor Encode did not produce.
var ErrInvalidCursor = errors.New("invalid follow cursor")

// Cursor is the rows of one scope a client has: every row up to floor, and the ones in seen above it.
type Cursor struct {
	// timeline is PostgreSQL's timeline, which changes when a standby is promoted and may hand out
	// seqs again.
	timeline uint64
	floor    int64
	seen     []int64
}

// Table is a table whose rows draw their seq from record_seq.
type Table struct {
	name string
	// savedAt is the column that holds when the row's transaction began.
	savedAt string
	// inWorkspace selects a workspace's rows.
	inWorkspace string
}

var (
	// Events is the events table.
	Events = Table{name: "events", savedAt: "recorded_at", inWorkspace: "workspace_id = ?"}
	// AuditLog is the audit log, where a workspace's rows include its organization's own.
	AuditLog = Table{
		name: "audit_log", savedAt: "occurred_at", inWorkspace: "(workspace_id = ? OR workspace_id IS NULL)",
	}
)

// Scope selects rows of a table: an organization's, or with no OrgID every row, or with InstallationOnly the
// ones that belong to no organization. Each other field narrows it when set.
type Scope struct {
	Table            Table
	OrgID            uuid.UUID
	InstallationOnly bool
	WorkspaceID      *uuid.UUID
	ResourceID       *uuid.UUID
	ResourceIDs      []uuid.UUID
	EnvironmentID    *uuid.UUID
}

// found is what one statement read: the scope's rows the client lacks, PostgreSQL's timeline, and the seq of
// the newest row older than Settle, 0 without one.
type found struct {
	timeline int64
	settled  int64
	seqs     []int64
}

// Next is the outcome of a check.
type Next struct {
	// Seqs are the rows saved since the cursor, lowest first. Cursor covers the first taken of them.
	Seqs   []int64
	Cursor Cursor
	// More reports rows that Cursor leaves for the next check.
	More bool
	// Reload reports that the cursor's seqs may since name other rows, so the client must read its
	// rows again; Cursor then starts from the rows saved so far.
	Reload bool
}

// Start returns the cursor of a client that has every row of the scope saved so far.
func Start(ctx context.Context, db genDb.DBTX, scope Scope) (Cursor, error) {
	// PostgreSQL plans the read well only when it is given the floor.
	newest, err := scope.find(ctx, db, math.MaxInt64, nil, 0)
	if err != nil {
		return Cursor{}, err
	}
	saved, err := scope.find(ctx, db, newest.settled, nil, maxSeen)
	if err != nil {
		return Cursor{}, err
	}
	// The floor's timeline: after a promotion between the two reads, the client's next check reloads.
	return Cursor{timeline: uint64(newest.timeline), floor: newest.settled, seen: saved.seqs}, nil
}

// After returns the rows of the scope saved since the cursor, at least limit of them when there are, and the
// cursor of a client that takes the first take of them.
func (c Cursor) After(ctx context.Context, db genDb.DBTX, scope Scope, take, limit int32) (Next, error) {
	saved, err := scope.find(ctx, db, c.floor, c.seen, max(limit, take+1))
	if err != nil {
		return Next{}, err
	}
	if uint64(saved.timeline) != c.timeline {
		started, startErr := Start(ctx, db, scope)
		return Next{Cursor: started, Reload: true}, startErr
	}
	return Next{Seqs: saved.seqs, Cursor: c.advance(saved, int(take)), More: len(saved.seqs) > int(take)}, nil
}

func (c Cursor) advance(saved found, take int) Cursor {
	taken := saved.seqs[:min(len(saved.seqs), take)]
	c.seen = slices.Concat(c.seen, taken)
	slices.Sort(c.seen)
	// A row left behind may be below the settled seq.
	if len(taken) == len(saved.seqs) {
		c = c.raiseFloor(max(c.floor, saved.settled))
	}
	if extra := len(c.seen) - maxSeen; extra > 0 {
		c = c.raiseFloor(c.seen[extra-1])
	}
	return c
}

func (c Cursor) raiseFloor(floor int64) Cursor {
	above, _ := slices.BinarySearch(c.seen, floor+1)
	return Cursor{timeline: c.timeline, floor: floor, seen: c.seen[above:]}
}

// find reads up to limit of the scope's rows above floor that are not in seen, lowest first. PostgreSQL
// plans each call with its own values: a plan cached while few rows were new reads every scope's rows, or the
// whole scope, once many are.
func (s Scope) find(ctx context.Context, db genDb.DBTX, floor int64, seen []int64, limit int32) (found, error) {
	args := []any{Settle.Seconds(), floor, seen, limit}
	where := ""
	and := func(condition string, value any) {
		args = append(args, value)
		where += " AND " + strings.Replace(condition, "?", "$"+strconv.Itoa(len(args)), 1)
	}
	switch {
	case s.OrgID != uuid.Nil:
		and("org_id = ?", s.OrgID)
	case s.InstallationOnly:
		where += " AND org_id IS NULL"
	}
	if s.WorkspaceID != nil {
		and(s.Table.inWorkspace, s.WorkspaceID)
	}
	if s.ResourceID != nil {
		and("resource_id = ?", s.ResourceID)
	}
	if s.ResourceIDs != nil {
		and("resource_id = ANY(?)", s.ResourceIDs)
	}
	if s.EnvironmentID != nil {
		and("environment_id = ?", s.EnvironmentID)
	}
	// Spans take the statement's name from its first line, as they do for a sqlc query.
	row := db.QueryRow(ctx, `-- name: FindNewRows :one
WITH settled AS (
    SELECT COALESCE((
        SELECT seq FROM `+s.Table.name+` WHERE `+s.Table.savedAt+` < now() - make_interval(secs => $1::float8)
        ORDER BY `+s.Table.savedAt+` DESC LIMIT 1
    ), 0) AS seq
)
SELECT (pg_split_walfile_name(pg_walfile_name(pg_current_wal_lsn()))).timeline_id::bigint, settled.seq,
    ARRAY(
        SELECT seq FROM `+s.Table.name+`
        WHERE seq > $2::bigint AND seq <> ALL(COALESCE($3::bigint[], '{}'))`+where+`
        ORDER BY seq LIMIT $4::int
    )
FROM settled`, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...)
	var saved found
	if err := row.Scan(&saved.timeline, &saved.settled, &saved.seqs); err != nil {
		return found{}, fmt.Errorf("find new rows of %s: %w", s.Table.name, err)
	}
	return saved, nil
}

// Encode returns the cursor as the opaque token a client sends back.
func (c Cursor) Encode() string {
	raw := binary.AppendUvarint(nil, c.timeline)
	raw = binary.AppendUvarint(raw, uint64(c.floor))
	previous := c.floor
	for _, seq := range c.seen {
		raw = binary.AppendUvarint(raw, uint64(seq-previous))
		previous = seq
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// Decode reads a token Encode returned and refuses one with more seqs than a cursor holds.
func Decode(token string) (Cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return Cursor{}, ErrInvalidCursor
	}
	var values []uint64
	for len(raw) > 0 {
		value, size := binary.Uvarint(raw)
		if size <= 0 {
			return Cursor{}, ErrInvalidCursor
		}
		values, raw = append(values, value), raw[size:]
		if len(values) > 2+maxSeen {
			return Cursor{}, ErrInvalidCursor
		}
	}
	if len(values) < 2 || int64(values[1]) < 0 {
		return Cursor{}, ErrInvalidCursor
	}
	c := Cursor{timeline: values[0], floor: int64(values[1])}
	previous := c.floor
	for _, delta := range values[2:] {
		seq := previous + int64(delta)
		if seq <= previous {
			return Cursor{}, ErrInvalidCursor
		}
		c.seen = append(c.seen, seq)
		previous = seq
	}
	return c, nil
}

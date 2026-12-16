// Package bucketstorage holds each organization to its bucket storage limit: it counts what every
// bucket of the organization stores, across its workspaces, environments and regions, pauses the writes
// of all of them once the organization stores its limit or more, and resumes them once it is back under.
package bucketstorage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
)

const (
	// Interval is how often the organizations' bucket storage is counted.
	Interval = 5 * time.Minute
	// usageWindow is how old a bucket's latest reported size may be and still count. Each worker's
	// collector reports every bucket's size about once a minute, so a bucket missing from this window sits
	// on a cluster whose reports stopped.
	usageWindow = 15 * time.Minute
)

// Enforcer counts the organizations' bucket storage and pauses or resumes their buckets' writes.
type Enforcer struct {
	db         *pgxpool.Pool
	clickhouse *chClient.Client
	defaults   *configv1.CountLimits
}

// New returns an Enforcer that applies each organization's limit over defaults.
func New(db *pgxpool.Pool, clickhouse *chClient.Client, defaults *configv1.CountLimits) *Enforcer {
	return &Enforcer{db: db, clickhouse: clickhouse, defaults: defaults}
}

// Run counts every organization's bucket storage once. A failed usage read changes no bucket's writes,
// and one organization's failed change leaves the others to go ahead.
func (e *Enforcer) Run(ctx context.Context) error {
	now := time.Now()
	usage, err := e.clickhouse.BucketUsage(ctx, now.Add(-usageWindow), now)
	if err != nil {
		return fmt.Errorf("bucket storage not counted; no bucket's writes change: %w", err)
	}
	names := make([]string, 0, len(usage))
	sizes := make([]int64, 0, len(usage))
	for name, bytes := range usage {
		names = append(names, name)
		sizes = append(sizes, bytes)
	}
	queries := genDb.New(e.db)
	orgs, err := queries.SumOrgBucketStorage(ctx, genDb.SumOrgBucketStorageParams{BucketNames: names, UsedBytes: sizes})
	if err != nil {
		return fmt.Errorf("sum organizations' bucket storage: %w", err)
	}
	if len(usage) == 0 && len(orgs) > 0 {
		slog.WarnContext(ctx, "telemetry reported no bucket sizes; no organization with a placed bucket resumes, "+
			"and their last complete totals stay", "window", usageWindow)
	}
	if err = queries.StoreOrgBucketStorage(ctx, stored(ctx, orgs)); err != nil {
		return fmt.Errorf("store organizations' bucket storage: %w", err)
	}
	var errs []error
	for _, org := range orgs {
		paused := e.writesPaused(org)
		if paused == org.WritesPaused {
			continue
		}
		if err = e.setWritesPaused(ctx, org, paused); err != nil {
			slog.ErrorContext(ctx, "organization bucket writes not changed", "org_id", org.OrgID, "error", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// stored is what to record for each organization: its total once every placed bucket was counted, else the
// larger of the last total and what the counted buckets store, and how many buckets the count missed. It
// logs the organizations that newly have uncounted buckets.
func stored(ctx context.Context, orgs []genDb.SumOrgBucketStorageRow) genDb.StoreOrgBucketStorageParams {
	params := genDb.StoreOrgBucketStorageParams{
		OrgIds:           make([]uuid.UUID, 0, len(orgs)),
		UsedBytes:        make([]int64, 0, len(orgs)),
		UncountedBuckets: make([]int32, 0, len(orgs)),
	}
	var newlyUncounted []uuid.UUID
	for _, org := range orgs {
		used := org.UsedBytes
		if org.UncountedBuckets > 0 && org.StoredBytes != nil {
			used = max(used, *org.StoredBytes)
		}
		if org.UncountedBuckets > 0 && (org.StoredUncounted == nil || *org.StoredUncounted == 0) {
			newlyUncounted = append(newlyUncounted, org.OrgID)
		}
		params.OrgIds = append(params.OrgIds, org.OrgID)
		params.UsedBytes = append(params.UsedBytes, used)
		params.UncountedBuckets = append(params.UncountedBuckets, org.UncountedBuckets)
	}
	if len(newlyUncounted) > 0 {
		slog.WarnContext(ctx, "placed buckets without a recent size; their organizations pause on what the rest "+
			"store and resume only once every bucket is counted", "org_ids", newlyUncounted, "window", usageWindow)
	}
	return params
}

// writesPaused decides an organization's buckets' writes. What the counted buckets store is a floor on
// the organization's total, so it pauses them on its own, but resuming needs every placed bucket counted.
func (e *Enforcer) writesPaused(org genDb.SumOrgBucketStorageRow) bool {
	limit := int64(limits.BucketStorageGiB.Value(e.defaults))
	if org.BucketStorageGib != nil {
		limit = int64(*org.BucketStorageGib)
	}
	switch {
	case org.UsedBytes >= limit<<30:
		return true
	case org.UncountedBuckets == 0:
		return false
	default:
		return org.WritesPaused
	}
}

// setWritesPaused records the organization's decision and gives each of its bucket placements a new
// revision, which its cluster receives with the decision.
func (e *Enforcer) setWritesPaused(ctx context.Context, org genDb.SumOrgBucketStorageRow, paused bool) error {
	err := pgx.BeginTxFunc(ctx, e.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := genDb.New(tx)
		err := q.SetOrgBucketWritesPaused(
			ctx,
			genDb.SetOrgBucketWritesPausedParams{OrgID: org.OrgID, WritesPaused: paused},
		)
		if err != nil {
			return fmt.Errorf("record the writes decision: %w", err)
		}
		if err = q.ReviseOrgBucketPlacements(ctx, org.OrgID); err != nil {
			return fmt.Errorf("revise bucket placements: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("organization %s: %w", org.OrgID, err)
	}
	slog.InfoContext(ctx, "organization bucket writes changed", "org_id", org.OrgID, "writes_paused", paused,
		"used_bytes", org.UsedBytes)
	return nil
}

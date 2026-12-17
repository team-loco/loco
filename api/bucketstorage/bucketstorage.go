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
	// RustFS exports every bucket's size every five minutes (the worker chart's
	// objectStore.metricsIntervalSeconds), so a bucket missing from this window sits on a cluster that
	// missed three reports in a row.
	usageWindow = 15 * time.Minute
	// estimateAfter is how long an organization's count may miss some of its buckets before it takes each
	// missing bucket's last known size, so a paused organization does not wait on a silent cluster forever.
	estimateAfter = time.Hour
	// lastKnownLookback is how far back a missing bucket's last known size may come from.
	lastKnownLookback = 24 * time.Hour
)

// Enforcer counts the organizations' bucket storage and pauses or resumes their buckets' writes. One River
// worker runs it at a time, so its log state needs no lock.
type Enforcer struct {
	db         *pgxpool.Pool
	clickhouse *chClient.Client
	defaults   *configv1.CountLimits
	// noUsage and estimated are what the last run logged, so a state is logged when it starts.
	noUsage   bool
	estimated map[uuid.UUID]bool
}

// New returns an Enforcer that applies each organization's limit over defaults.
func New(db *pgxpool.Pool, clickhouse *chClient.Client, defaults *configv1.CountLimits) *Enforcer {
	return &Enforcer{db: db, clickhouse: clickhouse, defaults: defaults, estimated: map[uuid.UUID]bool{}}
}

// count is one organization's bucket storage as a run sees it.
type count struct {
	genDb.SumOrgBucketStorageRow
	// complete is whether every bucket a cluster serves has a size: a reported one, or a last known one once
	// the count has missed it for estimateAfter.
	complete bool
	// estimated is whether some of that size is a missing bucket's last known one.
	estimated bool
}

// Run counts every organization's bucket storage once. A failed usage read changes no bucket's writes,
// and one organization's failed change leaves the others to go ahead.
func (e *Enforcer) Run(ctx context.Context) error {
	now := time.Now()
	usage, err := e.clickhouse.BucketUsage(ctx, now.Add(-usageWindow), now)
	if err != nil {
		return fmt.Errorf("bucket storage not counted; no bucket's writes change: %w", err)
	}
	// Sizes are keyed by bucket name: the name is unique across every environment (the buckets table's
	// unique key) and a bucket lives in one region, so each name is one cluster's bucket.
	names := make([]string, 0, len(usage))
	sizes := make([]int64, 0, len(usage))
	for name, bytes := range usage {
		names = append(names, name)
		sizes = append(sizes, bytes)
	}
	queries := genDb.New(e.db)
	rows, err := queries.SumOrgBucketStorage(ctx, genDb.SumOrgBucketStorageParams{BucketNames: names, UsedBytes: sizes})
	if err != nil {
		return fmt.Errorf("sum organizations' bucket storage: %w", err)
	}
	e.logNoUsage(ctx, len(usage) == 0 && len(rows) > 0)
	counts := e.counts(ctx, rows, now)
	if err = queries.StoreOrgBucketStorage(ctx, stored(ctx, counts)); err != nil {
		return fmt.Errorf("store organizations' bucket storage: %w", err)
	}
	var errs []error
	for _, org := range counts {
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

// counts adds the last known size of each bucket an organization's count has missed for estimateAfter. A
// failed read of those sizes leaves those organizations as they are.
func (e *Enforcer) counts(ctx context.Context, rows []genDb.SumOrgBucketStorageRow, now time.Time) []count {
	counts := make([]count, 0, len(rows))
	var missing []string
	for _, row := range rows {
		counts = append(counts, count{SumOrgBucketStorageRow: row, complete: len(row.UncountedNames) == 0})
		if estimable(row, now) {
			missing = append(missing, row.UncountedNames...)
		}
	}
	if len(missing) == 0 {
		e.logEstimated(ctx, counts)
		return counts
	}
	last, err := e.clickhouse.LastBucketUsage(ctx, missing, now.Add(-lastKnownLookback))
	if err != nil {
		slog.WarnContext(ctx, "last known bucket sizes not read; organizations missing buckets stay as they are",
			"error", err)
		return counts
	}
	for i := range counts {
		if !estimable(counts[i].SumOrgBucketStorageRow, now) {
			continue
		}
		known, used := lastKnown(counts[i].UncountedNames, last)
		if known {
			counts[i].UsedBytes += used
			counts[i].complete, counts[i].estimated = true, true
		}
	}
	e.logEstimated(ctx, counts)
	return counts
}

// estimable reports whether the count has missed some of the organization's buckets for estimateAfter.
func estimable(row genDb.SumOrgBucketStorageRow, now time.Time) bool {
	return row.UncountedSince != nil && now.Sub(*row.UncountedSince) >= estimateAfter
}

// lastKnown sums the last known sizes of names, and reports whether every one has one.
func lastKnown(names []string, last map[string]int64) (bool, int64) {
	var sum int64
	for _, name := range names {
		bytes, found := last[name]
		if !found {
			return false, 0
		}
		sum += bytes
	}
	return true, sum
}

// stored is what to record for each organization: its total once every served bucket has a size, else the
// larger of the last total and what the counted buckets store, and how many buckets the count missed. It
// logs the organizations that newly have uncounted buckets.
func stored(ctx context.Context, counts []count) genDb.StoreOrgBucketStorageParams {
	params := genDb.StoreOrgBucketStorageParams{
		OrgIds:           make([]uuid.UUID, 0, len(counts)),
		UsedBytes:        make([]int64, 0, len(counts)),
		UncountedBuckets: make([]int32, 0, len(counts)),
	}
	var newly []uuid.UUID
	for _, org := range counts {
		used := org.UsedBytes
		if !org.complete && org.StoredBytes != nil {
			used = max(used, *org.StoredBytes)
		}
		if newlyUncounted(org.SumOrgBucketStorageRow) {
			newly = append(newly, org.OrgID)
		}
		params.OrgIds = append(params.OrgIds, org.OrgID)
		params.UsedBytes = append(params.UsedBytes, used)
		params.UncountedBuckets = append(params.UncountedBuckets, int32(len(org.UncountedNames)))
	}
	if len(newly) > 0 {
		slog.WarnContext(ctx, "served buckets without a recent size; their organizations pause on what the rest "+
			"store and resume once every bucket is counted, or on last known sizes after an hour",
			"org_ids", newly, "window", usageWindow)
	}
	return params
}

// newlyUncounted reports whether the organization's count missed buckets now and missed none before.
func newlyUncounted(row genDb.SumOrgBucketStorageRow) bool {
	return len(row.UncountedNames) > 0 && row.StoredUncounted == 0
}

// writesPaused decides an organization's buckets' writes. What the counted buckets store is a floor on
// the organization's total, so it pauses them on its own, but resuming needs every served bucket's size.
func (e *Enforcer) writesPaused(org count) bool {
	limit := int64(limits.BucketStorageGiB.Value(e.defaults))
	if org.BucketStorageGib != nil {
		limit = int64(*org.BucketStorageGib)
	}
	switch {
	case org.UsedBytes >= limit<<30:
		return true
	case org.complete:
		return false
	default:
		return org.WritesPaused
	}
}

// logNoUsage warns once when telemetry starts reporting no bucket sizes while buckets exist.
func (e *Enforcer) logNoUsage(ctx context.Context, none bool) {
	if none && !e.noUsage {
		slog.WarnContext(ctx, "telemetry reported no bucket sizes; no organization with a served bucket resumes "+
			"until an hour on, when last known sizes count", "window", usageWindow)
	}
	e.noUsage = none
}

// logEstimated warns once for each organization whose count starts taking last known sizes.
func (e *Enforcer) logEstimated(ctx context.Context, counts []count) {
	estimated := map[uuid.UUID]bool{}
	var started []uuid.UUID
	for _, org := range counts {
		if !org.estimated {
			continue
		}
		estimated[org.OrgID] = true
		if !e.estimated[org.OrgID] {
			started = append(started, org.OrgID)
		}
	}
	if len(started) > 0 {
		slog.WarnContext(ctx, "organizations counted with last known sizes of buckets missing for an hour",
			"org_ids", started)
	}
	e.estimated = estimated
}

// setWritesPaused records the organization's decision and gives each of its bucket placements a new
// revision, which its cluster receives with the decision.
func (e *Enforcer) setWritesPaused(ctx context.Context, org count, paused bool) error {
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

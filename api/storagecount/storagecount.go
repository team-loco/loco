// Package storagecount counts the volumes, buckets and storage problems of each cluster. The installation alerts
// and the operator's storage page read the same stored counts.
package storagecount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/sync/errgroup"

	genDb "github.com/team-loco/loco/api/gen/db"
)

const (
	// Interval is how often one replica counts every cluster.
	Interval = time.Minute
	// maxAge is how old a count may be before it says nothing about the cluster and needs an operator.
	maxAge = 10 * time.Minute
	// parallel is how many clusters are counted at once. The default pooler gives one API replica five connections.
	parallel = 2
)

// Problem is how many volumes or buckets of a cluster have one problem of the storage_problems view.
type Problem struct {
	Problem string `json:"problem"`
	Count   int64  `json:"count"`
	// Examples names up to two of them, the oldest first.
	Examples []string `json:"examples"`
}

// Problems decodes a cluster's stored problems, none before its first count.
func Problems(stored []byte) ([]Problem, error) {
	if stored == nil {
		return nil, nil
	}
	var problems []Problem
	if err := json.Unmarshal(stored, &problems); err != nil {
		return nil, fmt.Errorf("decode storage problems: %w", err)
	}
	return problems, nil
}

// Recent reports whether a count still describes its cluster at now.
func Recent(countedAt *time.Time, now time.Time) bool {
	if countedAt == nil {
		return false
	}
	_, stale := Stale(countedAt, *countedAt, now)
	return !stale
}

// Stale returns how long ago a cluster was counted, or registered when it never was, and whether that needs an
// operator.
func Stale(countedAt *time.Time, registeredAt, now time.Time) (time.Duration, bool) {
	last := registeredAt
	if countedAt != nil {
		last = *countedAt
	}
	age := now.Sub(last)
	return age, age > maxAge
}

// Counter stores the counts.
type Counter struct {
	queries genDb.Querier
}

func New(queries genDb.Querier) *Counter {
	return &Counter{queries: queries}
}

// Run counts every cluster once, the longest untried first, until ctx ends. A cluster whose count fails is logged
// and keeps its last one.
func (c *Counter) Run(ctx context.Context) error {
	clusters, err := c.queries.ListClustersToCount(ctx)
	if err != nil {
		return fmt.Errorf("list clusters to count: %w", err)
	}
	var group errgroup.Group
	group.SetLimit(parallel)
	for _, id := range clusters {
		group.Go(func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if countErr := c.queries.CountClusterStorage(ctx, id); countErr != nil && ctx.Err() == nil {
				countErr = errors.Join(countErr, c.queries.SaveStorageCountFailure(ctx, id))
				slog.ErrorContext(ctx, "failed to count a cluster's storage", "cluster_id", id, "error", countErr)
			}
			return ctx.Err()
		})
	}
	return group.Wait()
}

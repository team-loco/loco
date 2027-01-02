package ingest

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"connectrpc.com/connect/v2"

	ingestv1 "github.com/team-loco/loco/gen/go/loco/ingest/v1"
	"github.com/team-loco/loco/internal/bearer"
)

type fetchRetention func(ctx context.Context, ids []string) (map[string]*ingestv1.Retention, error)

// retentionCache holds each workspace's effective retention for ttl. A lookup fetches the IDs it
// has no fresh entry for in one call, which concurrent lookups of the same IDs wait on. While the
// API is unreachable it uses entries younger than maxOutage, and one lookup per retryInterval asks again.
type retentionCache struct {
	ttl           time.Duration
	retryInterval time.Duration

	mu      sync.Mutex
	entries map[string]retentionEntry
	pending map[string]*retentionFetch
	// outage is why the last call could not reach the API, nil when it could. The next call waits until retryAt.
	outage  error
	retryAt time.Time
}

type retentionEntry struct {
	days      *ingestv1.Retention
	fetchedAt time.Time
}

type retentionFetch struct {
	done chan struct{}
	days map[string]*ingestv1.Retention
	err  error
}

func newRetentionCache(ttl, retryInterval time.Duration) *retentionCache {
	return &retentionCache{
		ttl:           ttl,
		retryInterval: retryInterval,
		entries:       map[string]retentionEntry{},
		pending:       map[string]*retentionFetch{},
	}
}

// lookup returns the retention of each workspace in ids the control plane knows, fetching the
// missing ones with fetch.
func (c *retentionCache) lookup(ctx context.Context, ids []string, fetch fetchRetention) (
	map[string]*ingestv1.Retention, error,
) {
	found := make(map[string]*ingestv1.Retention, len(ids))
	waits := map[*retentionFetch]struct{}{}
	var own *retentionFetch
	var missing []string
	c.mu.Lock()
	paused := c.outage != nil && time.Now().Before(c.retryAt)
	if paused || (c.outage != nil && len(c.pending) > 0) {
		if days, ok := c.held(ids); ok {
			c.mu.Unlock()
			return days, nil
		}
	}
	for _, id := range ids {
		if entry, ok := c.entries[id]; ok && time.Since(entry.fetchedAt) < c.ttl {
			found[id] = entry.days
			continue
		}
		if shared, ok := c.pending[id]; ok {
			waits[shared] = struct{}{}
			continue
		}
		if paused {
			outage := c.outage
			c.mu.Unlock()
			return nil, outage
		}
		if own == nil {
			own = &retentionFetch{done: make(chan struct{})}
			waits[own] = struct{}{}
		}
		c.pending[id] = own
		missing = append(missing, id)
	}
	c.mu.Unlock()

	if own != nil {
		// The fetch outlives this caller's cancellation: other lookups wait on it.
		own.days, own.err = fetch(context.WithoutCancel(ctx), missing)
		c.store(missing, own)
	}
	for shared := range waits {
		select {
		case <-shared.done:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %w", ErrAuthUnavailable, ctx.Err())
		}
		if unreachable(shared.err) {
			c.mu.Lock()
			days, ok := c.held(ids)
			c.mu.Unlock()
			if ok {
				return days, nil
			}
		}
		if shared.err != nil {
			return nil, shared.err
		}
		maps.Copy(found, shared.days)
	}
	return found, nil
}

// held returns the entry of each of ids, or false when one is missing or older than maxOutage. The caller holds mu.
func (c *retentionCache) held(ids []string) (map[string]*ingestv1.Retention, bool) {
	found := make(map[string]*ingestv1.Retention, len(ids))
	for _, id := range ids {
		entry, ok := c.entries[id]
		if !ok || time.Since(entry.fetchedAt) >= maxOutage {
			return nil, false
		}
		found[id] = entry.days
	}
	return found, true
}

func (c *retentionCache) store(ids []string, fetched *retentionFetch) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(
		c.entries,
		func(_ string, entry retentionEntry) bool { return now.Sub(entry.fetchedAt) >= maxOutage },
	)
	c.outage = nil
	if unreachable(fetched.err) {
		c.outage, c.retryAt = fetched.err, now.Add(c.retryInterval)
	}
	for _, id := range ids {
		delete(c.pending, id)
		if fetched.err != nil {
			continue
		}
		// An ID the answer leaves out has no workspace, so an outage must not bring its entry back.
		delete(c.entries, id)
		if days, ok := fetched.days[id]; ok {
			c.entries[id] = retentionEntry{days: days, fetchedAt: now}
		}
	}
	close(fetched.done)
}

// fetchRetention asks the control plane for the effective retention of ids with token, leaving out
// a retention of 0 days, which ClickHouse would expire at once.
func (g *Gate) fetchRetention(token string) fetchRetention {
	return func(ctx context.Context, ids []string) (map[string]*ingestv1.Retention, error) {
		callCtx, info := connect.NewClientContext(ctx)
		info.RequestHeader().Set("Authorization", bearer.Header(token))
		resp, err := g.placements.GetRetention(callCtx, &ingestv1.GetRetentionRequest{WorkspaceIds: ids})
		if err != nil && connect.CodeOf(err) == connect.CodeUnauthenticated {
			return nil, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: get retention: %w", ErrAuthUnavailable, err)
		}
		days := resp.GetRetention()
		maps.DeleteFunc(days, func(_ string, retention *ingestv1.Retention) bool {
			return checkRetention(retention) != nil
		})
		return days, nil
	}
}

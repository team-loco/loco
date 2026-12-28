package ingest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/team-loco/loco/internal/contextcause"
)

var errBusy = errors.New("too much telemetry in flight")

// budget bounds the requests being read, decoded and written, each first come, first served.
type budget struct {
	reading *semaphore.Weighted
	decoded *semaphore.Weighted
	writing *semaphore.Weighted
	maxWait time.Duration
}

// take waits for size units of part until release is called, or fails with errBusy.
func (b *budget) take(ctx context.Context, part *semaphore.Weighted, size int64) (release func(), err error) {
	ctx, cancel := contextcause.WithTimeout(ctx, b.maxWait, "ingest budget")
	defer cancel()
	if err := part.Acquire(ctx, size); err != nil {
		return nil, fmt.Errorf("%w: %w", errBusy, context.Cause(ctx))
	}
	return sync.OnceFunc(func() { part.Release(size) }), nil
}

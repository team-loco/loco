package dnsrecords

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// Args is the job that publishes the DNS records, on its interval and after a cluster's report changes.
type Args struct{}

func (Args) Kind() string { return "dns_records" }

// queueMaxAttempts bounds the retries of a failed run; the next interval runs it again.
const queueMaxAttempts = 3

// insertOpts queues no second run while one waits or runs. A change that lands after a running run read the
// clusters waits for the next interval.
var insertOpts = river.InsertOpts{
	MaxAttempts: queueMaxAttempts,
	UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{
		rivertype.JobStateAvailable,
		rivertype.JobStatePending,
		rivertype.JobStateRetryable,
		rivertype.JobStateRunning,
		rivertype.JobStateScheduled,
	}},
}

// Queue asks for a run soon after a cluster's report changes; a nil Queue, while publishing is off, asks
// for nothing.
type Queue struct {
	jobs *river.Client[pgx.Tx]
	opts river.InsertOpts
}

// NewQueue queues the runs in queue, the one the periodic runs use.
func NewQueue(jobs *river.Client[pgx.Tx], queue string) *Queue {
	opts := insertOpts
	opts.Queue = queue
	return &Queue{jobs: jobs, opts: opts}
}

func (q *Queue) Enqueue(ctx context.Context) error {
	if q == nil {
		return nil
	}
	if _, err := q.jobs.Insert(ctx, Args{}, &q.opts); err != nil {
		return fmt.Errorf("queue a DNS records run: %w", err)
	}
	return nil
}

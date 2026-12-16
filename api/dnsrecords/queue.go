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
}

func NewQueue(jobs *river.Client[pgx.Tx]) *Queue {
	return &Queue{jobs: jobs}
}

func (q *Queue) Enqueue(ctx context.Context) error {
	if q == nil {
		return nil
	}
	if _, err := q.jobs.Insert(ctx, Args{}, &insertOpts); err != nil {
		return fmt.Errorf("queue a DNS records run: %w", err)
	}
	return nil
}

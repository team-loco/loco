// Package purge queues and runs the jobs that delete a deleted resource's, workspace's or
// organization's telemetry through the observability proxy.
package purge

import (
	"context"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	telemetryv1 "github.com/team-loco/loco/gen/go/loco/telemetry/v1"
	"github.com/team-loco/loco/gen/go/loco/telemetry/v1/telemetryv1connect"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/ingesttoken"
)

const (
	authorizationHeader = "Authorization"
	// tokenLifetime covers one purge call; each call signs a new token.
	tokenLifetime = time.Minute
)

// Args names the scope a job purges: an organization, a workspace, a resource of a workspace, or
// deleted buckets by their S3 names.
type Args struct {
	OrganizationID uuid.UUID `json:"organization_id,omitzero"`
	WorkspaceID    uuid.UUID `json:"workspace_id,omitzero"`
	ResourceID     uuid.UUID `json:"resource_id,omitzero"`
	BucketNames    []string  `json:"bucket_names,omitempty"`
}

func (Args) Kind() string { return "telemetry_purge" }

func Resource(workspaceID, resourceID uuid.UUID) Args {
	return Args{WorkspaceID: workspaceID, ResourceID: resourceID}
}

func Workspace(workspaceID uuid.UUID) Args {
	return Args{WorkspaceID: workspaceID}
}

func Org(orgID uuid.UUID) Args {
	return Args{OrganizationID: orgID}
}

// maxBucketsPerPurge is the most bucket names one purge request takes.
const maxBucketsPerPurge = 1000

// Buckets purges the telemetry of deleted buckets, which no workspace or resource scope reaches:
// one job per maxBucketsPerPurge names.
func Buckets(names []string) []Args {
	var jobs []Args
	for chunk := range slices.Chunk(names, maxBucketsPerPurge) {
		jobs = append(jobs, Args{BucketNames: chunk})
	}
	return jobs
}

func (a Args) request() *telemetryv1.PurgeRequest {
	switch {
	case len(a.BucketNames) > 0:
		return &telemetryv1.PurgeRequest{Scope: &telemetryv1.PurgeRequest_Buckets{
			Buckets: &telemetryv1.BucketScope{Names: a.BucketNames},
		}}
	case a.ResourceID != uuid.Nil:
		return &telemetryv1.PurgeRequest{Scope: &telemetryv1.PurgeRequest_Resource{Resource: &telemetryv1.ResourceScope{
			WorkspaceId: a.WorkspaceID.String(), ResourceId: a.ResourceID.String(),
		}}}
	case a.WorkspaceID != uuid.Nil:
		return &telemetryv1.PurgeRequest{
			Scope: &telemetryv1.PurgeRequest_WorkspaceId{WorkspaceId: a.WorkspaceID.String()},
		}
	default:
		return &telemetryv1.PurgeRequest{
			Scope: &telemetryv1.PurgeRequest_OrganizationId{OrganizationId: a.OrganizationID.String()},
		}
	}
}

// Queue inserts purge jobs.
type Queue struct {
	client *river.Client[pgx.Tx]
	delay  time.Duration
}

// NewQueue returns a queue whose purges run delay after they are queued.
func NewQueue(client *river.Client[pgx.Tx], delay time.Duration) *Queue {
	return &Queue{client: client, delay: delay}
}

// Enqueue inserts in tx a purge that runs after the queue's delay, once every record the
// observability proxy admitted before it learned of the delete has reached ClickHouse. A nil Queue, which an API
// without an observability proxy has, inserts nothing.
func (q *Queue) Enqueue(ctx context.Context, tx pgx.Tx, args Args) error {
	if q == nil {
		return nil
	}
	_, err := q.client.InsertTx(ctx, tx, args, &river.InsertOpts{ScheduledAt: time.Now().Add(q.delay)})
	if err != nil {
		return fmt.Errorf("queue telemetry purge: %w", err)
	}
	return nil
}

// Worker runs a purge job by calling the observability proxy with a fresh purge token. River
// retries a failed call with its backoff.
type Worker struct {
	river.WorkerDefaults[Args]

	proxy  telemetryv1connect.TelemetryServiceClient
	signer ingesttoken.Signer
}

func NewWorker(proxy telemetryv1connect.TelemetryServiceClient, signer ingesttoken.Signer) *Worker {
	return &Worker{proxy: proxy, signer: signer}
}

func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	token, _, err := ingesttoken.SignPurge(ctx, w.signer, time.Now(), tokenLifetime)
	if err != nil {
		return err
	}
	ctx, info := connect.NewClientContext(ctx)
	info.RequestHeader().Set(authorizationHeader, bearer.Header(token))
	if _, err = w.proxy.Purge(ctx, job.Args.request()); err != nil {
		return fmt.Errorf("purge telemetry: %w", err)
	}
	return nil
}

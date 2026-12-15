package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/internal/tracespan"
	"go.opentelemetry.io/otel/attribute"
)

// Operational event types.
const (
	ResourceDegraded     = "resource.degraded"
	ResourceRecovered    = "resource.recovered"
	ResourcePartial      = "resource.partial_transferred"
	ResourceDeleted      = "resource.deleted"
	DeploymentCreated    = "deployment.created"
	DeploymentReady      = "deployment.ready"
	DeploymentFailed     = "deployment.failed"
	DeploymentCrashed    = "deployment.crashed"
	DeploymentCanceled   = "deployment.canceled"
	BuildCreated         = "build.created"
	BuildStarted         = "build.started"
	BuildSucceeded       = "build.succeeded"
	BuildFailed          = "build.failed"
	BuildCanceled        = "build.canceled"
	ClusterSilent        = "cluster.silent"
	ClusterRecovered     = "cluster.recovered"
	ClusterHealthChanged = "cluster.health_changed"
	JobRunFailed         = "job.run.failed"
	JobRunMissed         = "job.run.missed"
	AlertFiring          = "alert.firing"
	AlertResolved        = "alert.resolved"
)

// Known reports whether typ is an operational event type.
func Known(typ string) bool {
	_, ok := labels[typ]
	return ok
}

// Names lists every operational event type.
func Names() []string {
	return slices.Collect(maps.Keys(labels))
}

// Title is the dashboard's label for an event of type typ that names region; a type without a label shows itself.
func Title(typ, region string) string {
	l, ok := labels[typ]
	if !ok {
		return typ
	}
	if l.inRegion && region != "" {
		return l.name + " in " + region
	}
	return l.name
}

// label is the dashboard's name for an event type; inRegion appends the region the event names.
type label struct {
	name     string
	inRegion bool
}

// labels holds every operational event type with the dashboard's label for it.
var labels = map[string]label{
	ResourceDegraded:     {name: "Degraded", inRegion: true},
	ResourceRecovered:    {name: "Recovered", inRegion: true},
	ResourcePartial:      {name: "Moved to another partial"},
	ResourceDeleted:      {name: "Deleted"},
	DeploymentCreated:    {name: "Deploy created"},
	DeploymentReady:      {name: "Deploy ready", inRegion: true},
	DeploymentFailed:     {name: "Deploy failed", inRegion: true},
	DeploymentCrashed:    {name: "Deploy crashed", inRegion: true},
	DeploymentCanceled:   {name: "Deploy canceled"},
	BuildCreated:         {name: "Build queued"},
	BuildStarted:         {name: "Build started"},
	BuildSucceeded:       {name: "Build succeeded"},
	BuildFailed:          {name: "Build failed"},
	BuildCanceled:        {name: "Build canceled"},
	ClusterSilent:        {name: "Cluster silent"},
	ClusterRecovered:     {name: "Cluster recovered"},
	ClusterHealthChanged: {name: "Cluster health changed"},
	JobRunFailed:         {name: "Job run failed", inRegion: true},
	JobRunMissed:         {name: "Job run missed", inRegion: true},
	AlertFiring:          {name: "Alert firing"},
	AlertResolved:        {name: "Alert resolved"},
}

const (
	retentionSpan    = "events.retention"
	deletedAttribute = "loco.events.deleted"

	// Each batch is one statement and must finish within the statement timeout.
	retentionBatchSize = 5000
)

// Sources of an installation role, recorded as FieldSource.
const (
	SourceConfig = "config"
	SourceGrant  = "grant"
)

// Machine-readable causes of build.failed, recorded as FieldReason.
const (
	BuildFailureUploadExpired  = "source_upload_expired"
	BuildFailureSourceDownload = "source_download_failed"
	BuildFailurePushRefused    = "push_refused"
	BuildFailureBuild          = "build_failed"
)

const (
	SubjectUser        = "user"
	SubjectOrg         = "organization"
	SubjectWorkspace   = "workspace"
	SubjectEnvironment = "environment"
	SubjectResource    = "resource"
	SubjectDeployment  = "deployment"
	SubjectBuild       = "build"
	SubjectDomain      = "domain"
	SubjectToken       = "token"
	SubjectCluster     = "cluster"
	SubjectWebhook     = "webhook"
	SubjectInvitation  = "invitation"
	SubjectJobRun      = "job_run"
	SubjectAlert       = "alert"
)

const (
	FieldName          = "name"
	FieldDescription   = "description"
	FieldDomain        = "domain"
	FieldResourceID    = "resourceId"
	FieldDeploymentID  = "deploymentId"
	FieldBuildID       = "buildId"
	FieldImageDigest   = "imageDigest"
	FieldMessage       = "message"
	FieldPartial       = "partial"
	FieldFrom          = "from"
	FieldPaths         = "paths"
	FieldNames         = "names"
	FieldRevision      = "revision"
	FieldKekID         = "kekId"
	FieldEnvironmentID = "environmentId"
	FieldNewDEK        = "newDek"
	FieldReason        = "reason"
	FieldPlacementID   = "placementId"
	FieldRegion        = "region"
	FieldRegions       = "regions"
	FieldEmail         = "email"
	FieldOrgName       = "org_name"
	FieldInviterName   = "inviter_name"
	FieldInviterEmail  = "inviter_email"
	FieldResourceName  = "resource_name"
	FieldExpiresAt     = "expires_at"
	FieldLink          = "link"
	FieldScopes        = "scopes"
	FieldSourceSize    = "sourceSize"
	FieldClusterID     = "clusterId"
	FieldSuperseded    = "superseded"
	FieldSupersededBy  = "supersededBy"
	FieldReverted      = "regionsReverted"
	FieldKept          = "regionsKept"
	FieldRollbacks     = "rollbackDeploymentIds"
	FieldFlow          = "flow"
	FieldIssuer        = "issuer"
	FieldSubject       = "subject"
	FieldIdentity      = "identity"
	FieldSource        = "source"
	FieldRole          = "role"
	FieldDomainSource  = "domainSource"
	FieldEntityType    = "entityType"
	FieldEntityID      = "entityId"
	FieldReplicas      = "replicas"
	FieldCPU           = "cpu"
	FieldMemory        = "memory"
	FieldOld           = "old"
	FieldNew           = "new"
	FieldRestarts      = "restarts"
	FieldMaxRestarts   = "maxRestarts"
	FieldExitCode      = "exitCode"
	FieldDetail        = "detail"
	FieldSilentSeconds = "silentSeconds"
	FieldDeleted       = "deleted"
	FieldKeep          = "keep"
	FieldTrigger       = "trigger"
	FieldRunID         = "runId"
	FieldOutcome       = "outcome"
	FieldScheduledAt   = "scheduledAt"
	FieldTo            = "to"
	FieldCount         = "count"
	FieldGitHubLogin   = "githubLogin"
	FieldCommit        = "commit"
)

// Producer is the component that observed an event: an agent, builder or controller with its
// cluster's ID, or the API or the scheduler.
type Producer struct {
	Type genDb.ProducerType
	ID   *uuid.UUID
}

type producerKey struct{}

// WithProducer makes p the producer of the events recorded under ctx that name none.
func WithProducer(ctx context.Context, p Producer) context.Context {
	return context.WithValue(ctx, producerKey{}, p)
}

// Observation is one operational event. Its producer is Producer, or the producer of the context,
// or the API.
type Observation struct {
	Type          string
	Producer      *Producer
	OrgID         *uuid.UUID
	WorkspaceID   *uuid.UUID
	ResourceID    *uuid.UUID
	EnvironmentID *uuid.UUID
	DeploymentID  *uuid.UUID
	SubjectType   string
	SubjectID     *uuid.UUID
	// Reason is a machine-readable cause; Message is the producer's own text, as reported.
	Reason  string
	Message string
	// OccurredAt is when the producer observed it; zero means when it is recorded.
	OccurredAt time.Time
	Data       map[string]any
}

// Observe records ev in the caller's transaction.
func Observe(ctx context.Context, q genDb.Querier, ev Observation) error {
	if !Known(ev.Type) {
		return fmt.Errorf("event type %q is not an operational event type", ev.Type)
	}
	if ev.ResourceID == nil && ev.SubjectType == SubjectResource {
		ev.ResourceID = ev.SubjectID
	}
	if ev.DeploymentID == nil && ev.SubjectType == SubjectDeployment {
		ev.DeploymentID = ev.SubjectID
	}
	if ev.WorkspaceID == nil && ev.ResourceID != nil {
		res, err := q.GetResourceByID(ctx, *ev.ResourceID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("look up event resource: %w", err)
		}
		if err == nil {
			ev.WorkspaceID = &res.WorkspaceID
		}
	}
	if ev.OrgID == nil && ev.WorkspaceID != nil {
		orgID, err := q.GetOrganizationIDByWorkspaceID(ctx, *ev.WorkspaceID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("look up event workspace: %w", err)
		}
		if err == nil {
			ev.OrgID = &orgID
		}
	}
	data := ev.Data
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encode event data: %w", err)
	}
	producer := Producer{Type: genDb.ProducerTypeApi}
	if from, ok := ctx.Value(producerKey{}).(Producer); ok {
		producer = from
	}
	if ev.Producer != nil {
		producer = *ev.Producer
	}
	params := genDb.InsertEventParams{
		Type:          ev.Type,
		OrgID:         ev.OrgID,
		WorkspaceID:   ev.WorkspaceID,
		ResourceID:    ev.ResourceID,
		EnvironmentID: ev.EnvironmentID,
		DeploymentID:  ev.DeploymentID,
		ProducerType:  producer.Type,
		ProducerID:    producer.ID,
		SubjectID:     ev.SubjectID,
		Reason:        ev.Reason,
		Message:       ev.Message,
		Data:          raw,
		Traceparent:   tracing.Origin(ctx),
	}
	if !ev.OccurredAt.IsZero() {
		params.OccurredAt = &ev.OccurredAt
	}
	if ev.SubjectType != "" {
		params.SubjectType = &ev.SubjectType
	}
	if request, ok := reqctx.RequestFrom(ctx); ok && request.ID != "" {
		params.RequestID = &request.ID
	}
	if _, err := q.InsertEvent(ctx, params); err != nil {
		return fmt.Errorf("insert event: %w", err)
	}
	return nil
}

// DeleteExpired deletes the events recorded longer than keep ago, in batches.
func DeleteExpired(ctx context.Context, q genDb.Querier, keep time.Duration) error {
	ctx, span := tracing.Start(ctx, retentionSpan)
	cutoff := time.Now().Add(-keep)
	var deleted int64
	var err error
	for {
		var batch int64
		batch, err = q.DeleteEventsBefore(ctx, genDb.DeleteEventsBeforeParams{
			Cutoff:    cutoff,
			BatchSize: retentionBatchSize,
		})
		deleted += batch
		if err != nil || batch < retentionBatchSize {
			break
		}
	}
	span.SetAttributes(attribute.Int64(deletedAttribute, deleted))
	tracespan.End(span, err)
	if err != nil {
		return fmt.Errorf("delete expired events: %w", err)
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "deleted expired events", "count", deleted)
	}
	return nil
}

// ObserveBuild records an observation about a build of the resource, with the build's environment
// and subject filled in. build.failed also names the resource.
func ObserveBuild(ctx context.Context, q genDb.Querier, buildID, resourceID uuid.UUID, o Observation) error {
	build, err := q.GetBuildEventContext(ctx, buildID)
	if err != nil {
		return fmt.Errorf("get build event context: %w", err)
	}
	if o.Data == nil {
		o.Data = map[string]any{}
	}
	o.Data[FieldBuildID] = buildID.String()
	o.Data[FieldResourceID] = resourceID.String()
	if o.Type == BuildFailed {
		o.Data[FieldResourceName] = build.ResourceName
	}
	o.EnvironmentID = build.OriginEnvironmentID
	o.ResourceID = new(resourceID)
	o.SubjectType = SubjectBuild
	o.SubjectID = new(buildID)
	return Observe(ctx, q, o)
}

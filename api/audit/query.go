package audit

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/follow"
	genDb "github.com/team-loco/loco/api/gen/db"
)

// Query selects audit records within optional scope and time bounds: an organization's, or with
// no OrgID every record, or with InstallationOnly the ones that belong to no organization.
type Query struct {
	OrgID            uuid.UUID
	InstallationOnly bool
	WorkspaceID      *uuid.UUID
	ResourceID       *uuid.UUID
	EnvironmentID    *uuid.UUID
	// ActorID keeps the records of one principal; ActorType, when set, those of principals of one type.
	ActorID   *uuid.UUID
	ActorType string
	// RequestID keeps the records of one request; TargetID those about one target.
	RequestID  string
	TargetID   *uuid.UUID
	Start, End *time.Time
	// BeforeSeq, when positive, selects records with a lower seq.
	BeforeSeq     int64
	AfterPosition *int64
	Stream        bool
	// Seqs, when set, keeps the records with these seqs.
	Seqs []int64
	// Actions, when set, keeps records of these actions.
	Actions []string
	Limit   int32
}

// StreamKey is the routing key events.Publish notifies for every record q selects: its resource or
// organization, or the nil UUID for a query across organizations. A workspace query also selects its
// organization's own records, so it routes by organization.
func (q Query) StreamKey() uuid.UUID {
	if q.ResourceID != nil {
		return *q.ResourceID
	}
	return q.OrgID
}

// Entry is a stored audit record and the name of its organization: the organization's name, or the
// name a record about a deleted organization holds.
type Entry = genDb.ListAuditRecordsRow

// List reads the records q selects, newest first, or in stream order.
func List(ctx context.Context, queries genDb.Querier, q Query) ([]Entry, error) {
	params := q.params()
	if !q.Stream {
		return queries.ListAuditRecords(ctx, params)
	}
	rows, err := queries.StreamAuditRecords(ctx, genDb.StreamAuditRecordsParams(params))
	entries := make([]Entry, len(rows))
	for i, row := range rows {
		entries[i] = Entry(row)
	}
	return entries, err
}

// Count counts the records q selects, at most q.Limit of them.
func Count(ctx context.Context, queries genDb.Querier, q Query) (int64, error) {
	return queries.CountAuditRecords(ctx, genDb.CountAuditRecordsParams(q.params()))
}

// Follow is q's scope for package follow. It leaves out q's conditions that are not an organization, workspace,
// environment or resource.
func (q Query) Follow() follow.Scope {
	return follow.Scope{
		Table: follow.AuditLog, OrgID: q.OrgID, InstallationOnly: q.InstallationOnly, WorkspaceID: q.WorkspaceID,
		ResourceID: q.ResourceID, EnvironmentID: q.EnvironmentID,
	}
}

// params are the arguments the audit queries share; each query converts them to its own parameter type.
func (q Query) params() genDb.ListAuditRecordsParams {
	params := genDb.ListAuditRecordsParams{
		InstallationOnly: q.InstallationOnly, Actions: q.Actions, WorkspaceID: q.WorkspaceID,
		ResourceID: q.ResourceID, EnvironmentID: q.EnvironmentID, ActorID: q.ActorID,
		TargetID: q.TargetID, StartTime: q.Start, EndTime: q.End, AfterPosition: q.AfterPosition, Seqs: q.Seqs,
		RowLimit: q.Limit,
	}
	if q.OrgID != uuid.Nil {
		params.OrgID = &q.OrgID
	}
	if q.ActorType != "" {
		params.ActorType = &q.ActorType
	}
	if q.RequestID != "" {
		params.RequestID = &q.RequestID
	}
	if q.BeforeSeq > 0 {
		params.BeforeSeq = &q.BeforeSeq
	}
	if params.Actions == nil {
		// The filter reads a null array as matching nothing.
		params.Actions = []string{}
	}
	return params
}

package audit

import (
	"context"
	"time"

	"github.com/google/uuid"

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
	ActorID    *uuid.UUID
	ActorType  string
	Start, End *time.Time
	// BeforeSeq, when positive, selects records with a lower seq.
	BeforeSeq     int64
	AfterPosition *int64
	Stream        bool
	// Actions, when set, keeps records of these actions.
	Actions []string
	Limit   int32
}

// Entry is a stored audit record and the name of its organization.
type Entry struct {
	genDb.AuditLog
	// OrgName is the organization's name, or the name a record about a deleted organization holds.
	OrgName string
}

// Facet is the records per value of one key.
type Facet struct {
	Key, Value string
	Count      int64
}

// List reads the records q selects, newest first, or in stream order.
func List(ctx context.Context, queries genDb.Querier, q Query) ([]Entry, error) {
	if q.Stream {
		rows, err := queries.StreamAuditRecords(ctx, genDb.StreamAuditRecordsParams{
			OrgID: q.orgID(), InstallationOnly: q.InstallationOnly, Actions: q.actions(),
			WorkspaceID: q.WorkspaceID, ResourceID: q.ResourceID, EnvironmentID: q.EnvironmentID,
			ActorID: q.ActorID, ActorType: q.actorType(), StartTime: q.Start, EndTime: q.End,
			AfterPosition: q.AfterPosition, RowLimit: q.Limit,
		})
		entries := make([]Entry, len(rows))
		for i, row := range rows {
			entries[i] = Entry{AuditLog: row.AuditLog, OrgName: row.OrgName}
		}
		return entries, err
	}
	rows, err := queries.ListAuditRecords(ctx, genDb.ListAuditRecordsParams{
		OrgID: q.orgID(), InstallationOnly: q.InstallationOnly, Actions: q.actions(),
		WorkspaceID: q.WorkspaceID, ResourceID: q.ResourceID, EnvironmentID: q.EnvironmentID,
		ActorID: q.ActorID, ActorType: q.actorType(), StartTime: q.Start, EndTime: q.End,
		AfterPosition: q.AfterPosition, BeforeSeq: q.beforeSeq(), RowLimit: q.Limit,
	})
	entries := make([]Entry, len(rows))
	for i, row := range rows {
		entries[i] = Entry{AuditLog: row.AuditLog, OrgName: row.OrgName}
	}
	return entries, err
}

// Count counts the records q selects, at most q.Limit of them.
func Count(ctx context.Context, queries genDb.Querier, q Query) (int64, error) {
	return queries.CountAuditRecords(ctx, genDb.CountAuditRecordsParams{
		OrgID: q.orgID(), InstallationOnly: q.InstallationOnly, Actions: q.actions(),
		WorkspaceID: q.WorkspaceID, ResourceID: q.ResourceID, EnvironmentID: q.EnvironmentID,
		ActorID: q.ActorID, ActorType: q.actorType(), StartTime: q.Start, EndTime: q.End,
		AfterPosition: q.AfterPosition, RowLimit: q.Limit,
	})
}

// Facets counts each facet key's values over the newest q.Limit records q selects.
func Facets(ctx context.Context, queries genDb.Querier, q Query) ([]Facet, error) {
	rows, err := queries.CountAuditFacets(ctx, genDb.CountAuditFacetsParams{
		OrgID: q.orgID(), InstallationOnly: q.InstallationOnly, Actions: q.actions(),
		WorkspaceID: q.WorkspaceID, ResourceID: q.ResourceID, EnvironmentID: q.EnvironmentID,
		ActorID: q.ActorID, ActorType: q.actorType(), StartTime: q.Start, EndTime: q.End,
		AfterPosition: q.AfterPosition, RowLimit: q.Limit,
	})
	facets := make([]Facet, len(rows))
	for i, row := range rows {
		facets[i] = Facet{Key: row.Key, Value: row.Value, Count: row.Records}
	}
	return facets, err
}

func (q Query) orgID() *uuid.UUID {
	if q.OrgID == uuid.Nil {
		return nil
	}
	return &q.OrgID
}

// actions is never nil: the query reads a null array as matching nothing.
func (q Query) actions() []string {
	if q.Actions == nil {
		return []string{}
	}
	return q.Actions
}

func (q Query) actorType() *string {
	if q.ActorType == "" {
		return nil
	}
	return &q.ActorType
}

func (q Query) beforeSeq() *int64 {
	if q.BeforeSeq <= 0 {
		return nil
	}
	return &q.BeforeSeq
}

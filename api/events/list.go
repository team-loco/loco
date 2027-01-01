package events

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/follow"
	genDb "github.com/team-loco/loco/api/gen/db"
)

// Query selects events within optional scope and time bounds: an organization's, or with no
// OrgID every event, or with InstallationOnly the ones that belong to no organization.
type Query struct {
	OrgID            uuid.UUID
	InstallationOnly bool
	WorkspaceID      *uuid.UUID
	ResourceID       *uuid.UUID
	// ResourceIDs, when set, keeps events of these resources.
	ResourceIDs []uuid.UUID
	// ResourcesOnly keeps events of resources currently in the event's workspace.
	ResourcesOnly bool
	EnvironmentID *uuid.UUID
	// DeploymentID keeps the events of a deployment and, with BuildID, those about the build it deploys.
	DeploymentID *uuid.UUID
	BuildID      *uuid.UUID
	Start, End   *time.Time
	// BeforeSeq, when positive, selects events with a lower seq.
	BeforeSeq int64
	// Seqs, when set, keeps the events with these seqs.
	Seqs []int64
	// Types, when set, keeps events of these types.
	Types  []string
	Filter Filter
	Limit  int32
}

// Filter keeps the events whose value for each key set is one of that key's values; an unset key keeps
// every event. Resources are resource names.
type Filter struct {
	Types, Severities, Regions, Reasons, Producers, Resources []string
	// RequestID keeps the events of one request; empty keeps every event.
	RequestID string
}

// Entry is a stored event with the dashboard's labels for it.
type Entry struct {
	genDb.Event
	// Title, Severity and Region are the dashboard's labels for the event, from Title,
	// event_severity and event_region.
	Title    string
	Severity string
	Region   string
	// OrgName is the organization's name; empty when it is deleted or the event belongs to none.
	OrgName string
	// ResourceName and ResourceSlug are the resource's current ones; empty when it is deleted or the event has none.
	ResourceName, ResourceSlug string
	// Initiator is the audit_principals principal that requested the build or deployment the
	// event is about; nil for other events and for pruned builds and deployments.
	Initiator []byte
}

// List reads the events q selects, newest first.
func List(ctx context.Context, db genDb.DBTX, q Query) ([]Entry, error) {
	rows, err := genDb.New(db).ListEvents(ctx, q.params())
	if err != nil {
		return nil, err
	}
	out := make([]Entry, len(rows))
	for i, r := range rows {
		out[i] = Entry{
			genDb.Event{
				Seq: r.Seq, ID: r.ID, Type: r.Type, OrgID: r.OrgID,
				WorkspaceID: r.WorkspaceID, ResourceID: r.ResourceID, EnvironmentID: r.EnvironmentID,
				DeploymentID: r.DeploymentID, ProducerType: r.ProducerType, ProducerID: r.ProducerID,
				SubjectType: r.SubjectType, SubjectID: r.SubjectID, Reason: r.Reason, Message: r.Message,
				RequestID: r.RequestID, Traceparent: r.Traceparent, Data: r.Data, OccurredAt: r.OccurredAt,
				RecordedAt: r.RecordedAt,
			},
			Title(r.Type, r.Region), r.Severity, r.Region, r.OrgName, r.ResourceName, r.ResourceSlug, r.Initiator,
		}
	}
	return out, nil
}

// Count counts the events q selects, at most q.Limit of them.
func Count(ctx context.Context, db genDb.DBTX, q Query) (int64, error) {
	return genDb.New(db).CountEvents(ctx, genDb.CountEventsParams(q.params()))
}

// Follow is q's scope for package follow. It leaves out q's conditions that are not an organization, workspace,
// environment or resource.
func (q Query) Follow() follow.Scope {
	return follow.Scope{
		Table: follow.Events, OrgID: q.OrgID, InstallationOnly: q.InstallationOnly, WorkspaceID: q.WorkspaceID,
		ResourceID: q.ResourceID, ResourceIDs: q.ResourceIDs, EnvironmentID: q.EnvironmentID,
	}
}

func (q Query) params() genDb.ListEventsParams {
	p := genDb.ListEventsParams{
		Types:         q.Types,
		WorkspaceID:   q.WorkspaceID,
		ResourceID:    q.ResourceID,
		ResourceIds:   q.ResourceIDs,
		ResourcesOnly: q.ResourcesOnly,
		EnvironmentID: q.EnvironmentID,
		DeploymentID:  q.DeploymentID,
		StartTime:     q.Start,
		EndTime:       q.End,
		Seqs:          q.Seqs,
		FilterTypes:   q.Filter.Types,
		Severities:    q.Filter.Severities,
		Regions:       q.Filter.Regions,
		Reasons:       q.Filter.Reasons,
		Producers:     q.Filter.Producers,
		Resources:     q.Filter.Resources,
		RowLimit:      q.Limit,
	}
	if q.Filter.RequestID != "" {
		p.RequestID = &q.Filter.RequestID
	}
	if q.OrgID != uuid.Nil {
		p.OrgID = &q.OrgID
	} else {
		p.InstallationOnly = q.InstallationOnly
	}
	if q.BeforeSeq > 0 {
		p.BeforeSeq = &q.BeforeSeq
	}
	return p
}

// Facet is the events per value of one key.
type Facet struct {
	Key, Value string
	Count      int64
}

// Facets counts each facet key's values over the newest q.Limit events q selects, ignoring q.Filter.
func Facets(ctx context.Context, db genDb.DBTX, q Query) ([]Facet, error) {
	p := q.params()
	rows, err := genDb.New(db).CountEventFacets(ctx, genDb.CountEventFacetsParams{
		OrgID: p.OrgID, InstallationOnly: p.InstallationOnly, Types: p.Types, WorkspaceID: p.WorkspaceID,
		ResourceID: p.ResourceID, ResourceIds: p.ResourceIds, ResourcesOnly: p.ResourcesOnly,
		EnvironmentID: p.EnvironmentID, DeploymentID: p.DeploymentID, StartTime: p.StartTime,
		EndTime: p.EndTime, BeforeSeq: p.BeforeSeq, RowLimit: p.RowLimit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]Facet, len(rows))
	for i, row := range rows {
		out[i] = Facet{Key: row.Key, Value: row.Value, Count: row.Events}
	}
	return out, nil
}

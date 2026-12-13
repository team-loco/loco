package main

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	"google.golang.org/protobuf/types/known/timestamppb"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
)

type fakeAuditService struct {
	auditv1connect.UnimplementedAuditServiceHandler

	api *fakeAPI
}

// ListAudit filters the seeded records like the API does and pages them newest first by offset.
func (s *fakeAuditService) ListAudit(
	ctx context.Context,
	req *auditv1.ListAuditRequest,
) (*auditv1.ListAuditResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: auditv1connect.AuditServiceListAuditProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var matches []*auditv1.AuditRecord
	for _, record := range f.platform.audit {
		if auditMatches(record, req) {
			matches = append(matches, record)
		}
	}
	slices.SortStableFunc(matches, func(a, b *auditv1.AuditRecord) int {
		return b.GetOccurredAt().AsTime().Compare(a.GetOccurredAt().AsTime())
	})
	offset, err := strconv.Atoi(cmp.Or(req.GetPageToken(), "0"))
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	size := int(req.GetPageSize())
	if size == 0 {
		size = len(matches)
	}
	end := min(offset+size, len(matches))
	resp := &auditv1.ListAuditResponse{Records: matches[min(offset, end):end]}
	if end < len(matches) {
		resp.NextPageToken = strconv.Itoa(end)
	}
	return resp, nil
}

func auditMatches(record *auditv1.AuditRecord, req *auditv1.ListAuditRequest) bool {
	at := record.GetOccurredAt().AsTime()
	switch {
	case record.GetOrgId() != req.GetOrgId():
		return false
	case req.GetWorkspaceId() != "" && record.GetWorkspaceId() != "" && record.GetWorkspaceId() != req.GetWorkspaceId():
		return false
	case req.GetResourceId() != "" && record.GetResourceId() != req.GetResourceId():
		return false
	case req.GetActorId() != "" && record.GetPrincipal().GetId() != req.GetActorId():
		return false
	case req.GetActorType() != "" && record.GetPrincipal().GetType() != req.GetActorType():
		return false
	case len(req.GetActions()) > 0 && !slices.Contains(req.GetActions(), record.GetAction()):
		return false
	case req.GetStartTime() != nil && at.Before(req.GetStartTime().AsTime()):
		return false
	case req.GetEndTime() != nil && !at.Before(req.GetEndTime().AsTime()):
		return false
	}
	return true
}

// addFakeAuditRecord handles "fakeapi audit-record <time|Nh-ago> <action> <actor type> <actor name>
// <target type> <target name> [key=value...]".
func addFakeAuditRecord(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) {
	const usage = "fakeapi audit-record <time|ago:DURATION> <action> <actor type> <actor name> " +
		"<target type> <target name> [org-id=|actor-id=|email=|workspace=|service=|outcome=|operator=true]"
	if neg || len(args) < 7 {
		ts.Fatalf("usage: %s", usage)
	}
	var at time.Time
	if ago, ok := strings.CutPrefix(args[1], "ago:"); ok {
		d, err := time.ParseDuration(ago)
		if err != nil {
			ts.Fatalf("fakeapi audit-record: %v", err)
		}
		at = time.Now().Add(-d)
	} else {
		var err error
		if at, err = time.Parse(time.RFC3339, args[1]); err != nil {
			ts.Fatalf("fakeapi audit-record: %v", err)
		}
	}
	record := &auditv1.AuditRecord{
		Action:     args[2],
		Outcome:    "succeeded",
		OrgId:      fakeOrgID,
		Principal:  &auditv1.Principal{Type: args[3], Name: args[4]},
		Target:     &auditv1.Target{Type: args[5], Name: args[6]},
		OccurredAt: timestamppb.New(at),
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	for _, option := range args[7:] {
		key, value, _ := strings.Cut(option, "=")
		switch key {
		case "actor-id":
			record.Principal.Id = value
		case "org-id":
			record.OrgId = value
		case "email":
			record.Principal.Email = value
		case "workspace":
			record.WorkspaceId = value
		case "service":
			id, ok := api.platform.resourceID(value)
			if !ok {
				ts.Fatalf("fakeapi audit-record: unknown service %q", value)
			}
			record.ResourceId = id
		case "outcome":
			record.Outcome = value
		case "operator":
			record.ActedAsOperator = value == "true"
		default:
			ts.Fatalf("usage: %s", usage)
		}
	}
	api.platform.audit = append(api.platform.audit, record)
}

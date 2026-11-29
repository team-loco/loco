package audit_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
)

func TestRecordRejectsNamesOutsideActions(t *testing.T) {
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		Entity: genDb.Entity{Type: genDb.EntityTypeUser, ID: uuid.New()}, ActorID: uuid.New(), UserID: uuid.New(),
	})
	for _, name := range []string{"made.up", events.BuildFailed} {
		a := audit.Action{Name: name}
		if err := audit.Record(ctx, nil, a); err == nil {
			t.Errorf("Record(%q) succeeded", name)
		}
		if err := audit.RecordUser(ctx, nil, uuid.New(), genDb.CredentialTypeSession, a); err == nil {
			t.Errorf("RecordUser(%q) succeeded", name)
		}
		if err := audit.RecordSystem(ctx, nil, a); err == nil {
			t.Errorf("RecordSystem(%q) succeeded", name)
		}
	}
}

func TestDeniedRecordMayCarryAProcedureNameThatDeclaresActions(t *testing.T) {
	procedure := deploymentv1connect.DeploymentServiceCreateDeploymentProcedure
	denied := genDb.InsertAuditRecordParams{
		Action: strings.TrimPrefix(procedure, "/"), Outcome: genDb.AuditOutcomeDenied,
	}
	if !audit.Recordable(denied) {
		t.Errorf("a denied record of %s was rejected", procedure)
	}
	succeeded := denied
	succeeded.Outcome = genDb.AuditOutcomeSucceeded
	if audit.Recordable(succeeded) {
		t.Errorf("a succeeded record named %s was accepted", procedure)
	}
	denied.Action = "made.up"
	if audit.Recordable(denied) {
		t.Error("a denied record of an unknown name was accepted")
	}
}

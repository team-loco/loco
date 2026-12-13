package apps

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

// TestCLIAuditList reads the audit log with the CLI after the workspace's owner creates an environment.
func TestCLIAuditList(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const name, action = "audited", "environment.created"
	if _, err := p.User.Environment.CreateEnvironment(
		t.Context(),
		&environmentv1.CreateEnvironmentRequest{WorkspaceId: w.ID, Name: name},
	); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	out := w.MustLoco(t, dir, "audit", "list", "--workspace", w.ID, "--action", action).Stdout
	if !strings.Contains(out, action) || !strings.Contains(out, name) {
		t.Errorf("audit list lacks the %s record of %s:\n%s", action, name, out)
	}

	var listed auditv1.ListAuditResponse
	raw := w.MustLoco(
		t, dir, "audit", "list", "--workspace", w.ID, "--action", action, "--since", "1h", "-o", "json",
	).Stdout
	if err := protojson.Unmarshal([]byte(raw), &listed); err != nil || len(listed.GetRecords()) == 0 {
		t.Fatalf("audit list -o json=%q: %v", raw, err)
	}
	actor := listed.GetRecords()[0].GetPrincipal().GetId()
	byActor := w.MustLoco(t, dir, "audit", "list", "--workspace", w.ID, "--actor", actor).Stdout
	if !strings.Contains(byActor, action) {
		t.Errorf("audit list --actor %s lacks %s:\n%s", actor, action, byActor)
	}
	none := w.MustLoco(t, dir, "audit", "list", "--workspace", w.ID, "--action", "no.such.action").Stdout
	if !strings.Contains(none, "No audit records match") {
		t.Errorf("audit list for an unknown action:\n%s", none)
	}
}

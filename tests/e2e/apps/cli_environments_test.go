package apps

import (
	"strings"
	"testing"

	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// TestCLIEnvironmentCreateDelete creates environments with the CLI and deletes them, one empty and
// one with a deployment.
func TestCLIEnvironmentCreateDelete(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app, empty, busy = "e2e-cli-env", "scratch", "busy"
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, locofile.File{
		Partial:  app,
		Services: map[string]locofile.Service{app: platform.ImageService(p.PublicImage)},
	})

	for _, name := range []string{empty, busy} {
		w.MustLoco(t, dir, "environment", "create", name)
	}
	if out := w.MustLoco(t, dir, "env", "list").Stdout; !strings.Contains(out, empty) || !strings.Contains(out, busy) {
		t.Fatalf("environment list lacks the created environments:\n%s", out)
	}

	w.MustLoco(t, dir, "deploy", "--env", busy, "--yes", "--wait")
	result := w.Loco(t.Context(), dir, nil, "env", "delete", busy, "--yes")
	// The CLI wraps the server's message.
	refusal := strings.Join(strings.Fields(result.Stderr), " ")
	if result.Err == nil || !strings.Contains(refusal, "1 still deployed there") {
		t.Errorf("deleting an environment with a deployment: err=%v stderr=%q", result.Err, result.Stderr)
	}

	w.MustLoco(t, dir, "env", "delete", empty, "--yes")
	out := w.MustLoco(t, dir, "env", "list").Stdout
	if strings.Contains(out, empty) || !strings.Contains(out, busy) {
		t.Errorf("environment list after deleting %s:\n%s", empty, out)
	}
}

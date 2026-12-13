package apps

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const deploymentsCommand = "deployment"

// TestCLIListsFollowTheEnvironment lists resources, environments and deployments with the CLI in a
// workspace with two environments and a service deployed to one of them.
func TestCLIListsFollowTheEnvironment(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app, preview = "e2e-cli-lists", "preview"
	if _, err := p.User.Environment.CreateEnvironment(
		t.Context(),
		&environmentv1.CreateEnvironmentRequest{WorkspaceId: w.ID, Name: preview},
	); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := locofile.File{
		Partial:  app,
		Services: map[string]locofile.Service{app: platform.ImageService(p.PublicImage)},
	}
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--env", platform.Production, "--yes", "--wait")

	// in runs loco in an environment and returns its standard output.
	in := func(environment string, args ...string) string {
		t.Helper()
		return w.MustLoco(t, dir, append(args, "--env", environment)...).Stdout
	}

	environments := w.MustLoco(t, dir, "environment", "list").Stdout
	for _, name := range []string{platform.Production, preview} {
		if !strings.Contains(environments, name) {
			t.Errorf("environment list lacks %q:\n%s", name, environments)
		}
	}

	for _, command := range []string{"resource", deploymentsCommand} {
		if result := w.Loco(t.Context(), dir, nil, command, "list"); result.Err == nil {
			t.Errorf("loco %s list without --env succeeded in a workspace with two environments", command)
		}
	}

	var resources resourcev1.ListWorkspaceResourcesResponse
	resourceJSON := in(platform.Production, "resource", "list", "-o", "json")
	if err := protojson.Unmarshal([]byte(resourceJSON), &resources); err != nil {
		t.Fatalf("resource list -o json=%q: %v", resourceJSON, err)
	}
	if len(resources.GetResources()) != 1 || resources.GetResources()[0].GetSlug() != app {
		t.Fatalf("resource list=%v, want only %s", resources.GetResources(), app)
	}
	if out := in(platform.Production, "resource", "list", "--status", "healthy"); !strings.Contains(out, app) {
		t.Errorf("resource list --status healthy lacks %s:\n%s", app, out)
	}
	if out := in(preview, "r", "list", "--status", "healthy"); strings.Contains(out, app) {
		t.Errorf("resource list in %s shows %s as healthy:\n%s", preview, app, out)
	}

	var deployments deploymentv1.ListDeploymentsResponse
	listJSON := in(platform.Production, deploymentsCommand, "list", app, "-o", "json")
	if err := protojson.Unmarshal(
		[]byte(listJSON),
		&deployments,
	); err != nil ||
		len(deployments.GetDeployments()) != 1 {
		t.Fatalf("deployments list -o json=%q: %v", listJSON, err)
	}
	id := deployments.GetDeployments()[0].GetId()
	if out := in(preview, deploymentsCommand, "list"); strings.Contains(out, id) {
		t.Errorf("deployments list in %s shows the %s deployment:\n%s", preview, platform.Production, out)
	}
	if out := w.MustLoco(t, dir, deploymentsCommand, "get", id).Stdout; !strings.Contains(out, p.PublicImage) {
		t.Errorf("deployments get lacks the image %s:\n%s", p.PublicImage, out)
	}
}

// TestCLIRedeployAndRollback runs a deployment again, then puts the first one back.
func TestCLIRedeployAndRollback(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-cli-rerun"
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, locofile.File{
		Partial:  app,
		Services: map[string]locofile.Service{app: platform.ImageService(p.PublicImage)},
	})
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")

	var listed deploymentv1.ListDeploymentsResponse
	listJSON := w.MustLoco(t, dir, deploymentsCommand, "list", app, "-o", "json").Stdout
	if err := protojson.Unmarshal([]byte(listJSON), &listed); err != nil || len(listed.GetDeployments()) != 1 {
		t.Fatalf("deployment list -o json=%q: %v", listJSON, err)
	}
	first := listed.GetDeployments()[0].GetId()

	for _, command := range []string{"redeploy", "rollback"} {
		out := w.MustLoco(t, dir, deploymentsCommand, command, first, "--yes", "--wait").Stdout
		id := strings.TrimPrefix(strings.SplitN(out, "\n", 2)[0], "Deployment: ")
		if !strings.HasPrefix(out, "Deployment: ") || id == "" || id == first {
			t.Fatalf("deployment %s printed %q, want a new deployment ID", command, out)
		}
		if !strings.Contains(out, "running") {
			t.Errorf("deployment %s --wait did not follow the deployment to running:\n%s", command, out)
		}
	}
}

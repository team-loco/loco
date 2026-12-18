package apps

import (
	"strings"
	"testing"

	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/internal/locofile"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
	"google.golang.org/protobuf/proto"
)

func TestEnvironmentCopyCarriesSettingsAndSecretsToTheFirstDeploy(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app, secretKey, secretValue = "copied-service", "COPIED_SECRET", "production-copied-secret"
	const stagingEnv = "staging"
	dir := t.TempDir()
	service := platform.ImageService(p.PublicImage)
	service.Env = map[string]string{secretKey: "${{ secrets." + secretKey + " }}"}
	service.Environments = map[string]locofile.Override{platform.Production: {
		Regions: map[string]locofile.Region{p.Region: {CPU: "500m", Memory: "512Mi"}},
	}}
	file := locofile.File{Partial: app, Services: map[string]locofile.Service{app: service}}
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "secret", "set", "--env", platform.Production, secretKey+"="+secretValue)
	w.MustLoco(t, dir, "deploy", "--env", platform.Production, "--yes", "--wait")
	id := w.ResourceID(t, app)
	production := environmentConfiguration(t, id, w.EnvironmentID)

	created, err := p.User.Environment.CreateEnvironment(t.Context(), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: w.ID, Name: "preview", SourceEnvironmentId: new(w.EnvironmentID),
	})
	if err != nil {
		t.Fatal(err)
	}
	preview := created.GetEnvironmentId()
	if copied := environmentConfiguration(t, id, preview); !proto.Equal(copied.GetSpec(), production.GetSpec()) {
		t.Fatalf("preview settings = %v, want production's %v", copied.GetSpec(), production.GetSpec())
	}
	var deployed int
	if err = p.DB.QueryRow(t.Context(), `SELECT count(*) FROM deployment_requests WHERE environment_id = $1`,
		preview).Scan(&deployed); err != nil || deployed != 0 {
		t.Fatalf("creating preview from production made %d deployments: %v", deployed, err)
	}

	staging, err := p.User.Environment.CreateEnvironment(t.Context(), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: w.ID, Name: stagingEnv,
	})
	if err != nil {
		t.Fatal(err)
	}
	stagingID := staging.GetEnvironmentId()
	if _, err = p.User.Environment.AddResource(t.Context(), &environmentv1.AddResourceRequest{
		EnvironmentId: stagingID, ResourceId: id, SourceEnvironmentId: w.EnvironmentID,
	}); err != nil {
		t.Fatal(err)
	}
	if copied := environmentConfiguration(t, id, stagingID); !proto.Equal(copied.GetSpec(), production.GetSpec()) {
		t.Fatalf("staging settings = %v, want production's %v", copied.GetSpec(), production.GetSpec())
	}
	// The first deploy into staging reads the secret the copy brought; nobody set it there.
	w.MustLoco(t, dir, "deploy", "--env", stagingEnv, "--yes", "--wait")
	out, err := p.Kubectl(t.Context(), "-n", p.EnvironmentNamespace(stagingID), "exec",
		"deployment/"+loco.PlacementName(id), "--", "printenv", secretKey)
	if err != nil || strings.TrimSpace(out) != secretValue {
		t.Fatalf("staging %s = %q, want the copied %q: %v", secretKey, out, secretValue, err)
	}
}

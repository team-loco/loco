package apps

import (
	"maps"
	"strings"
	"testing"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// TestStoredVariablesSaveWithoutADeployAndRunOnTheNext saves a service's image and variables where
// nothing runs, checks the save deployed nothing and reads back, then deploys without a spec and
// checks the running app sees the saved variables, a secret reference resolved.
func TestStoredVariablesSaveWithoutADeployAndRunOnTheNext(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app, plainKey, plainValue = "stored-vars", "SAVED_MODE", "from-settings"
	const secretKey, secretValue = "SAVED_SECRET", "stored-secret-value"
	w.MustLoco(t, t.TempDir(), "secret", "set", "--env", platform.Production, secretKey+"="+secretValue)
	created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		EnvironmentId: w.EnvironmentID,
		WorkspaceId:   w.ID,
		Name:          app,
		Type:          resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
			Routing: &resourcev1.RoutingConfig{Port: new(int32(8080))},
			Regions: map[string]*resourcev1.RegionTarget{p.Region: {Enabled: true, MinReplicas: 1, MaxReplicas: 1}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.GetResourceId()
	env := map[string]string{plainKey: plainValue, secretKey: "${{ secrets." + secretKey + " }}"}
	if _, err = p.User.Resource.UpdateResource(t.Context(), &resourcev1.UpdateResourceRequest{
		ResourceId:    id,
		EnvironmentId: w.EnvironmentID,
		RunRevision:   environmentConfiguration(t, id, w.EnvironmentID).GetRunRevision(),
		Run: &resourcev1.RunSettings{
			Build: &deploymentv1.BuildSource{Type: imageBuild, Image: p.PublicImage},
			Env:   env,
		},
	}); err != nil {
		t.Fatalf("save run settings: %v", err)
	}
	var deployed int
	if err = p.DB.QueryRow(t.Context(), `SELECT count(*) FROM deployment_requests WHERE resource_id = $1`, id).
		Scan(&deployed); err != nil || deployed != 0 {
		t.Fatalf("the save made %d deployments: %v", deployed, err)
	}
	stored, err := p.User.Resource.GetResourceEnv(t.Context(), &resourcev1.GetResourceEnvRequest{
		ResourceId: id, EnvironmentId: w.EnvironmentID,
	})
	if err != nil || !maps.Equal(stored.GetEnv(), env) {
		t.Fatalf("GetResourceEnv = %v, %v; want the saved %v", stored.GetEnv(), err, env)
	}

	deployment, err := p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
		ResourceId: id, EnvironmentId: w.EnvironmentID,
	})
	if err != nil {
		t.Fatalf("deploy the stored settings: %v", err)
	}
	waitServing(t, w, app, deployment.GetDeploymentId())
	for key, want := range map[string]string{plainKey: plainValue, secretKey: secretValue} {
		out, execErr := p.Kubectl(t.Context(), "-n", w.Namespace, "exec",
			"deployment/"+loco.PlacementName(id), "--", "printenv", key)
		if execErr != nil || strings.TrimSpace(out) != want {
			t.Fatalf("%s = %q, want %q: %v", key, out, want, execErr)
		}
	}
}

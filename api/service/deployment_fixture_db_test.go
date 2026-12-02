package service

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	genDb "github.com/team-loco/loco/api/gen/db"
)

func TestEvidenceDeploymentPreservesImageAndBuildForRedeploy(t *testing.T) {
	t.Parallel()
	for _, source := range []bool{false, true} {
		name := buildSourceTypeImage
		if source {
			name = buildSourceTypeDockerfile
		}
		t.Run(name, func(t *testing.T) {
			f := newDeployFixture(t)
			seedDeployment(t, f, sameRegionSpec)
			res, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
			if err != nil {
				t.Fatal(err)
			}
			image := "registry.example.test/fixture@" + testImageDigest
			if !source {
				image = "registry.example.test/fixture:fixture"
			}
			buildFields := ""
			if source {
				buildFields = fmt.Sprintf(
					`,"build":{"status":"succeeded","image_digest":%q,"finished_at":"{now}"}`,
					testImageDigest,
				)
			}
			input := fmt.Sprintf(`{
    "state":{"api_url":"unused","users":{"owner":{"id":%q}}},
    "target":{"org":%q,"workspace":%q,"slug":%q,"environments":{"production":%q}},
    "resource":%q,
    "deployment":{
     "environment":"production",
     "spec":{"platform":"linux/amd64","build":{"type":%q,"image":%q},"port":8080,
      "regions":{%q:{"cpu":"100m","memory":"64Mi","minReplicas":1,"maxReplicas":1}}},
     "placements":{%q:{"cluster":%q}}%s
    }
   }`, f.userID, f.organizationID(t), res.WorkspaceID, res.Slug, f.envID,
				f.resourceID, name, image, testRegion, testRegion, f.clusterID, buildFields)
			cmd := exec.CommandContext(t.Context(), "python3", "-c", `
import json, sys
sys.path.insert(0, "../../tests/ui")
import evidence
input = json.load(sys.stdin)
statements = []
def psql(state, sql):
    if sql.startswith("SELECT json_build_object"):
        return json.dumps(input["target"])
    statements.append(sql)
    return ""
evidence.psql = psql
evidence.rpc = lambda *args: {"serviceDefaults": {"failurePolicy": {
    "restartPolicy": "RESTART_POLICY_ON_FAILURE",
    "maxRestarts": 2,
    "deployTimeoutSeconds": 600,
}}}
ids = evidence.seed_deployments(input["state"], input["resource"], [input["deployment"]])
print(json.dumps({"id": ids[0], "sql": statements[0]}))
`)
			cmd.Stdin = strings.NewReader(input)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("seed fixture: %v\n%s", err, output)
			}
			var seeded struct {
				ID  string `json:"id"`
				SQL string `json:"sql"`
			}
			if err = json.Unmarshal(output, &seeded); err != nil {
				t.Fatal(err)
			}
			if _, err = f.pool.Exec(t.Context(), seeded.SQL); err != nil {
				t.Fatal(err)
			}
			view := f.getDeployment(t, seeded.ID)
			build := view.GetSpec().GetService().GetBuild()
			t.Logf(
				"synthetic fixture through GetDeployment: type=%s image=%q build_id=%q",
				name,
				build.GetImage(),
				build.GetBuildId(),
			)
			if build.GetImage() != image {
				t.Fatalf("fixture image=%q, want %q", build.GetImage(), image)
			}
			if source && build.GetBuildId() == "" {
				t.Fatal("fixture build link is empty")
			}
			targets, revision := regionTargets(t, f)
			targets[testRegion].Cpu = "200m"
			if err = updateResourceRegions(t, f, targets, revision); err != nil {
				t.Fatalf("redeploy fixture: %v", err)
			}
			live := f.activeDeployment(t, f.envID)
			t.Logf("fixture UpdateResource redeploy status=%s", live.Status)
			if live.Status != genDb.DeploymentStatusDeploying {
				t.Fatalf("redeploy status=%s", live.Status)
			}
		})
	}
}

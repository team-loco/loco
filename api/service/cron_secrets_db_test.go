package service

import (
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

const (
	oldSecretValue = "value-before-the-edit"
	newSecretValue = "value-after-the-edit"
)

func TestCronRunsReadTheSecretValuesOfTheirVersion(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	provider := newTestKeyProvider(t, "k1")
	server := NewAgentServer(f.pool, f.queries, nil, nil, provider, testHeartbeatInterval, testAgentConfig())
	f.storeSecret(t, provider, databaseURLName, oldSecretValue)
	withSecret := &deploymentv1.CronDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:   secretEnvOf([]string{databaseURLName}),
	}
	f.deployCron(t, withSecret)
	f.storeSecret(t, provider, databaseURLName, newSecretValue)

	f.trigger(t)
	if got := f.sentSecret(t, server); got != oldSecretValue {
		t.Fatalf("Run now after a secret edit sends %q, want the version's %q", got, oldSecretValue)
	}

	first := f.placement(t, f.clusterID).DeploymentID
	f.deployCron(t, withSecret)
	if got := f.sentSecret(t, server); got != newSecretValue {
		t.Fatalf("a new deploy sends %q, want the edited %q", got, newSecretValue)
	}

	f.redeployCron(t, *first, deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK)
	if got := f.sentSecret(t, server); got != oldSecretValue {
		t.Fatalf("a rollback sends %q, want the restored version's %q", got, oldSecretValue)
	}
	f.redeployCron(t, *first, deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY)
	if got := f.sentSecret(t, server); got != newSecretValue {
		t.Fatalf("a redeploy sends %q, want the current %q", got, newSecretValue)
	}
}

func (f *cronJobFixture) redeployCron(t *testing.T, source uuid.UUID, trigger deploymentv1.DeploymentTrigger) {
	t.Helper()
	if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Trigger: trigger, SourceDeploymentId: source.String(),
	}, f.workspaceScopes...); err != nil {
		t.Fatalf("%s: %v", trigger, err)
	}
}

func (f *cronJobFixture) sentSecret(t *testing.T, server *AgentServer) string {
	t.Helper()
	sent := f.sendPending(t, server)
	if len(sent) == 0 {
		t.Fatal("nothing was sent")
	}
	return string(sent[len(sent)-1].GetApply().GetEnvSecret().GetData()[databaseURLName])
}

func TestCronSecretSnapshotsSurviveADataKeyRotation(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	provider := newTestKeyProvider(t, "k1")
	server := NewAgentServer(f.pool, f.queries, nil, nil, provider, testHeartbeatInterval, testAgentConfig())
	f.storeSecret(t, provider, databaseURLName, oldSecretValue)
	f.deployCron(t, &deploymentv1.CronDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:   secretEnvOf([]string{databaseURLName}),
	})
	admin := secretAuthzContext(t, genDb.EntityScope{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeAdmin})
	if _, err := f.secretServer(provider).RewrapEnvironmentKeys(admin, &secretv1.RewrapEnvironmentKeysRequest{
		EnvironmentId: f.envID.String(), NewDek: true,
	}); err != nil {
		t.Fatalf("rotate the data key: %v", err)
	}
	f.trigger(t)
	if got := f.sentSecret(t, server); got != oldSecretValue {
		t.Fatalf("Run now after a data key rotation sends %q, want %q", got, oldSecretValue)
	}
}

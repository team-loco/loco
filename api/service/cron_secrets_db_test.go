package service

import (
	"testing"

	"github.com/google/uuid"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestCronJobSendsTheEnvironmentsCurrentSecretValues(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	provider := newTestKeyProvider(t, "k1")
	server := NewAgentServer(f.pool, f.queries, nil, nil, provider, testHeartbeatInterval, testAgentConfig())
	f.storeSecret(t, provider, databaseURLName, "first")
	f.deployCron(t, &deploymentv1.CronDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:   secretEnvOf([]string{databaseURLName}),
	})
	first := *f.placement(t, f.clusterID).DeploymentID
	if got := f.sentSecret(t, server); got != "first" {
		t.Fatalf("deploy sends %q, want %q", got, "first")
	}

	f.storeSecret(t, provider, databaseURLName, "second")
	f.trigger(t)
	if got := f.sentSecret(t, server); got != "second" {
		t.Fatalf("Run now after a secret edit sends %q, want %q", got, "second")
	}

	f.storeSecret(t, provider, databaseURLName, "third")
	f.updateSettings(t, func(spec *resourcev1.CronSpec) { spec.Schedule = testNightlySchedule })
	if got := f.sentSecret(t, server); got != "third" {
		t.Fatalf("a settings edit after a secret edit sends %q, want %q", got, "third")
	}

	f.deployCron(t, &deploymentv1.CronDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:   secretEnvOf([]string{databaseURLName}),
	})
	f.sendPending(t, server)
	f.storeSecret(t, provider, databaseURLName, "fourth")
	f.redeployCron(t, first, deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK)
	if got := f.sentSecret(t, server); got != "fourth" {
		t.Fatalf("a rollback after a secret edit sends %q, want %q", got, "fourth")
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

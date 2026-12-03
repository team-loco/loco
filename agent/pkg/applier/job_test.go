package applier

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testRunA = "run-a"
	testRunB = "run-b"
)

func jobApplication(t *testing.T, manualRuns, cancels []string) []byte {
	t.Helper()
	return marshalPayload(t, &locoControllerV1.PlacementSpec{
		Type:          locoControllerV1.ResourceTypeJob,
		ResourceID:    testResourceID,
		EnvironmentID: testEnvironmentID,
		JobSpec: &locoControllerV1.JobSpec{
			Container:      locoControllerV1.ContainerSpec{Platform: testPlatform, Image: testImage},
			Schedule:       "*/5 * * * *",
			TimeoutSeconds: 3600,
			ManualRuns:     manualRuns,
			CancelJobUIDs:  cancels,
		},
	})
}

func TestAJobPlacementCarriesItsRunRequestsAndKeepsItsEnvSecret(t *testing.T) {
	ctx := context.Background()
	a := newTestApplier(t)
	first := placement(t, testPlacementID, 2)
	first.Application = jobApplication(t, []string{testRunA, testRunB}, []string{"job-a"})
	first.EnvSecret = &EnvSecret{Revision: 2, Data: map[string][]byte{"TOKEN": []byte("value")}}
	if err := a.ApplyPlacement(ctx, first); err != nil {
		t.Fatalf("apply: %v", err)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	spec := app.Spec.JobSpec
	if spec == nil || !slices.Equal(spec.ManualRuns, []string{testRunA, testRunB}) ||
		!slices.Equal(spec.CancelJobUIDs, []string{"job-a"}) {
		t.Fatalf("job spec = %+v, want both run requests and the cancel", spec)
	}
	if ref := spec.Container.EnvSecretRef; ref == nil || ref.Revision != 2 {
		t.Fatalf("envSecretRef = %+v, want revision 2", ref)
	}
	if err = a.client.Get(
		ctx,
		client.ObjectKey{Namespace: testAgentNamespace, Name: spec.Container.EnvSecretRef.Name},
		&corev1.Secret{},
	); err != nil {
		t.Fatalf("get the env Secret a job Placement references: %v", err)
	}
}

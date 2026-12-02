package applier

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/team-loco/loco/agent/pkg/kube"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testPlacementID = "p1"
	testAppUID      = types.UID("app-uid")
	databaseURLName = "DATABASE_URL"

	writeApplication  = "apply Placement"
	createSecret      = "create Secret"
	updateSecret      = "update Secret"
	deleteSecretWrite = "delete Secret"
)

type writeLog struct {
	writes []string
}

func (w *writeLog) funcs() interceptor.Funcs {
	return interceptor.Funcs{
		Apply: func(
			ctx context.Context,
			c client.WithWatch,
			obj runtime.ApplyConfiguration,
			opts ...client.ApplyOption,
		) error {
			w.writes = append(w.writes, writeApplication)
			return c.Apply(ctx, obj, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*corev1.Secret); ok {
				w.writes = append(w.writes, createSecret)
			}
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			w.writes = append(w.writes, updateSecret)
			return c.Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			w.writes = append(w.writes, deleteSecretWrite)
			return c.Delete(ctx, obj, opts...)
		},
	}
}

func newRecordingApplier(t *testing.T, existing ...client.Object) (*Applier, *writeLog) {
	t.Helper()
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	log := &writeLog{}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(existing...).
		WithInterceptorFuncs(log.funcs()).
		Build()
	return &Applier{
		client:          c,
		namespacePrefix: testNamespacePrefix,
		namespace:       testAgentNamespace,
	}, log
}

func appliedApplication(revision int64, withRef bool) *locoControllerV1.Placement {
	deployment := &locoControllerV1.ServiceDeploymentSpec{
		Platform: testPlatform,
		Image:    testImage,
		Port:     new(int32(8080)),
	}
	if withRef {
		deployment.EnvSecretRef = &locoControllerV1.EnvSecretRef{
			Name:     locoControllerV1.StagedEnvSecretName(testPlacementID),
			Revision: revision,
		}
	}
	return &locoControllerV1.Placement{
		Name:      locoControllerV1.PlacementName(testResourceID),
		Namespace: testNamespace,
		UID:       testAppUID,
		Annotations: map[string]string{
			locoControllerV1.KeyPlacementID:       testPlacementID,
			locoControllerV1.KeyPlacementRevision: strconv.FormatInt(revision, 10),
		},
		Spec: locoControllerV1.PlacementSpec{
			PlacementID:   testPlacementID,
			Type:          testAppType,
			ResourceID:    testResourceID,
			EnvironmentID: testEnvironmentID,
			ServiceSpec:   &locoControllerV1.ServiceSpec{Deployment: deployment},
		},
	}
}

func stagedSecret(revision int64, value string) *corev1.Secret {
	return &corev1.Secret{
		Name:      locoControllerV1.StagedEnvSecretName(testPlacementID),
		Namespace: testAgentNamespace,
		Labels: map[string]string{
			locoControllerV1.KeyPlacementID:       testPlacementID,
			locoControllerV1.KeyPlacementRevision: strconv.FormatInt(revision, 10),
		},
		Data: map[string][]byte{databaseURLName: []byte(value)},
	}
}

func secretPlacement(t *testing.T, revision int64, value string) Placement {
	t.Helper()
	p := placement(t, testPlacementID, revision)
	p.Application = serviceApplication(t)
	p.EnvSecret = &EnvSecret{Revision: revision, Data: map[string][]byte{databaseURLName: []byte(value)}}
	return p
}

func (a *Applier) stagedValue(t *testing.T) (string, string) {
	t.Helper()
	secret, err := a.envSecret(t)
	if err != nil {
		t.Fatalf("get env Secret: %v", err)
	}
	return string(secret.Data[databaseURLName]), secret.Labels[locoControllerV1.KeyPlacementRevision]
}

func TestFirstCreationAppliesThePlacementBeforeItsEnvSecret(t *testing.T) {
	a, log := newRecordingApplier(t)
	if err := a.ApplyPlacement(context.Background(), secretPlacement(t, 1, "v1")); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if want := []string{writeApplication, createSecret}; !slices.Equal(log.writes, want) {
		t.Fatalf("writes = %v, want %v", log.writes, want)
	}
	secret, err := a.envSecret(t)
	if err != nil {
		t.Fatal(err)
	}
	if secret.Namespace != testAgentNamespace || len(secret.OwnerReferences) != 0 {
		t.Fatalf("staged Secret metadata = %+v", secret.ObjectMeta)
	}
	if secret.Labels[locoControllerV1.KeyPlacementID] != testPlacementID {
		t.Fatalf("staged placement = %v", secret.Labels)
	}
}

func TestASecretUpdateStagesValuesBeforeApplyingThePlacement(t *testing.T) {
	a, log := newRecordingApplier(t, appliedApplication(2, true), stagedSecret(2, "v2"))
	if err := a.ApplyPlacement(context.Background(), secretPlacement(t, 4, "v4")); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if want := []string{updateSecret, writeApplication}; !slices.Equal(log.writes, want) {
		t.Fatalf("writes = %v, want %v", log.writes, want)
	}
	if value, revision := a.stagedValue(t); value != "v4" || revision != "4" {
		t.Fatalf("env Secret = %q at revision %s, want v4 at 4", value, revision)
	}
}

func TestAnEnvSecretThatIsNotNewerIsRejectedBeforeAnyWrite(t *testing.T) {
	cases := []struct {
		name     string
		existing []client.Object
		apply    int64
	}{
		{
			name:     "older than the applied Placement",
			existing: []client.Object{appliedApplication(5, true), stagedSecret(5, "v5")},
			apply:    4,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, log := newRecordingApplier(t, tc.existing...)
			err := a.ApplyPlacement(context.Background(), secretPlacement(t, tc.apply, "stale"))
			if !errors.Is(err, ErrStaleRevision) {
				t.Fatalf("apply = %v, want ErrStaleRevision", err)
			}
			if len(log.writes) != 0 {
				t.Fatalf("a stale Apply wrote %v", log.writes)
			}
		})
	}
}

func TestARetryAtTheStagedRevisionSkipsTheSecretWrite(t *testing.T) {
	a, log := newRecordingApplier(t, appliedApplication(2, true), stagedSecret(3, "v3"))
	if err := a.ApplyPlacement(context.Background(), secretPlacement(t, 3, "v3")); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if want := []string{writeApplication}; !slices.Equal(log.writes, want) {
		t.Fatalf("writes = %v, want %v", log.writes, want)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	if ref := app.Spec.ServiceSpec.Deployment.EnvSecretRef; ref == nil || ref.Revision != 3 {
		t.Fatalf("envSecretRef = %+v, want revision 3", ref)
	}
}

func TestAPlacementReferencesItsFirstStagedSecretBeforeTheWrite(t *testing.T) {
	a, log := newRecordingApplier(t, appliedApplication(2, false), stagedSecret(1, "old"))
	if err := a.ApplyPlacement(context.Background(), secretPlacement(t, 3, "v3")); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if want := []string{writeApplication, updateSecret}; !slices.Equal(log.writes, want) {
		t.Fatalf("writes = %v, want %v", log.writes, want)
	}
}

func TestAnEnvSecretAtAnotherRevisionThanTheApplyIsInvalid(t *testing.T) {
	a, log := newRecordingApplier(t)
	p := secretPlacement(t, 3, "v3")
	p.EnvSecret.Revision = 2
	if err := a.ApplyPlacement(context.Background(), p); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("apply = %v, want ErrInvalidPayload", err)
	}
	if len(log.writes) != 0 {
		t.Fatalf("an invalid Apply wrote %v", log.writes)
	}
}

func TestAPlacementWithoutSecretsClearsItsReference(t *testing.T) {
	a, log := newRecordingApplier(t)
	if err := a.ApplyPlacement(t.Context(), secretPlacement(t, 2, "v2")); err != nil {
		t.Fatal(err)
	}
	log.writes = nil
	p := placement(t, testPlacementID, 3)
	p.Application = serviceApplication(t)
	if err := a.ApplyPlacement(context.Background(), p); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if want := []string{writeApplication, deleteSecretWrite}; !slices.Equal(log.writes, want) {
		t.Fatalf("writes = %v, want %v", log.writes, want)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if app.Spec.Container().EnvSecretRef != nil {
		t.Fatalf("Placement kept its Secret reference: %+v", app.Spec.Container().EnvSecretRef)
	}

	var removed corev1.Secret
	if err := a.client.Get(
		t.Context(),
		client.ObjectKey{Namespace: testAgentNamespace, Name: locoControllerV1.StagedEnvSecretName(testPlacementID)},
		&removed,
	); !apierrors.IsNotFound(
		err,
	) {
		t.Fatalf("staged Secret after clearing = %v", err)
	}
}

func TestARetryRepairsTheStagedPlacementLabel(t *testing.T) {
	orphan := stagedSecret(3, "v3")
	orphan.Labels[locoControllerV1.KeyPlacementID] = "different-placement"
	a, log := newRecordingApplier(t, appliedApplication(2, true), orphan)
	if err := a.ApplyPlacement(context.Background(), secretPlacement(t, 3, "v3")); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if want := []string{updateSecret, writeApplication}; !slices.Equal(log.writes, want) {
		t.Fatalf("writes = %v, want %v", log.writes, want)
	}
	secret, err := a.envSecret(t)
	if err != nil {
		t.Fatalf("get env Secret: %v", err)
	}
	if secret.Labels[locoControllerV1.KeyPlacementID] != testPlacementID {
		t.Fatalf("placement label = %v", secret.Labels)
	}
}

func TestAPayloadRefWithoutAnEnvSecretIsCleared(t *testing.T) {
	a, _ := newRecordingApplier(t)
	p := placement(t, testPlacementID, 1)
	p.Application = marshalPayload(t, &locoControllerV1.PlacementSpec{
		Type:          testAppType,
		ResourceID:    testResourceID,
		EnvironmentID: testEnvironmentID,
		ServiceSpec: &locoControllerV1.ServiceSpec{
			Deployment: &locoControllerV1.ServiceDeploymentSpec{
				Platform: testPlatform,
				Image:    testImage,
				Port:     new(int32(8080)),
				EnvSecretRef: &locoControllerV1.EnvSecretRef{
					Name: locoControllerV1.PlacementEnvSecretName(
						&locoControllerV1.PlacementSpec{ResourceID: "other"},
						1,
					),
					Revision: 1,
				},
			},
		},
	})
	if err := a.ApplyPlacement(context.Background(), p); err != nil {
		t.Fatalf("apply: %v", err)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	if ref := app.Spec.ServiceSpec.Deployment.EnvSecretRef; ref != nil {
		t.Fatalf("EnvSecretRef = %+v, want nil", ref)
	}
}

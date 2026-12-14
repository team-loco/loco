package applier

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/team-loco/loco/agent/pkg/kube"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const testPlatform = "linux/amd64"

const (
	testAgentNamespace  = "loco-system"
	testNamespacePrefix = "loco-ws-"
	testNamespace       = testNamespacePrefix + testEnvironmentID
	testResourceID      = "abc"
	testEnvironmentID   = "env-test"
	testAppType         = "SERVICE"
	testImage           = "ghcr.io/team-loco/app:v1"
)

func newTestApplier(t *testing.T, existing ...client.Object) *Applier {
	t.Helper()
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(existing...).
		Build()
	return &Applier{
		client:          c,
		placements:      c,
		namespacePrefix: testNamespacePrefix,
		namespace:       testAgentNamespace,
	}
}

func application(t *testing.T) []byte {
	t.Helper()
	return marshalPayload(
		t,
		&locoControllerV1.PlacementSpec{
			Type:          testAppType,
			ResourceID:    testResourceID,
			EnvironmentID: testEnvironmentID,
		},
	)
}

func serviceApplication(t *testing.T) []byte {
	t.Helper()
	return marshalPayload(t, &locoControllerV1.PlacementSpec{
		Type:          testAppType,
		ResourceID:    testResourceID,
		EnvironmentID: testEnvironmentID,
		ServiceSpec: &locoControllerV1.ServiceSpec{
			Deployment: &locoControllerV1.ServiceDeploymentSpec{
				Platform: testPlatform,
				Image:    testImage,
				Port:     new(int32(8080)),
			},
		},
	})
}

func marshalPayload(t *testing.T, spec *locoControllerV1.PlacementSpec) []byte {
	t.Helper()
	payload, err := json.Marshal(locoControllerV1.PlacementPayload{AppSpec: spec})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return payload
}

func (a *Applier) envSecret(t *testing.T) (*corev1.Secret, error) {
	t.Helper()
	app, err := a.live(t)
	if err != nil {
		return nil, err
	}
	ref := app.Spec.EnvSecretRef()
	if ref == nil {
		return nil, apierrors.NewNotFound(corev1.Resource("secrets"), "")
	}
	secret := &corev1.Secret{}
	key := client.ObjectKey{
		Namespace: testAgentNamespace,
		Name:      ref.Name,
	}
	err = a.client.Get(context.Background(), key, secret)
	return secret, err
}

func TestApplyPlacementStagesItsEnvSecretInTheAgentNamespace(t *testing.T) {
	ctx := context.Background()
	existing := &locoControllerV1.Placement{
		Name:      locoControllerV1.PlacementName(testResourceID),
		Namespace: testNamespace,
		UID:       "app-uid",
		Spec: locoControllerV1.PlacementSpec{
			PlacementID:   testPlacementID,
			Type:          testAppType,
			ResourceID:    testResourceID,
			EnvironmentID: testEnvironmentID,
		},
	}
	a := newTestApplier(t, existing)
	value := []byte("postgres://user:pass@db/app")
	withSecret := placement(t, "p1", 2)
	withSecret.Application = serviceApplication(t)
	withSecret.EnvSecret = &EnvSecret{Revision: 2, Data: map[string][]byte{"DATABASE_URL": value}}

	if err := a.ApplyPlacement(ctx, withSecret); err != nil {
		t.Fatalf("apply with env secret: %v", err)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	ref := app.Spec.ServiceSpec.Deployment.EnvSecretRef
	if ref == nil || ref.Name != "env-p1" || ref.Revision != 2 {
		t.Fatalf("envSecretRef = %+v, want env-p1 at revision 2", ref)
	}
	if app.Spec.ServiceSpec.Deployment.Env != nil {
		t.Fatalf("the Placement carries env values: %v", app.Spec.ServiceSpec.Deployment.Env)
	}
	secret, err := a.envSecret(t)
	if err != nil {
		t.Fatalf("get env Secret: %v", err)
	}
	if string(secret.Data["DATABASE_URL"]) != string(value) {
		t.Fatalf("env Secret data = %v, want DATABASE_URL", secret.Data)
	}
	if secret.Labels[locoControllerV1.KeyPlacementID] != "p1" ||
		secret.Labels[locoControllerV1.KeyPlacementRevision] != "2" {
		t.Fatalf("env Secret labels = %v, want placement p1 at revision 2", secret.Labels)
	}
	if len(secret.OwnerReferences) != 0 || secret.Namespace != testAgentNamespace {
		t.Fatalf("staged Secret metadata = %+v", secret.ObjectMeta)
	}

	withoutSecret := placement(t, "p1", 3)
	withoutSecret.Application = serviceApplication(t)
	if applyErr := a.ApplyPlacement(ctx, withoutSecret); applyErr != nil {
		t.Fatalf("apply without env secret: %v", applyErr)
	}
	if _, getErr := a.envSecret(t); !apierrors.IsNotFound(getErr) {
		t.Fatalf("env Secret after a placement without secrets: err = %v, want not found", getErr)
	}
	app, err = a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	if app.Spec.ServiceSpec.Deployment.EnvSecretRef != nil {
		t.Fatalf("envSecretRef = %+v after a placement without secrets", app.Spec.ServiceSpec.Deployment.EnvSecretRef)
	}
}

func placement(t *testing.T, id string, revision int64) Placement {
	t.Helper()
	return Placement{
		ID:            id,
		EnvironmentID: testEnvironmentID,
		Revision:      revision,
		ResourceID:    testResourceID,
		Application:   application(t),
	}
}

func (a *Applier) live(t *testing.T) (*locoControllerV1.Placement, error) {
	t.Helper()
	app := &locoControllerV1.Placement{}
	key := client.ObjectKey{Namespace: testNamespace, Name: locoControllerV1.PlacementName(testResourceID)}
	err := a.client.Get(context.Background(), key, app)
	return app, err
}

func TestApplyPlacementRecordsRevisionAndRejectsOlderOnes(t *testing.T) {
	ctx := context.Background()
	a := newTestApplier(t)

	if err := a.ApplyPlacement(ctx, placement(t, "p1", 2)); err != nil {
		t.Fatalf("apply revision 2: %v", err)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatalf("get applied Placement: %v", err)
	}
	id, revision, ok := app.Placement()
	if !ok || id != "p1" || revision != 2 {
		t.Fatalf("placement annotations = %q, %d, %v", id, revision, ok)
	}

	err = a.ApplyPlacement(ctx, placement(t, "p1", 1))
	if !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("apply revision 1 after 2: err = %v, want ErrStaleRevision", err)
	}

	err = a.ApplyPlacement(ctx, placement(t, "p1", 2))
	if err != nil {
		t.Fatalf("re-apply revision 2: %v", err)
	}
	err = a.ApplyPlacement(ctx, placement(t, "p1", 3))
	if err != nil {
		t.Fatalf("apply revision 3: %v", err)
	}
	app, err = a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	if _, revision, _ := app.Placement(); revision != 3 {
		t.Fatalf("revision = %d, want 3", revision)
	}
}

func TestApplyPlacementAnnotatesTheTraceOfItsRevision(t *testing.T) {
	ctx := context.Background()
	a := newTestApplier(t)
	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

	traced := placement(t, testPlacementID, 1)
	traced.Traceparent = traceparent
	if err := a.ApplyPlacement(ctx, traced); err != nil {
		t.Fatalf("apply traced revision: %v", err)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	if got := app.Annotations[locoControllerV1.KeyTraceparent]; got != traceparent {
		t.Fatalf("traceparent annotation = %q, want %q", got, traceparent)
	}

	if applyErr := a.ApplyPlacement(ctx, placement(t, testPlacementID, 2)); applyErr != nil {
		t.Fatalf("apply untraced revision: %v", applyErr)
	}
	app, err = a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	if got, ok := app.Annotations[locoControllerV1.KeyTraceparent]; ok {
		t.Fatalf("untraced revision kept traceparent annotation %q", got)
	}
}

func TestDeletePlacementOnlyDeletesItsOwnApplication(t *testing.T) {
	ctx := context.Background()
	a := newTestApplier(t)

	if err := a.ApplyPlacement(ctx, placement(t, "p1", 1)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	other := placement(t, "p0", 9)
	if err := a.DeletePlacement(ctx, other); err != nil {
		t.Fatalf("delete another placement: %v", err)
	}
	if _, err := a.live(t); err != nil {
		t.Fatalf("Placement owned by p1 was deleted for p0: %v", err)
	}

	if err := a.DeletePlacement(ctx, placement(t, "p1", 2)); err != nil && !errors.Is(err, ErrPlacementDeleting) {
		t.Fatalf("delete request = %v, want cleanup pending until the next read", err)
	}
	if _, err := a.live(t); !apierrors.IsNotFound(err) {
		t.Fatalf("Placement still present after delete, err = %v", err)
	}

	if err := a.DeletePlacement(ctx, placement(t, "p1", 2)); err != nil {
		t.Fatalf("delete missing Placement: %v", err)
	}
}

func TestDeletePlacementKeepsAnApplicationOfTheSameNameItDoesNotOwn(t *testing.T) {
	ctx := context.Background()
	a := newTestApplier(t)
	app := &locoControllerV1.Placement{}
	app.Name = locoControllerV1.PlacementName(testResourceID)
	app.Namespace = testNamespace
	if err := a.client.Create(ctx, app); err != nil {
		t.Fatalf("create Placement: %v", err)
	}
	owners := map[string]map[string]string{
		"no placement annotations": nil,
		"another placement's annotations": {
			locoControllerV1.KeyPlacementID:       "p9",
			locoControllerV1.KeyPlacementRevision: "1",
		},
	}
	for name, annotations := range owners {
		app.Annotations = annotations
		if err := a.client.Update(ctx, app); err != nil {
			t.Fatalf("%s: update Placement: %v", name, err)
		}
		if err := a.DeletePlacement(ctx, placement(t, testPlacementID, 9)); err != nil {
			t.Fatalf("%s: delete: %v", name, err)
		}
		if _, err := a.live(t); err != nil {
			t.Fatalf("%s: the Placement was deleted: %v", name, err)
		}
	}
}

func TestDeletePlacementRejectsStaleRevision(t *testing.T) {
	ctx := context.Background()
	a := newTestApplier(t)

	if err := a.ApplyPlacement(ctx, placement(t, "p1", 5)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	err := a.DeletePlacement(ctx, placement(t, "p1", 3))
	if !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("delete revision 3 after 5: err = %v, want ErrStaleRevision", err)
	}
	if _, getErr := a.live(t); getErr != nil {
		t.Fatalf("a stale delete removed the Placement: %v", getErr)
	}
}

func TestInvalidPlacementsAreMarked(t *testing.T) {
	noSpec, err := json.Marshal(locoControllerV1.PlacementPayload{})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	cases := []struct {
		name      string
		placement Placement
	}{
		{name: "malformed json", placement: Placement{ID: "p", ResourceID: testResourceID, Application: []byte("{")}},
		{name: "missing app_spec", placement: Placement{ID: "p", ResourceID: testResourceID, Application: noSpec}},
		{name: "missing resource_id", placement: Placement{ID: "p", Application: application(t)}},
		{
			name:      "missing placement id",
			placement: Placement{ResourceID: testResourceID, Application: application(t)},
		},
		{
			name: "env secret without a service spec",
			placement: Placement{
				ID:          "p",
				ResourceID:  testResourceID,
				Application: application(t),
				EnvSecret:   &EnvSecret{Revision: 1},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApplier(t)
			applyErr := a.ApplyPlacement(context.Background(), tc.placement)
			if !errors.Is(applyErr, ErrInvalidPayload) {
				t.Fatalf("ApplyPlacement error = %v, want ErrInvalidPayload", applyErr)
			}
		})
	}
}

func TestApplyPlacementPreservesLogicalServiceName(t *testing.T) {
	a := newTestApplier(t)
	p := placement(t, testPlacementID, 1)
	spec := &locoControllerV1.PlacementSpec{
		Type:          testAppType,
		ResourceID:    testResourceID,
		EnvironmentID: testEnvironmentID,
		Slug:          "cart",
	}
	p.Application = marshalPayload(t, spec)
	if applyErr := a.ApplyPlacement(context.Background(), p); applyErr != nil {
		t.Fatal(applyErr)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if app.Spec.Slug != spec.Slug {
		t.Fatalf("slug = %q, want %q", app.Spec.Slug, spec.Slug)
	}
	spec.Slug = "checkout"
	p.Revision++
	p.Application = marshalPayload(t, spec)
	if applyErr := a.ApplyPlacement(context.Background(), p); applyErr != nil {
		t.Fatal(applyErr)
	}
	app, err = a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if app.Spec.Slug != spec.Slug {
		t.Fatalf("slug after rename = %q, want %q", app.Spec.Slug, spec.Slug)
	}
}

func TestPlacementsOfOneResourceHaveIndependentPlacements(t *testing.T) {
	const productionID = "production"
	a := newTestApplier(t)
	for _, id := range []string{productionID, "staging"} {
		p := placement(t, id, 1)
		p.Application = marshalPayload(
			t,
			&locoControllerV1.PlacementSpec{Type: testAppType, ResourceID: testResourceID, EnvironmentID: id},
		)
		if err := a.ApplyPlacement(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	deletion := placement(t, "staging", 2)
	deletion.EnvironmentID = "staging"
	if err := a.DeletePlacement(t.Context(), deletion); err != nil && !errors.Is(err, ErrPlacementDeleting) {
		t.Fatalf("delete request = %v, want cleanup pending", err)
	}
	if err := a.DeletePlacement(t.Context(), deletion); err != nil {
		t.Fatal(err)
	}
	staging := &locoControllerV1.Placement{}
	stagingKey := client.ObjectKey{
		Namespace: testNamespacePrefix + "staging",
		Name:      locoControllerV1.PlacementName(testResourceID),
	}
	if err := a.client.Get(t.Context(), stagingKey, staging); !apierrors.IsNotFound(err) {
		t.Fatalf("staging Placement remains: %v", err)
	}
	production := &locoControllerV1.Placement{}
	if err := a.client.Get(
		t.Context(),
		client.ObjectKey{
			Namespace: testNamespacePrefix + productionID,
			Name:      locoControllerV1.PlacementName(testResourceID),
		},
		production,
	); err != nil {
		t.Fatal(err)
	}
	if production.Spec.EnvironmentID != productionID {
		t.Fatalf("production environment = %q", production.Spec.EnvironmentID)
	}
}

func TestApplyPlacementStagesABucketsKeys(t *testing.T) {
	a := newTestApplier(t)
	keys := placement(t, "p1", 1)
	keys.Application = marshalPayload(t, &locoControllerV1.PlacementSpec{
		Type:          locoControllerV1.ResourceTypeBucket,
		ResourceID:    testResourceID,
		EnvironmentID: testEnvironmentID,
		BucketSpec:    &locoControllerV1.BucketSpec{BucketName: "uploads", QuotaBytes: 1 << 30},
	})
	keys.EnvSecret = &EnvSecret{Revision: 1, Data: map[string][]byte{"S3_SECRET_ACCESS_KEY": []byte("secret")}}

	if err := a.ApplyPlacement(context.Background(), keys); err != nil {
		t.Fatalf("apply bucket with keys: %v", err)
	}
	app, err := a.live(t)
	if err != nil {
		t.Fatalf("get Placement: %v", err)
	}
	if ref := app.Spec.BucketSpec.EnvSecretRef; ref == nil || ref.Name != "env-p1" || ref.Revision != 1 {
		t.Fatalf("bucket envSecretRef = %+v, want env-p1 at revision 1", ref)
	}
	secret, err := a.envSecret(t)
	if err != nil {
		t.Fatalf("get env Secret: %v", err)
	}
	if string(secret.Data["S3_SECRET_ACCESS_KEY"]) != "secret" {
		t.Fatalf("env Secret data = %v, want the bucket's keys", secret.Data)
	}
}

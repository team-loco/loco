package cronwatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var errStatusUnavailable = errors.New("status write unavailable")

func TestMissedAcknowledgementRetriesMetadataWrite(t *testing.T) {
	saved := locoControllerV1.CronMissedTick{
		At:     metav1.NewTime(testTick),
		Reason: locoControllerV1.CronMissedClusterDown,
	}
	unsaved := locoControllerV1.CronMissedTick{
		At: metav1.NewTime(testTick.Add(time.Hour)), Reason: locoControllerV1.CronMissedBacklog,
	}
	app := cronApp(testTick)
	app.Status.Cron.Missed = []locoControllerV1.CronMissedTick{saved, unsaved}
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	failures := 1
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(app).
		WithStatusSubresource(&locoControllerV1.Application{}).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(
				_ context.Context, _ client.Client, sub string, _ client.Object,
				_ client.Patch, _ ...client.SubResourcePatchOption,
			) error {
				t.Fatalf("unexpected %s patch", sub)
				return nil
			},
			Patch: func(
				ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch,
				opts ...client.PatchOption,
			) error {
				if failures > 0 {
					failures--
					return errStatusUnavailable
				}
				return cl.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	w := New(c, testAgentNamespace)

	w.AcknowledgeMissed(&agentv1.CronMissedAck{
		PlacementId: testPlacementID, Ticks: []*agentv1.CronMissedTick{{ScheduledAt: timestamppb.New(testTick)}},
	})
	w.clearMissed(t.Context())
	if got := heldMissed(t, c); len(got) != 2 {
		t.Fatalf("missed after a failed write = %+v, want both ticks", got)
	}
	w.clearMissed(t.Context())

	if got := heldMissed(t, c); len(got) != 2 {
		t.Fatalf("status missed ticks = %+v, want both ticks", got)
	}
	live := &locoControllerV1.Application{}
	key := client.ObjectKeyFromObject(app)
	if err := c.Get(t.Context(), key, live); err != nil {
		t.Fatal(err)
	}
	if got := live.Annotations[locoControllerV1.AnnotationCronMissedSavedThrough]; got != testTick.Format(
		time.RFC3339,
	) {
		t.Fatalf("acknowledgement = %q, want %s", got, testTick)
	}
	w = New(c, testAgentNamespace)
	w.AcknowledgeMissed(
		&agentv1.CronMissedAck{
			PlacementId: testPlacementID,
			Ticks:       []*agentv1.CronMissedTick{{ScheduledAt: timestamppb.New(testTick.Add(-time.Hour))}},
		},
	)
	w.clearMissed(t.Context())
	if err := c.Get(t.Context(), key, live); err != nil {
		t.Fatal(err)
	}
	if got := live.Annotations[locoControllerV1.AnnotationCronMissedSavedThrough]; got != testTick.Format(
		time.RFC3339,
	) {
		t.Fatalf("acknowledgement regressed to %q", got)
	}
}

func heldMissed(t *testing.T, c client.Client) []locoControllerV1.CronMissedTick {
	t.Helper()
	live := &locoControllerV1.Application{}
	key := client.ObjectKey{Namespace: testAgentNamespace, Name: locoControllerV1.ApplicationName(testPlacementID)}
	if err := c.Get(context.Background(), key, live); err != nil {
		t.Fatal(err)
	}
	return live.Status.Cron.Missed
}

func TestMissedAcknowledgementPreservesConcurrentMetadata(t *testing.T) {
	app := cronApp(testTick)
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	conflicted := false
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(app).
		WithStatusSubresource(&locoControllerV1.Application{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch,
				opts ...client.PatchOption,
			) error {
				if !conflicted {
					live := &locoControllerV1.Application{}
					if err := cl.Get(ctx, client.ObjectKeyFromObject(obj), live); err != nil {
						return err
					}
					metav1.SetMetaDataAnnotation(&live.ObjectMeta, "example.test/owner", "other-writer")
					metav1.SetMetaDataAnnotation(
						&live.ObjectMeta,
						locoControllerV1.AnnotationCronMissedSavedThrough,
						testTick.Add(time.Hour).Format(time.RFC3339),
					)
					if err := cl.Update(ctx, live); err != nil {
						return err
					}
					err := cl.Patch(ctx, obj, patch, opts...)
					if !apierrors.IsConflict(err) {
						t.Fatalf("stale metadata patch = %v, want conflict", err)
					}
					conflicted = true
					return err
				}
				return cl.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	w := New(c, testAgentNamespace)
	w.AcknowledgeMissed(
		&agentv1.CronMissedAck{
			PlacementId: testPlacementID,
			Ticks:       []*agentv1.CronMissedTick{{ScheduledAt: timestamppb.New(testTick)}},
		},
	)
	w.clearMissed(t.Context())
	live := &locoControllerV1.Application{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(app), live); err != nil {
		t.Fatal(err)
	}
	if !conflicted || live.Annotations["example.test/owner"] != "other-writer" {
		t.Fatalf("concurrent metadata lost: %v", live.Annotations)
	}
	if got := live.Annotations[locoControllerV1.AnnotationCronMissedSavedThrough]; got != testTick.Add(time.Hour).
		Format(time.RFC3339) {
		t.Fatalf("watermark regressed: %s", got)
	}
	if len(w.missed) != 0 {
		t.Fatalf("pending acknowledgement = %v", w.missed)
	}
}

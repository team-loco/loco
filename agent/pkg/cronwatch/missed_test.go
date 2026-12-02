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
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var errMetadataUnavailable = errors.New("metadata write unavailable")

func TestMissedAcknowledgementFindsTheEnvironmentPlacementAndRetries(t *testing.T) {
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
		WithStatusSubresource(&locoControllerV1.Placement{}).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				t.Fatal("missed acknowledgement listed placements")
				return nil
			},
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
					return errMetadataUnavailable
				}
				return cl.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	w := New(c)

	w.AcknowledgeMissed(
		&agentv1.JobMissedAck{PlacementNamespace: testJobNamespace, PlacementName: cronApp(testTick).Name,
			PlacementId: testPlacementID, Ticks: []*agentv1.JobMissedTick{{ScheduledAt: timestamppb.New(testTick)}},
		},
	)
	w.clearMissed(t.Context())
	if got := heldMissed(t, c); len(got) != 2 {
		t.Fatalf("missed after a failed write = %+v, want both ticks", got)
	}
	w.clearMissed(t.Context())

	if got := heldMissed(t, c); len(got) != 2 {
		t.Fatalf("status missed ticks = %+v, want both ticks", got)
	}
	live := &locoControllerV1.Placement{}
	key := client.ObjectKeyFromObject(app)
	if err := c.Get(t.Context(), key, live); err != nil {
		t.Fatal(err)
	}
	if got := live.Annotations[locoControllerV1.AnnotationCronMissedSavedThrough]; got != testTick.Format(
		time.RFC3339,
	) {
		t.Fatalf("acknowledgement = %q, want %s", got, testTick)
	}
}

func TestMissedAcknowledgementPreservesConcurrentMetadata(t *testing.T) {
	app := cronApp(testTick)
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	conflicted := false
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(app).
		WithStatusSubresource(&locoControllerV1.Placement{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch,
				opts ...client.PatchOption,
			) error {
				if !conflicted {
					live := &locoControllerV1.Placement{}
					if err := cl.Get(ctx, client.ObjectKeyFromObject(obj), live); err != nil {
						return err
					}
					metav1.SetMetaDataLabel(&live.ObjectMeta, locolabels.LabelManagedBy, "other-writer")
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
	w := New(c)
	w.AcknowledgeMissed(
		&agentv1.JobMissedAck{PlacementNamespace: testJobNamespace, PlacementName: cronApp(testTick).Name,
			PlacementId: testPlacementID,
			Ticks:       []*agentv1.JobMissedTick{{ScheduledAt: timestamppb.New(testTick)}},
		},
	)
	w.clearMissed(t.Context())
	live := &locoControllerV1.Placement{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(app), live); err != nil {
		t.Fatal(err)
	}
	if !conflicted || live.Labels[locolabels.LabelManagedBy] != "other-writer" {
		t.Fatalf("concurrent metadata lost: %v", live.Labels)
	}
	if got := live.Annotations[locoControllerV1.AnnotationCronMissedSavedThrough]; got != testTick.Add(time.Hour).
		Format(time.RFC3339) {
		t.Fatalf("watermark regressed: %s", got)
	}
	if len(w.missed) != 0 {
		t.Fatalf("pending acknowledgement = %v", w.missed)
	}
}

func heldMissed(t *testing.T, c client.Client) []locoControllerV1.CronMissedTick {
	t.Helper()
	live := &locoControllerV1.Placement{}
	key := client.ObjectKey{Namespace: testJobNamespace, Name: locoControllerV1.PlacementName(testResourceID)}
	if err := c.Get(context.Background(), key, live); err != nil {
		t.Fatal(err)
	}
	return live.Status.Cron.Missed
}

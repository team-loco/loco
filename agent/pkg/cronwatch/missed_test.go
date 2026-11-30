package cronwatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var errStatusUnavailable = errors.New("status write unavailable")

func TestMissedAckDropsOnlyTheSavedTicksAndRetriesAFailedWrite(t *testing.T) {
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
				ctx context.Context, cl client.Client, sub string, obj client.Object, patch client.Patch,
				opts ...client.SubResourcePatchOption,
			) error {
				if failures > 0 {
					failures--
					return errStatusUnavailable
				}
				return cl.SubResource(sub).Patch(ctx, obj, patch, opts...)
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

	got := heldMissed(t, c)
	if len(got) != 1 || !got[0].At.Equal(&unsaved.At) {
		t.Fatalf("missed after the ack = %+v, want only the unsaved tick", got)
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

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

func missedRange(reason locoControllerV1.CronMissedReason, from, to time.Time) locoControllerV1.CronMissedRange {
	return locoControllerV1.CronMissedRange{
		From:   metav1.NewTime(from),
		To:     metav1.NewTime(to),
		Count:  1,
		Reason: reason,
	}
}

func savedRange(held locoControllerV1.CronMissedRange, to time.Time) *agentv1.CronMissedRange {
	return &agentv1.CronMissedRange{
		From: timestamppb.New(held.From.Time), To: timestamppb.New(to), Count: held.Count,
		Reason: missedReason(held.Reason),
	}
}

func TestMissedAckDropsOnlyTheRangesItCoversAndRetriesAFailedWrite(t *testing.T) {
	saved := missedRange(locoControllerV1.CronMissedPaused, testTick, testTick.Add(time.Minute))
	grown := missedRange(locoControllerV1.CronMissedClusterDown, testTick.Add(time.Hour), testTick.Add(2*time.Hour))
	unreported := missedRange(locoControllerV1.CronMissedBacklog, testTick.Add(3*time.Hour), testTick.Add(3*time.Hour))
	app := cronApp(testTick)
	app.Status.Cron.Missed = []locoControllerV1.CronMissedRange{saved, grown, unreported}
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

	w.AcknowledgeMissed(&agentv1.CronMissedAck{PlacementId: testPlacementID, Ranges: []*agentv1.CronMissedRange{
		savedRange(saved, saved.To.Time),
		savedRange(grown, testTick.Add(time.Hour+time.Minute)),
	}})
	w.clearMissed(t.Context())
	if got := heldMissed(t, c); len(got) != 3 {
		t.Fatalf("missed after a failed write = %+v, want all three ranges", got)
	}
	w.clearMissed(t.Context())

	got := heldMissed(t, c)
	if len(got) != 2 || got[0].Reason != grown.Reason || got[1].Reason != unreported.Reason {
		t.Fatalf("missed after the ack = %+v, want the grown and the unreported range", got)
	}
}

func heldMissed(t *testing.T, c client.Client) []locoControllerV1.CronMissedRange {
	t.Helper()
	live := &locoControllerV1.Application{}
	key := client.ObjectKey{Namespace: testAgentNamespace, Name: locoControllerV1.ApplicationName(testPlacementID)}
	if err := c.Get(context.Background(), key, live); err != nil {
		t.Fatal(err)
	}
	return live.Status.Cron.Missed
}

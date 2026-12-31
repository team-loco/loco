package install

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// hold starts Hold and returns once its change runs. The change ends with its context or when finish is called.
func hold(t *testing.T, cluster *Cluster) (finish func() error) {
	t.Helper()
	running, done, result := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		result <- cluster.Hold(t.Context(), io.Discard, func(ctx context.Context) error {
			close(running)
			select {
			case <-done:
			case <-ctx.Done():
			}
			return ctx.Err()
		})
	}()
	select {
	case <-running:
	case err := <-result:
		t.Fatalf("Hold ended before its change ran: %v", err)
	}
	return func() error {
		close(done)
		return <-result
	}
}

func leaseHolder(t *testing.T, cluster *Cluster) string {
	t.Helper()
	current, err := cluster.client.CoordinationV1().Leases(metav1.NamespaceDefault).
		Get(t.Context(), leaseName, metav1.GetOptions{})
	require.NoError(t, err)
	if current.Spec.HolderIdentity == nil {
		return ""
	}
	return *current.Spec.HolderIdentity
}

func TestSecondRunRefusesWhileTheFirstIsLive(t *testing.T) {
	first, second := connect(t), connect(t)
	finish := hold(t, first)

	var out strings.Builder
	err := second.Hold(t.Context(), &out, func(context.Context) error {
		t.Error("both runs changed the cluster")
		return nil
	})

	holder := leaseHolder(t, first)
	require.ErrorContains(t, err, "another locoadm run, "+holder+", is changing Loco")
	require.Contains(t, out.String(), "whether another locoadm run, "+holder+", is still active")
	require.NoError(t, finish())
	require.Empty(t, leaseHolder(t, first))
	require.NoError(t, hold(t, second)())
}

func TestKilledRunIsTakenOverOnceItsLeaseExpires(t *testing.T) {
	cluster := connect(t)
	release := publish(t, firstVersion, nil)
	install(t, cluster, controlPlane(), release)
	acquired := time.Now().Add(-time.Minute)
	killed := func() {
		t.Helper()
		holder, seconds := "killed", int32(leaseDuration/time.Second)
		start, renewed := metav1.NewMicroTime(acquired), metav1.NewMicroTime(time.Now())
		leases := cluster.client.CoordinationV1().Leases(metav1.NamespaceDefault)
		require.NoError(t, leases.DeleteCollection(t.Context(), metav1.DeleteOptions{}, metav1.ListOptions{}))
		_, err := leases.Create(t.Context(), &coordinationv1.Lease{
			Name: leaseName,
			Spec: coordinationv1.LeaseSpec{
				HolderIdentity: &holder, LeaseDurationSeconds: &seconds, AcquireTime: &start, RenewTime: &renewed,
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	for _, test := range []struct {
		name    string
		started time.Time
		want    helmcommon.Status
	}{
		{"started by the killed run", time.Now(), helmcommon.StatusFailed},
		{"started before it", acquired.Add(-time.Minute), helmcommon.StatusPendingUpgrade},
	} {
		t.Run(test.name, func(t *testing.T) {
			record := revision(t, cluster)
			record.Info.Status, record.Info.LastDeployed = helmcommon.StatusPendingUpgrade, test.started
			require.NoError(t, helm(t, cluster).Releases.Update(record))
			killed()
			require.NoError(t, cluster.Hold(t.Context(), io.Discard, func(context.Context) error {
				require.Equal(t, test.want, revision(t, cluster).Info.Status)
				return nil
			}))
		})
	}
}

func TestRunThatLosesItsConnectionStopsBeforeAnotherTakesOver(t *testing.T) {
	second, kubeconfig := connect(t), os.Getenv("KUBECONFIG")
	var cut atomic.Bool
	restored := make(chan struct{})
	first := connectThrough(t, func(*http.Request) {
		if cut.Load() {
			<-restored
		}
	})
	t.Setenv("KUBECONFIG", kubeconfig) // Helm's clients read it again.
	stopped := make(chan struct{})
	takenOver, finish, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	err := first.Hold(t.Context(), io.Discard, func(ctx context.Context) error {
		cut.Store(true)
		time.Sleep(time.Second) // A renewal already past the proxy lands within this time.
		go func() {
			finished <- second.Hold(t.Context(), io.Discard, func(context.Context) error {
				defer func() { <-finish }()
				defer close(takenOver)
				select {
				case <-stopped:
					return nil
				default:
					return errors.New("the second run took over before the first stopped")
				}
			})
		}()
		<-ctx.Done()
		close(stopped)
		<-takenOver
		close(restored)
		// Helm's requests carry no context of the run, so the client has to refuse them.
		_, createErr := first.client.CoreV1().ConfigMaps(foreignSpace).Create(
			context.WithoutCancel(ctx), &corev1.ConfigMap{Name: "late"}, metav1.CreateOptions{})
		require.ErrorIs(t, createErr, errLeaseLost)
		return ctx.Err()
	})

	require.ErrorIs(t, err, errLeaseLost)
	holder := leaseHolder(t, second)
	close(finish)
	require.NoError(t, <-finished)
	require.NotEmpty(t, holder, "the first run released the second run's Lease")
}

func TestRunThatSleptPastItsLeaseRefusesRequests(t *testing.T) {
	cluster := connect(t)
	err := cluster.Hold(t.Context(), io.Discard, func(ctx context.Context) error {
		// A machine that wakes up finds its last renewal in the past before any timer fires.
		cluster.lease.Load().renewed.Store(time.Now().Add(-leaseDuration).UnixNano())
		_, err := cluster.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		return err
	})
	require.ErrorIs(t, err, errLeaseLost)
}

package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"k8s.io/klog/v2"
)

const (
	leaseName     = "locoadm"
	leaseIDLength = 5

	// A run stops changing the cluster renewDeadline after its last renewal, and another run takes over once it has
	// seen none for leaseDuration. The time between them is for requests on their way.
	leaseDuration = 15 * time.Second
	renewDeadline = 10 * time.Second
	renewInterval = 2 * time.Second
)

var errLeaseLost = errors.New(
	"locoadm could not renew its Lease " + metav1.NamespaceDefault + "/" + leaseName +
		" and stopped, because another run may take over; run the same command again",
)

// Hold runs change while this process holds the cluster's Lease, which one locoadm run has at a time. It fails when
// another run renews the Lease, and takes over from a run that does not, whose pending releases it marks as failed.
// When this process cannot renew the Lease, change's context ends and the cluster's clients refuse requests.
func (c *Cluster) Hold(ctx context.Context, out io.Writer, change func(context.Context) error) error {
	config := rest.CopyConfig(c.config)
	config.WrapTransport, config.Timeout = nil, renewDeadline
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("initialize Kubernetes client: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("read the host name: %w", err)
	}
	// The Lease outlives ctx, so an interrupted change keeps it until Helm has recorded the interruption.
	electing, stop := context.WithCancelCause(klog.NewContext(context.WithoutCancel(ctx), klog.Logger{}))
	defer stop(nil)
	alive, lose := context.WithCancelCause(context.WithoutCancel(ctx))
	defer lose(nil)
	held := &lease{
		Interface: &resourcelock.LeaseLock{
			LeaseMeta: metav1.ObjectMeta{Namespace: metav1.NamespaceDefault, Name: leaseName},
			Client:    client.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{
				Identity: fmt.Sprintf("%s-%d-%s", host, os.Getpid(), rand.String(leaseIDLength)),
			},
		},
		out: out, refuse: stop, alive: alive, lose: lose,
	}
	acquired, ended := make(chan struct{}), make(chan struct{})
	elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: held, LeaseDuration: leaseDuration, RenewDeadline: renewDeadline, RetryPeriod: renewInterval,
		ReleaseOnCancel: true,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(context.Context) { close(acquired) },
			OnStoppedLeading: func() { close(ended) },
		},
	})
	if err != nil {
		return err
	}
	go elector.Run(electing)
	defer func() {
		stop(nil)
		<-ended
	}()
	select {
	case <-acquired:
	case <-ended:
		return context.Cause(electing)
	case <-ctx.Done():
		return ctx.Err()
	}
	c.lease.Store(held)
	defer c.lease.Store(nil)
	if err = c.failInterrupted(held.previous); err != nil {
		return err
	}
	running, cancel := context.WithCancel(ctx)
	defer cancel()
	context.AfterFunc(alive, cancel)
	err = change(running)
	if lost := context.Cause(alive); lost != nil && !errors.Is(err, lost) {
		return errors.Join(lost, err)
	}
	return err
}

// failInterrupted marks the releases that the run holding previous left pending when it ended.
func (c *Cluster) failInterrupted(previous resourcelock.LeaderElectionRecord) error {
	if previous.HolderIdentity == "" {
		return nil
	}
	for _, step := range Steps() {
		configuration, err := c.helm(step.Namespace)
		if err != nil {
			return err
		}
		record, found, err := lastRevision(configuration, step.Release)
		if err != nil {
			return err
		}
		if !found || !record.Info.Status.IsPending() || record.Labels[versionLabel] == "" {
			continue
		}
		// A helm command may have started an operation before or after that run.
		started, end := record.Info.LastDeployed, previous.RenewTime.Add(leaseDuration)
		if started.Before(previous.AcquireTime.Time) || started.After(end) {
			continue
		}
		if err = recordInterruption(configuration, record); err != nil {
			return err
		}
	}
	return nil
}

// lease is the lock the elector renews, and what this process knows about it.
type lease struct {
	resourcelock.Interface

	out io.Writer
	// refuse ends the election with the reason this process cannot hold the Lease.
	refuse context.CancelCauseFunc
	// alive ends, through lose, when this process has not renewed the Lease for renewDeadline.
	alive context.Context
	lose  context.CancelCauseFunc
	// expiry calls lose; nil until this process holds the Lease.
	expiry *time.Timer
	// renewed is the wall-clock time of the last renewal, in nanoseconds: timers stand still while a machine sleeps.
	renewed atomic.Int64
	// previous is what the last run left in the Lease; its holder is empty when that run released it.
	previous    resourcelock.LeaderElectionRecord
	previousRaw []byte
}

func (l *lease) Get(ctx context.Context) (*resourcelock.LeaderElectionRecord, []byte, error) {
	record, raw, err := l.Interface.Get(ctx)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			l.fail(err)
		}
		return nil, nil, err
	}
	if l.expiry != nil {
		return record, raw, nil
	}
	holder, before := record.HolderIdentity, l.previous.HolderIdentity
	if holder != "" && before != "" && !bytes.Equal(raw, l.previousRaw) {
		l.refuse(fmt.Errorf(
			"another locoadm run, %s, is changing Loco on this cluster; run this again once it has ended", holder))
	}
	if holder != "" && before == "" {
		fmt.Fprintf(
			l.out, "Checking for up to %s whether another locoadm run, %s, is still active\n", leaseDuration, holder)
	}
	l.previous, l.previousRaw = *record, raw
	return record, raw, nil
}

func (l *lease) Create(ctx context.Context, record resourcelock.LeaderElectionRecord) error {
	if err := l.writable(); err != nil {
		return err
	}
	err := l.Interface.Create(ctx, record)
	if err != nil {
		if !apierrors.IsAlreadyExists(err) {
			l.fail(err)
		}
		return err
	}
	l.renew(record)
	return nil
}

func (l *lease) Update(ctx context.Context, record resourcelock.LeaderElectionRecord) error {
	if err := l.writable(); err != nil {
		return err
	}
	err := l.Interface.Update(ctx, record)
	if err != nil {
		if !apierrors.IsConflict(err) {
			l.fail(err)
		}
		return err
	}
	if record.HolderIdentity != "" {
		l.renew(record)
	}
	return nil
}

// writable fails once this process has lost the Lease it held. Another run may have changed the cluster since, so
// taking the Lease back is unsafe, and a released Lease would hide from the next run that this one left a release
// pending.
func (l *lease) writable() error {
	if l.expiry == nil {
		return nil
	}
	return l.lost()
}

// lost returns errLeaseLost from renewDeadline after the last renewal on.
func (l *lease) lost() error {
	if time.Since(time.Unix(0, l.renewed.Load())) > renewDeadline {
		l.lose(errLeaseLost)
	}
	return context.Cause(l.alive)
}

// fail ends an election that has not given this process the Lease yet. Once it holds the Lease, the elector retries.
func (l *lease) fail(err error) {
	if l.expiry == nil {
		l.refuse(fmt.Errorf("acquire Lease %s: %w", l.Describe(), err))
	}
}

func (l *lease) renew(record resourcelock.LeaderElectionRecord) {
	l.renewed.Store(record.RenewTime.UnixNano())
	remaining := renewDeadline - time.Since(record.RenewTime.Time)
	if l.expiry == nil {
		l.expiry = time.AfterFunc(remaining, func() { l.lose(errLeaseLost) })
		return
	}
	l.expiry.Reset(remaining)
}

// fence refuses and cancels the cluster's requests once this process has lost the Lease it holds.
type fence struct {
	cluster *Cluster
	next    http.RoundTripper
}

func (f fence) RoundTrip(request *http.Request) (*http.Response, error) {
	held := f.cluster.lease.Load()
	if held == nil {
		return f.next.RoundTrip(request)
	}
	if err := held.lost(); err != nil {
		if request.Body != nil {
			err = errors.Join(err, request.Body.Close())
		}
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(request.Context())
	context.AfterFunc(held.alive, func() { cancel(context.Cause(held.alive)) })
	return f.next.RoundTrip(request.WithContext(ctx))
}

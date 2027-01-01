// Package jobwatch reports job runs and missed ticks and releases what the control plane saved.
package jobwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locolabels "github.com/team-loco/loco/k8sapi/labels"

	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// The JobRunReport bounds in proto/loco/agent/v1/agent.proto; update both together.
const (
	maxHeldDeployments = 100
	maxAttempts        = 16
	maxMessageLength   = 1024
	maxReasonLength    = 256
)

// firstRetryDelay is the wait before the first retry of an ack the cluster could not take yet.
const firstRetryDelay = time.Second

var errUnknownOutcome = errors.New("unknown job outcome")

// Watcher reports the run Jobs holding the run-report finalizer and applies the control plane's acks.
type Watcher struct {
	client client.Client
	cache  *kube.Cache
	feed   *kube.Feed[*agentv1.JobRunReport]

	mu sync.Mutex
	// held are the Jobs holding the finalizer, by UID.
	held map[string]heldJob
	// acked are the Jobs whose terminal result the control plane saved, by UID.
	acked map[string]struct{}
	// missed holds the latest saved tick awaiting metadata acknowledgement per placement.
	missed map[string]savedMissed
	wake   chan struct{}
}

type heldJob struct {
	key          client.ObjectKey
	placementID  string
	deploymentID string
}

// Start watches the run Jobs of every namespace and returns once the watch has synced.
func Start(ctx context.Context, cfg *rest.Config) (*Watcher, error) {
	scheme, err := kube.NewScheme()
	if err != nil {
		return nil, err
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("failed to create the run Job client: %w", err)
	}
	w := New(c)
	scope := map[string]cache.Config{cache.AllNamespaces: {LabelSelector: jobSelector()}}
	w.cache, err = kube.StartCache(ctx, cfg, scheme, scope, &batchv1.Job{}, w.observe, w.forget)
	if err != nil {
		return nil, err
	}
	return w, nil
}

// New returns a Watcher that writes through c to Jobs and to their owning Placements.
func New(c client.Client) *Watcher {
	return &Watcher{
		client: c,
		feed:   kube.NewFeed[*agentv1.JobRunReport](),
		held:   map[string]heldJob{},
		acked:  map[string]struct{}{},
		missed: map[string]savedMissed{},
		wake:   make(chan struct{}, 1),
	}
}

// jobSelector matches the Jobs the controller creates for job placements.
func jobSelector() labels.Selector {
	placement, err := labels.NewRequirement(locoControllerV1.KeyPlacementID, selection.Exists, nil)
	if err != nil {
		panic(err)
	}
	managed, err := labels.NewRequirement(
		locolabels.LabelManagedBy, selection.Equals, []string{locolabels.ControllerManagedBy},
	)
	if err != nil {
		panic(err)
	}
	return labels.NewSelector().Add(*placement, *managed)
}

// Wait blocks until ctx ends or the Job watch stops for good, and returns why.
func (w *Watcher) Wait(ctx context.Context) error {
	return w.cache.Wait(ctx)
}

// Attach replays the report of every held Job to sink and forwards later changes to it.
func (w *Watcher) Attach(sink func(*agentv1.JobRunReport)) func() {
	return w.feed.Attach(sink)
}

// HeldDeployments lists, by placement, up to maxHeldDeployments deployments of Jobs holding the finalizer.
func (w *Watcher) HeldDeployments() map[string][]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	deployments := map[string][]string{}
	for _, job := range w.held {
		if job.deploymentID == "" {
			continue
		}
		ids := deployments[job.placementID]
		if len(ids) == maxHeldDeployments || slices.Contains(ids, job.deploymentID) {
			continue
		}
		deployments[job.placementID] = append(ids, job.deploymentID)
	}
	return deployments
}

// Acknowledge records a run ack; a terminal outcome lets Run release the Job.
func (w *Watcher) Acknowledge(ack *agentv1.JobRunAck) {
	if !terminal(ack.GetOutcome()) {
		return
	}
	w.mu.Lock()
	w.acked[ack.GetJobUid()] = struct{}{}
	w.mu.Unlock()
	w.notify()
}

// Run applies acks as they arrive until ctx ends. It retries the ones it could not apply, doubling the
// delay from firstRetryDelay up to maxRetryDelay; a new ack starts the delays over.
func (w *Watcher) Run(ctx context.Context, maxRetryDelay time.Duration) {
	delays := wait.Backoff{Duration: firstRetryDelay, Factor: 2, Steps: math.MaxInt32, Cap: maxRetryDelay}
	backoff := delays
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
			backoff = delays
		case <-retry:
		}
		w.releaseAcked(ctx)
		w.clearMissed(ctx)
		retry = nil
		if w.pending() {
			retry = time.After(backoff.Step())
		}
	}
}

// pending reports whether an ack is not applied yet.
func (w *Watcher) pending() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.acked) > 0 || len(w.missed) > 0
}

func (w *Watcher) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Watcher) releaseAcked(ctx context.Context) {
	w.mu.Lock()
	uids := make([]string, 0, len(w.acked))
	for uid := range w.acked {
		uids = append(uids, uid)
	}
	w.mu.Unlock()
	for _, uid := range uids {
		released, err := w.release(ctx, uid)
		if err != nil {
			slog.WarnContext(ctx, "failed to release a run Job", "job_uid", uid, "error", err)
			continue
		}
		if released {
			w.mu.Lock()
			delete(w.acked, uid)
			w.mu.Unlock()
		}
	}
}

// release removes the Job's finalizer once the controller passed its claim and reports whether it is off.
func (w *Watcher) release(ctx context.Context, uid string) (bool, error) {
	w.mu.Lock()
	held, ok := w.held[uid]
	w.mu.Unlock()
	if !ok {
		return true, nil
	}
	job := &batchv1.Job{}
	if err := w.client.Get(ctx, held.key, job); err != nil {
		if client.IgnoreNotFound(err) == nil {
			return true, nil
		}
		return false, fmt.Errorf("read run Job %s: %w", held.key, err)
	}
	if string(job.UID) != uid || !controllerutil.ContainsFinalizer(job, locoControllerV1.FinalizerJobRunReport) {
		return true, nil
	}
	app := &locoControllerV1.Placement{}
	owner := metav1.GetControllerOf(job)
	if !isPlacementOwner(owner) {
		return false, fmt.Errorf("run Job %s has no Placement owner", held.key)
	}
	appKey := client.ObjectKey{Namespace: job.Namespace, Name: owner.Name}
	err := w.client.Get(ctx, appKey, app)
	if client.IgnoreNotFound(err) != nil {
		return false, fmt.Errorf("read the Placement of run Job %s: %w", held.key, err)
	}
	claimOpen := err == nil && app.UID == owner.UID && !claimPassed(app, job)
	if claimOpen {
		return false, nil
	}
	original := job.DeepCopy()
	controllerutil.RemoveFinalizer(job, locoControllerV1.FinalizerJobRunReport)
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	err = w.client.Patch(ctx, job, patch)
	if client.IgnoreNotFound(err) != nil {
		return false, fmt.Errorf("release run Job %s: %w", held.key, err)
	}
	slog.InfoContext(ctx, "released run Job", "job", held.key, "placement_id", held.placementID)
	return true, nil
}

// claimPassed reports whether the controller will never create job again.
func claimPassed(app *locoControllerV1.Placement, job *batchv1.Job) bool {
	if !app.DeletionTimestamp.IsZero() || app.Spec.JobSpec == nil {
		return true
	}
	status := app.Status.Job
	if status == nil {
		return false
	}
	if manualRun(job) {
		runID := job.Labels[locoControllerV1.LabelJobRunID]
		started := slices.Contains(status.StartedManualRuns, runID)
		return started || !slices.Contains(app.Spec.JobSpec.ManualRuns, runID)
	}
	if app.Spec.JobSpec.Manual() {
		return true
	}
	scheduledAt, err := scheduledAt(job)
	if err != nil || status.LastTick == nil {
		return false
	}
	return !status.LastTick.Time.Before(scheduledAt)
}

func (w *Watcher) observe(job *batchv1.Job) {
	uid := string(job.UID)
	if !controllerutil.ContainsFinalizer(job, locoControllerV1.FinalizerJobRunReport) {
		w.forget(job)
		return
	}
	w.mu.Lock()
	w.held[uid] = heldJob{
		key:          client.ObjectKeyFromObject(job),
		placementID:  job.Labels[locoControllerV1.KeyPlacementID],
		deploymentID: job.Annotations[locoControllerV1.AnnotationDeploymentID],
	}
	w.mu.Unlock()
	report, err := runReport(job)
	if err != nil {
		slog.Error("cannot report run Job", "job", client.ObjectKeyFromObject(job), "error", err)
		return
	}
	w.feed.Publish(uid, report)
}

func (w *Watcher) forget(job *batchv1.Job) {
	uid := string(job.UID)
	w.mu.Lock()
	delete(w.held, uid)
	w.mu.Unlock()
	w.feed.Forget(uid)
}

// runReport describes the run of job from the labels, annotations and status the controller set.
func runReport(job *batchv1.Job) (*agentv1.JobRunReport, error) {
	scheduled, err := scheduledAt(job)
	if err != nil {
		return nil, err
	}
	recorded := locoControllerV1.JobOutcome(job.Annotations[locoControllerV1.AnnotationJobOutcome])
	// A Job deleted before the controller recorded its outcome ends as its terminal condition says, else canceled.
	deleted := recorded == "" && !job.DeletionTimestamp.IsZero()
	if deleted {
		recorded = locoControllerV1.RunJobOutcome(job, true)
	}
	outcome, err := runOutcome(recorded)
	if err != nil {
		return nil, err
	}
	var attempts []locoControllerV1.JobAttempt
	if raw := job.Annotations[locoControllerV1.AnnotationJobAttempts]; raw != "" {
		if err = json.Unmarshal([]byte(raw), &attempts); err != nil {
			return nil, fmt.Errorf("decode attempts: %w", err)
		}
	}
	report := &agentv1.JobRunReport{
		PlacementId:  job.Labels[locoControllerV1.KeyPlacementID],
		JobUid:       string(job.UID),
		JobName:      job.Name,
		RunId:        job.Labels[locoControllerV1.LabelJobRunID],
		Trigger:      deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE,
		DeploymentId: job.Annotations[locoControllerV1.AnnotationDeploymentID],
		ScheduledAt:  timestamppb.New(scheduled),
		Outcome:      outcome,
		Attempts:     attemptReports(attempts),
	}
	if manualRun(job) {
		report.Trigger = deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL
	}
	if job.Status.StartTime != nil {
		report.StartedAt = timestamppb.New(job.Status.StartTime.Time)
	}
	if outcome == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING {
		return report, nil
	}
	finished, message := jobEnd(job, attempts)
	if deleted && recorded == locoControllerV1.JobCanceled {
		finished, message = job.DeletionTimestamp.Time, ""
	}
	if !finished.IsZero() {
		report.FinishedAt = timestamppb.New(finished)
	}
	report.Message = truncate(message, maxMessageLength)
	return report, nil
}

// manualRun reports whether job serves a run the control plane requested.
func manualRun(job *batchv1.Job) bool {
	return job.Annotations[locoControllerV1.AnnotationJobTrigger] == string(locoControllerV1.JobTriggerManual)
}

func scheduledAt(job *batchv1.Job) (time.Time, error) {
	raw := job.Annotations[locoControllerV1.AnnotationJobScheduledAt]
	scheduled, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse %s %q: %w", locoControllerV1.AnnotationJobScheduledAt, raw, err)
	}
	return scheduled, nil
}

func runOutcome(outcome locoControllerV1.JobOutcome) (deploymentv1.JobRunOutcome, error) {
	switch outcome {
	case "":
		return deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING, nil
	case locoControllerV1.JobSucceeded:
		return deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED, nil
	case locoControllerV1.JobFailed:
		return deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_FAILED, nil
	case locoControllerV1.JobTimedOut:
		return deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_TIMED_OUT, nil
	case locoControllerV1.JobCanceled:
		return deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED, nil
	default:
		return 0, fmt.Errorf("%w %q", errUnknownOutcome, outcome)
	}
}

func terminal(outcome deploymentv1.JobRunOutcome) bool {
	switch outcome {
	case deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED,
		deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_FAILED,
		deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_TIMED_OUT,
		deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED:
		return true
	default:
		return false
	}
}

// attemptReports keeps the newest maxAttempts attempts, oldest first.
func attemptReports(attempts []locoControllerV1.JobAttempt) []*agentv1.JobRunAttemptReport {
	attempts = attempts[max(0, len(attempts)-maxAttempts):]
	reports := make([]*agentv1.JobRunAttemptReport, 0, len(attempts))
	for _, attempt := range attempts {
		report := &agentv1.JobRunAttemptReport{
			PodUid:   attempt.PodUID,
			PodName:  attempt.PodName,
			ExitCode: attempt.ExitCode,
			Reason:   truncate(attempt.Reason, maxReasonLength),
		}
		if attempt.StartedAt != nil {
			report.StartedAt = timestamppb.New(attempt.StartedAt.Time)
		}
		if attempt.FinishedAt != nil {
			report.FinishedAt = timestamppb.New(attempt.FinishedAt.Time)
		}
		reports = append(reports, report)
	}
	return reports
}

// jobEnd is when and why a final Job ended: its terminal condition, else its newest attempt's end.
func jobEnd(job *batchv1.Job, attempts []locoControllerV1.JobAttempt) (time.Time, string) {
	for _, condition := range job.Status.Conditions {
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batchv1.JobComplete:
			return condition.LastTransitionTime.Time, ""
		case batchv1.JobFailed:
			return condition.LastTransitionTime.Time, condition.Message
		}
	}
	var finished time.Time
	for _, attempt := range attempts {
		if attempt.FinishedAt != nil && attempt.FinishedAt.After(finished) {
			finished = attempt.FinishedAt.Time
		}
	}
	return finished, ""
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "")
}

// isPlacementOwner identifies the controller reference used to locate a run Job's Placement.
func isPlacementOwner(owner *metav1.OwnerReference) bool {
	return owner != nil && owner.Kind == "Placement" && owner.APIVersion == locoControllerV1.GroupVersion.String()
}

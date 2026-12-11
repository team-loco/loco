package controller

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/team-loco/loco/controller/internal/managed"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// jobLateStart is how late a tick may still start its run; later ticks are missed.
	jobLateStart = 5 * time.Minute
	// jobBacklog is how many finished runs may wait for their report before new ticks are missed.
	jobBacklog = 100
	// jobKeptJobs is how many reported Jobs stay for their logs and pod metadata, newest first.
	jobKeptJobs = 10
	// runJobRetention is how long a reported Job beyond the kept ones stays.
	runJobRetention = time.Hour
	// jobMissedLimit bounds held missed ticks to a day at 5 minutes; the CRD and agent.proto match it.
	jobMissedLimit = 288
	// jobDeletionRequeue is how often a deleting job Placement checks its Jobs are gone.
	jobDeletionRequeue = 5 * time.Second
	// labelRunJob selects the pods of one run Job.
	labelRunJob = "loco.io/job"
	// manualJobSuffix is how many base-36 characters of the run id hash name a manual Job.
	manualJobSuffix = 10
	componentJob    = "job"
)

var errRunJobOwner = errors.New("a Job of the same name belongs to another run")

// reconcileJob starts scheduled and manual runs one at a time, claiming each in guarded status first.
func (r *PlacementReconciler) reconcileJob(
	ctx context.Context,
	app *locov1alpha1.Placement,
	original *locov1alpha1.Placement,
	envSecret envSecretMount,
) (ctrl.Result, error) {
	spec := app.Spec.JobSpec
	var schedule locov1alpha1.CronSchedule
	if !spec.Manual() {
		parsed, err := locov1alpha1.ParseCronSchedule(spec.Schedule, spec.TimeZone)
		if err != nil {
			return ctrl.Result{}, reconcile.TerminalError(err)
		}
		schedule = parsed
	}
	now := r.Clock.Now()
	if app.Status.Job == nil {
		app.Status.Job = &locov1alpha1.JobStatus{}
	}
	pruneSavedMissed(ctx, app)
	run := jobRun{r: r, app: app, original: original, envSecret: envSecret, schedule: schedule, now: now}

	jobs, err := runJobs(ctx, r.Client, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	for i := range jobs {
		if err = r.observeRunJob(ctx, app, &jobs[i]); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err = run.settle(ctx); err != nil {
		return ctrl.Result{}, err
	}
	backlogged := backlog(jobs) >= jobBacklog
	if tick := run.advance(backlogged); !tick.IsZero() {
		runID, mintErr := uuid.NewV7()
		if mintErr != nil {
			return ctrl.Result{}, fmt.Errorf("mint the run id of tick %s: %w", tick, mintErr)
		}
		claim := locov1alpha1.JobRunRef{
			JobName: runJobName(app, tick), ScheduledAt: metav1.NewTime(tick),
			RunID: runID.String(), Trigger: locov1alpha1.JobTriggerSchedule,
		}
		if err = run.start(ctx, claim); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err = run.startManual(ctx, backlogged); err != nil {
		return ctrl.Result{}, err
	}

	status := app.Status.Job
	status.StartedManualRuns = slices.DeleteFunc(status.StartedManualRuns, func(id string) bool {
		return !slices.Contains(spec.ManualRuns, id)
	})
	var next time.Time
	status.NextTick = nil
	if !spec.Manual() {
		next = schedule.Next(laterOf(now, status.LastTick.Time))
		if !spec.Suspend {
			status.NextTick = &metav1.Time{Time: next}
		}
	}
	pruneAt, err := r.pruneRunJobs(ctx, jobs, now)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err = r.pruneJobEnvSecrets(ctx, app, jobs); err != nil {
		return ctrl.Result{}, err
	}
	acceptJob(app)
	if next.IsZero() {
		next = pruneAt
	}
	if next.IsZero() {
		return ctrl.Result{}, nil
	}
	// A paused job still wakes at each tick to move its cursor past it.
	return ctrl.Result{RequeueAfter: max(next.Sub(now), time.Nanosecond)}, nil
}

// pruneSavedMissed removes acknowledged ticks and ignores malformed acknowledgements.
func pruneSavedMissed(ctx context.Context, app *locov1alpha1.Placement) {
	raw := app.Annotations[locov1alpha1.AnnotationJobMissedSavedThrough]
	if raw == "" {
		return
	}
	through, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		slog.WarnContext(ctx, "ignoring invalid missed tick acknowledgement",
			"placement", client.ObjectKeyFromObject(app), "error", err)
		return
	}
	app.Status.Job.Missed = slices.DeleteFunc(app.Status.Job.Missed, func(t locov1alpha1.JobMissedTick) bool {
		return !t.At.After(through)
	})
}

// jobRun carries one reconcile's view of a job Placement through its claim steps.
type jobRun struct {
	r         *PlacementReconciler
	app       *locov1alpha1.Placement
	original  *locov1alpha1.Placement
	envSecret envSecretMount
	schedule  locov1alpha1.CronSchedule
	now       time.Time
}

// commit writes status now, guarded by the resourceVersion the Placement was read at.
func (c *jobRun) commit(ctx context.Context) error {
	if err := c.r.patchStatus(ctx, c.app, c.original); err != nil {
		return err
	}
	*c.original = *c.app.DeepCopy()
	return nil
}

// pending is whether the claim's Job may not exist yet: its start is not recorded.
func (c *jobRun) pending(claim *locov1alpha1.JobRunRef) bool {
	status := c.app.Status.Job
	if claim.RequestedManually() {
		return !slices.Contains(status.StartedManualRuns, claim.RunID)
	}
	if c.app.Spec.JobSpec.Manual() {
		return false
	}
	return status.LastTick == nil || claim.ScheduledAt.After(status.LastTick.Time)
}

// settle releases a final or gone run's claim and finishes a claim an earlier reconcile left.
func (c *jobRun) settle(ctx context.Context) error {
	status := c.app.Status.Job
	claim := status.ActiveRun
	if claim == nil {
		return nil
	}
	job, err := c.r.claimedJob(ctx, c.app, claim)
	if err != nil {
		return err
	}
	if job != nil {
		c.started(claim)
		if job.Annotations[locov1alpha1.AnnotationJobOutcome] != "" {
			status.ActiveRun = nil
		}
		return nil
	}
	dropped := claim.RequestedManually() && !slices.Contains(c.app.Spec.JobSpec.ManualRuns, claim.RunID)
	if !c.pending(claim) || dropped {
		status.ActiveRun = nil
		return nil
	}
	if claim.RequestedManually() && slices.Contains(c.app.Spec.JobSpec.CancelRunIDs, claim.RunID) {
		status.ActiveRun = nil
		return c.cancelUnstarted(ctx, claim.RunID)
	}
	if !claim.RequestedManually() && c.now.Sub(claim.ScheduledAt.Time) > jobLateStart {
		if !c.app.Spec.JobSpec.Suspend {
			c.miss(locov1alpha1.JobMissedClusterDown, claim.ScheduledAt.Time, claim.ScheduledAt.Time)
		}
		status.LastTick = &claim.ScheduledAt
		status.ActiveRun = nil
		return nil
	}
	if err = c.r.createRunJob(ctx, c.app, *claim, c.envSecret); err != nil {
		return err
	}
	c.started(claim)
	return nil
}

// advance moves the cursor over the ticks due since LastTick and returns the one to start, if any.
func (c *jobRun) advance(backlogged bool) time.Time {
	spec, status := c.app.Spec.JobSpec, c.app.Status.Job
	if spec.Manual() {
		c.replaceSchedule()
		status.LastTick = nil
		return time.Time{}
	}
	scheduleChanged := status.Schedule != spec.Schedule || status.TimeZone != spec.TimeZone
	if status.LastTick == nil || scheduleChanged {
		c.replaceSchedule()
		return time.Time{}
	}
	first, last, count := c.schedule.Due(status.LastTick.Time, c.now)
	if count == 0 {
		return time.Time{}
	}
	if spec.Suspend {
		status.LastTick = &metav1.Time{Time: last}
		return time.Time{}
	}
	if reason := c.skipReason(last, backlogged); reason != "" {
		c.miss(reason, first, last)
		status.LastTick = &metav1.Time{Time: last}
		return time.Time{}
	}
	if count > 1 {
		_, previous, _ := c.schedule.Due(status.LastTick.Time, last.Add(-time.Nanosecond))
		c.miss(locov1alpha1.JobMissedClusterDown, first, previous)
		status.LastTick = &metav1.Time{Time: previous}
	}
	return last
}

// skipReason is why the newest due tick starts no run, or empty when it starts one.
func (c *jobRun) skipReason(tick time.Time, backlogged bool) locov1alpha1.JobMissedReason {
	switch {
	case c.app.Status.Job.ActiveRun != nil:
		return locov1alpha1.JobMissedStillRunning
	case backlogged:
		return locov1alpha1.JobMissedBacklog
	case c.now.Sub(tick) > jobLateStart:
		return locov1alpha1.JobMissedClusterDown
	}
	return ""
}

// replaceSchedule restarts the cursor at now and records the old schedule's unhandled ticks.
func (c *jobRun) replaceSchedule() {
	spec, status := c.app.Spec.JobSpec, c.app.Status.Job
	if status.LastTick != nil {
		if old, err := locov1alpha1.ParseCronSchedule(status.Schedule, status.TimeZone); err == nil && !spec.Suspend {
			first, last, _ := old.Due(status.LastTick.Time, c.now)
			status.Missed = addMissed(status.Missed, old, locov1alpha1.JobMissedScheduleChanged, first, last, "")
		}
	}
	status.Schedule, status.TimeZone = spec.Schedule, spec.TimeZone
	status.LastTick = &metav1.Time{Time: c.now}
}

// startManual cancels the queued manual runs the control plane stopped, then starts the oldest
// other one once no run is active.
func (c *jobRun) startManual(ctx context.Context, backlogged bool) error {
	spec, status := c.app.Spec.JobSpec, c.app.Status.Job
	var queued []string
	for _, id := range spec.ManualRuns {
		claimed := status.ActiveRun != nil && status.ActiveRun.RunID == id
		if slices.Contains(status.StartedManualRuns, id) || claimed {
			continue
		}
		if !slices.Contains(spec.CancelRunIDs, id) {
			queued = append(queued, id)
			continue
		}
		if err := c.cancelUnstarted(ctx, id); err != nil {
			return err
		}
	}
	if status.ActiveRun != nil || backlogged {
		return nil
	}
	for _, id := range queued {
		claim := locov1alpha1.JobRunRef{
			JobName: manualJobName(c.app, id), ScheduledAt: metav1.NewTime(c.now),
			RunID: id, Trigger: locov1alpha1.JobTriggerManual,
		}
		return c.start(ctx, claim)
	}
	return nil
}

// cancelUnstarted records a manual run canceled before it started as a Job that never runs.
func (c *jobRun) cancelUnstarted(ctx context.Context, runID string) error {
	claim := locov1alpha1.JobRunRef{
		JobName: manualJobName(c.app, runID), ScheduledAt: metav1.NewTime(c.now),
		RunID: runID, Trigger: locov1alpha1.JobTriggerManual,
	}
	job, err := c.r.desiredRunJob(c.app, claim, c.envSecret)
	if err != nil {
		return err
	}
	job.Spec.Suspend = new(true)
	job.Annotations[locov1alpha1.AnnotationJobOutcome] = string(locov1alpha1.JobCanceled)
	if err = c.r.createJob(ctx, c.app, claim, job); err != nil {
		return err
	}
	c.started(&claim)
	return nil
}

// start claims the run in status, creates its Job, then records the start.
func (c *jobRun) start(ctx context.Context, claim locov1alpha1.JobRunRef) error {
	c.app.Status.Job.ActiveRun = &claim
	if err := c.commit(ctx); err != nil {
		return fmt.Errorf("claim job run %s: %w", claim.JobName, err)
	}
	if err := c.r.createRunJob(ctx, c.app, claim, c.envSecret); err != nil {
		return err
	}
	c.started(&claim)
	return nil
}

func (c *jobRun) started(claim *locov1alpha1.JobRunRef) {
	status := c.app.Status.Job
	if claim.RequestedManually() {
		if !slices.Contains(status.StartedManualRuns, claim.RunID) {
			status.StartedManualRuns = append(status.StartedManualRuns, claim.RunID)
		}
		return
	}
	if status.LastTick == nil || claim.ScheduledAt.After(status.LastTick.Time) {
		status.LastTick = &metav1.Time{Time: claim.ScheduledAt.Time}
	}
}

// miss records the ticks in [first, last]; a StillRunning tick names the active run's Job.
func (c *jobRun) miss(reason locov1alpha1.JobMissedReason, first, last time.Time) {
	status := c.app.Status.Job
	blockedBy := ""
	if reason == locov1alpha1.JobMissedStillRunning {
		blockedBy = status.ActiveRun.JobName
	}
	status.Missed = addMissed(status.Missed, c.schedule, reason, first, last, blockedBy)
}

// addMissed appends the ticks in [first, last] and keeps the newest jobMissedLimit.
func addMissed(
	missed []locov1alpha1.JobMissedTick,
	schedule locov1alpha1.CronSchedule,
	reason locov1alpha1.JobMissedReason,
	first, last time.Time,
	blockedBy string,
) []locov1alpha1.JobMissedTick {
	for _, at := range schedule.Ticks(first, last, jobMissedLimit) {
		missed = append(
			missed,
			locov1alpha1.JobMissedTick{At: metav1.NewTime(at), Reason: reason, BlockedBy: blockedBy},
		)
	}
	return slices.Delete(missed, 0, max(0, len(missed)-jobMissedLimit))
}

// acceptJob reports the placement revision as installed: the schedule runs on this cluster.
func acceptJob(app *locov1alpha1.Placement) {
	revision, _ := app.PlacementRevision()
	app.Status.ReadyReplicas = 0
	app.Status.Rollout = &locov1alpha1.RolloutStatus{Available: true, Healthy: true, DeployedRevision: revision}
}

func laterOf(now time.Time, tick time.Time) time.Time {
	if tick.After(now) {
		return tick
	}
	return now
}

// runJobs lists the Jobs this Placement created, oldest first.
func runJobs(
	ctx context.Context,
	reader client.Reader,
	app *locov1alpha1.Placement,
) ([]batchv1.Job, error) {
	var list batchv1.JobList
	namespace := app.Namespace
	if err := reader.List(
		ctx,
		&list,
		client.InNamespace(namespace),
		client.MatchingLabels(managedLabels(app)),
	); err != nil {
		return nil, fmt.Errorf("list jobs in %s: %w", namespace, err)
	}
	jobs := slices.DeleteFunc(list.Items, func(job batchv1.Job) bool { return !ownedByPlacement(app, &job) })
	slices.SortFunc(jobs, func(a, b batchv1.Job) int {
		return a.CreationTimestamp.Compare(b.CreationTimestamp.Time)
	})
	return jobs, nil
}

// claimedJob reads the claim's Job, nil when none exists; a Job of that name for another run is an error.
func (r *PlacementReconciler) claimedJob(
	ctx context.Context,
	app *locov1alpha1.Placement,
	claim *locov1alpha1.JobRunRef,
) (*batchv1.Job, error) {
	job := &batchv1.Job{}
	key := client.ObjectKey{Namespace: app.Namespace, Name: claim.JobName}
	err := r.APIReader.Get(ctx, key, job)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get job %s: %w", key, err)
	}
	if !servesClaim(app, job, claim) {
		return nil, fmt.Errorf("%w: %s", errRunJobOwner, key)
	}
	return job, nil
}

func servesClaim(app *locov1alpha1.Placement, job *batchv1.Job, claim *locov1alpha1.JobRunRef) bool {
	return ownedByPlacement(app, job) && job.Labels[locov1alpha1.LabelJobRunID] == claim.RunID
}

// createRunJob creates the claim's Job with its run-report finalizer; the claim's own Job counts as created.
func (r *PlacementReconciler) createRunJob(
	ctx context.Context,
	app *locov1alpha1.Placement,
	claim locov1alpha1.JobRunRef,
	envSecret envSecretMount,
) error {
	job, err := r.desiredRunJob(app, claim, envSecret)
	if err != nil {
		return err
	}
	return r.createJob(ctx, app, claim, job)
}

// createJob creates job for the claim; the claim's own Job already existing counts as created.
func (r *PlacementReconciler) createJob(
	ctx context.Context,
	app *locov1alpha1.Placement,
	claim locov1alpha1.JobRunRef,
	job *batchv1.Job,
) error {
	err := r.Create(ctx, job)
	if apierrors.IsAlreadyExists(err) {
		existing, getErr := r.claimedJob(ctx, app, &claim)
		if getErr == nil && existing == nil {
			getErr = fmt.Errorf("job %s/%s vanished after a conflicting create", job.Namespace, job.Name)
		}
		return getErr
	}
	if err != nil {
		return fmt.Errorf("create job %s/%s: %w", job.Namespace, job.Name, err)
	}
	return nil
}

func (r *PlacementReconciler) desiredRunJob(
	app *locov1alpha1.Placement,
	claim locov1alpha1.JobRunRef,
	envSecret envSecretMount,
) (*batchv1.Job, error) {
	spec := app.Spec.JobSpec
	namespace := app.Namespace
	template := podTemplate(app, namespace, envSecret, r.Telemetry, &spec.Resources, corev1.RestartPolicyNever)
	template.WithLabels(map[string]string{labelRunJob: claim.JobName, locov1alpha1.LabelJobRunID: claim.RunID})
	raw, err := json.Marshal(template)
	if err != nil {
		return nil, fmt.Errorf("encode the pod template of job %s: %w", claim.JobName, err)
	}
	var podTemplate corev1.PodTemplateSpec
	if err = json.Unmarshal(raw, &podTemplate); err != nil {
		return nil, fmt.Errorf("decode the pod template of job %s: %w", claim.JobName, err)
	}

	placementID, revision, _ := app.Placement()
	labels := workloadLabels(app)
	labels[managed.LabelComponent] = componentJob
	labels[locov1alpha1.KeyPlacementID] = placementID
	labels[locov1alpha1.KeyPlacementRevision] = strconv.FormatInt(revision, 10)
	labels[locov1alpha1.LabelJobRunID] = claim.RunID
	annotations := map[string]string{
		locov1alpha1.AnnotationJobScheduledAt: claim.ScheduledAt.UTC().Format(time.RFC3339),
		locov1alpha1.AnnotationDeploymentID:   app.Spec.DeploymentID,
		locov1alpha1.AnnotationJobTrigger:     string(claim.Trigger),
	}
	return &batchv1.Job{
		Name:        claim.JobName,
		Namespace:   namespace,
		Labels:      labels,
		Annotations: annotations,
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(app, locov1alpha1.GroupVersion.WithKind("Placement")),
		},
		Finalizers: []string{locov1alpha1.FinalizerJobRunReport},
		Spec: batchv1.JobSpec{
			BackoffLimit:          new(spec.Retries),
			ActiveDeadlineSeconds: new(int64(spec.TimeoutSeconds)),
			PodReplacementPolicy:  new(batchv1.Failed),
			Template:              podTemplate,
		},
	}, nil
}

// observeRunJob records ended pods, suspends a canceled Job and sets the outcome once no pod runs.
func (r *PlacementReconciler) observeRunJob(
	ctx context.Context,
	app *locov1alpha1.Placement,
	job *batchv1.Job,
) error {
	if job.Annotations[locov1alpha1.AnnotationJobOutcome] != "" {
		return nil
	}
	// The pod cache can lag the Job's own status, and an outcome freezes the attempts it records.
	var pods corev1.PodList
	if err := r.APIReader.List(ctx, &pods, client.InNamespace(job.Namespace),
		client.MatchingLabels{labelRunJob: job.Name}); err != nil {
		return fmt.Errorf("list pods of job %s/%s: %w", job.Namespace, job.Name, err)
	}
	original := job.DeepCopy()
	attempts, err := jobAttempts(job)
	if err != nil {
		return err
	}
	running := 0
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
			running++
			continue
		}
		if !slices.ContainsFunc(
			attempts,
			func(a locov1alpha1.JobAttempt) bool { return a.PodUID == string(pod.UID) },
		) {
			attempts = append(attempts, endedAttempt(pod))
		}
	}
	slices.SortStableFunc(attempts, func(a, b locov1alpha1.JobAttempt) int {
		return ptr.Deref(a.StartedAt, metav1.Time{}).Compare(ptr.Deref(b.StartedAt, metav1.Time{}).Time)
	})
	if len(attempts) > 0 {
		raw, encodeErr := json.Marshal(attempts)
		if encodeErr != nil {
			return fmt.Errorf("encode attempts of job %s/%s: %w", job.Namespace, job.Name, encodeErr)
		}
		metav1.SetMetaDataAnnotation(&job.ObjectMeta, locov1alpha1.AnnotationJobAttempts, string(raw))
	}
	deleting := !job.DeletionTimestamp.IsZero()
	canceled := deleting || !app.DeletionTimestamp.IsZero() || cancelRequested(app.Spec.JobSpec, job)
	if canceled && !ptr.Deref(job.Spec.Suspend, false) {
		job.Spec.Suspend = new(true)
	}
	// The Job controller's own counts cover pods the cache has not seen yet.
	idle := running == 0 && (deleting || job.Status.Active == 0)
	cancellationFinished := canceled && (deleting || jobSuspended(job))
	if outcome := jobOutcome(job, cancellationFinished); outcome != "" && idle {
		metav1.SetMetaDataAnnotation(&job.ObjectMeta, locov1alpha1.AnnotationJobOutcome, string(outcome))
	}
	if equality.Semantic.DeepEqual(original, job) {
		return nil
	}
	if err = r.Patch(
		ctx,
		job,
		client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{}),
	); err != nil {
		return fmt.Errorf("record job %s/%s: %w", job.Namespace, job.Name, err)
	}
	return nil
}

func cancelRequested(spec *locov1alpha1.JobSpec, job *batchv1.Job) bool {
	if slices.Contains(spec.CancelJobUIDs, string(job.UID)) {
		return true
	}
	if job.Annotations[locov1alpha1.AnnotationJobTrigger] != string(locov1alpha1.JobTriggerManual) {
		return false
	}
	runID := job.Labels[locov1alpha1.LabelJobRunID]
	// The control plane drops a run id only once it holds the run's result: an unfinished dropped run was canceled.
	return slices.Contains(spec.CancelRunIDs, runID) || !slices.Contains(spec.ManualRuns, runID)
}

// jobSuspended is whether the Job controller has acted on the Job's suspension.
func jobSuspended(job *batchv1.Job) bool {
	if !ptr.Deref(job.Spec.Suspend, false) {
		return false
	}
	return slices.ContainsFunc(job.Status.Conditions, func(condition batchv1.JobCondition) bool {
		return condition.Type == batchv1.JobSuspended && condition.Status == corev1.ConditionTrue
	})
}

// jobOutcome reads the Job's terminal condition; a stopped canceled Job without one ends canceled.
func jobOutcome(job *batchv1.Job, canceled bool) locov1alpha1.JobOutcome {
	for _, condition := range job.Status.Conditions {
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batchv1.JobComplete:
			return locov1alpha1.JobSucceeded
		case batchv1.JobFailed:
			if condition.Reason == batchv1.JobReasonDeadlineExceeded {
				return locov1alpha1.JobTimedOut
			}
			return locov1alpha1.JobFailed
		}
	}
	if canceled {
		return locov1alpha1.JobCanceled
	}
	return ""
}

func jobAttempts(job *batchv1.Job) ([]locov1alpha1.JobAttempt, error) {
	var attempts []locov1alpha1.JobAttempt
	raw := job.Annotations[locov1alpha1.AnnotationJobAttempts]
	if raw == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(raw), &attempts); err != nil {
		return nil, fmt.Errorf("decode attempts of job %s/%s: %w", job.Namespace, job.Name, err)
	}
	return attempts, nil
}

func endedAttempt(pod *corev1.Pod) locov1alpha1.JobAttempt {
	attempt := locov1alpha1.JobAttempt{PodUID: string(pod.UID), PodName: pod.Name, StartedAt: pod.Status.StartTime}
	for _, status := range pod.Status.ContainerStatuses {
		if terminated := status.State.Terminated; terminated != nil {
			attempt.ExitCode = &terminated.ExitCode
			attempt.Reason = terminated.Reason
			attempt.FinishedAt = &terminated.FinishedAt
			if attempt.StartedAt == nil {
				attempt.StartedAt = &terminated.StartedAt
			}
		}
	}
	if attempt.Reason == "" {
		attempt.Reason = pod.Status.Reason
	}
	return attempt
}

// backlog counts finished Jobs still waiting for the control plane to save their result.
func backlog(jobs []batchv1.Job) int {
	held := 0
	for i := range jobs {
		job := &jobs[i]
		if job.Annotations[locov1alpha1.AnnotationJobOutcome] != "" &&
			controllerutil.ContainsFinalizer(job, locov1alpha1.FinalizerJobRunReport) {
			held++
		}
	}
	return held
}

// pruneRunJobs deletes reported Jobs past the newest jobKeptJobs once they are runJobRetention old.
func (r *PlacementReconciler) pruneRunJobs(ctx context.Context, jobs []batchv1.Job, now time.Time) (time.Time, error) {
	var next time.Time
	kept := 0
	for i := len(jobs) - 1; i >= 0; i-- {
		job := &jobs[i]
		reported := job.Annotations[locov1alpha1.AnnotationJobOutcome] != "" &&
			!controllerutil.ContainsFinalizer(job, locov1alpha1.FinalizerJobRunReport)
		if !reported || !job.DeletionTimestamp.IsZero() {
			continue
		}
		kept++
		if kept <= jobKeptJobs {
			continue
		}
		expires := job.CreationTimestamp.Add(runJobRetention)
		if now.Before(expires) {
			if next.IsZero() || expires.Before(next) {
				next = expires
			}
			continue
		}
		if err := r.deleteRunJob(ctx, job); err != nil {
			return time.Time{}, err
		}
	}
	return next, nil
}

func (r *PlacementReconciler) deleteRunJob(ctx context.Context, job *batchv1.Job) error {
	uid := job.UID
	err := r.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground),
		client.Preconditions{UID: &uid})
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete job %s/%s: %w", job.Namespace, job.Name, err)
	}
	return nil
}

// pruneJobEnvSecrets deletes version env Secrets that neither the current version nor an unfinished Job uses.
func (r *PlacementReconciler) pruneJobEnvSecrets(
	ctx context.Context,
	app *locov1alpha1.Placement,
	jobs []batchv1.Job,
) error {
	used := map[string]bool{}
	if app.DeletionTimestamp.IsZero() {
		if ref := app.Spec.Container().EnvSecretRef; ref != nil {
			used[locov1alpha1.PlacementEnvSecretName(&app.Spec, ref.Revision)] = true
		}
	}
	for i := range jobs {
		if jobs[i].Annotations[locov1alpha1.AnnotationJobOutcome] != "" {
			continue
		}
		for _, container := range jobs[i].Spec.Template.Spec.Containers {
			for _, source := range container.EnvFrom {
				if source.SecretRef != nil {
					used[source.SecretRef.Name] = true
				}
			}
		}
	}
	return r.pruneEnvSecrets(ctx, app, used)
}

func (r *PlacementReconciler) pruneEnvSecrets(
	ctx context.Context,
	app *locov1alpha1.Placement,
	used map[string]bool,
) error {
	unused, err := r.unusedEnvSecrets(ctx, app, used)
	if err != nil {
		return err
	}
	for i := range unused {
		secret := &unused[i]
		preconditions := client.Preconditions{UID: &secret.UID, ResourceVersion: &secret.ResourceVersion}
		err := r.Delete(ctx, secret, preconditions)
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("delete env secret %s/%s: %w", secret.Namespace, secret.Name, err)
		}
	}
	return nil
}

// unusedEnvSecrets lists the Placement's revision env Secrets that nothing in used mounts and no newer revision needs.
func (r *PlacementReconciler) unusedEnvSecrets(
	ctx context.Context,
	app *locov1alpha1.Placement,
	used map[string]bool,
) ([]corev1.Secret, error) {
	var secrets corev1.SecretList
	namespace := app.Namespace
	if err := r.List(
		ctx,
		&secrets,
		client.InNamespace(namespace),
		client.MatchingLabels(managedLabels(app)),
		client.HasLabels{locov1alpha1.KeyPlacementRevision},
	); err != nil {
		return nil, fmt.Errorf("list env secrets in %s: %w", namespace, err)
	}
	currentRevision, _ := app.PlacementRevision()
	var unused []corev1.Secret
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if !ownedByPlacement(app, secret) {
			continue
		}
		if used[secret.Name] {
			continue
		}
		revision, ok := locov1alpha1.EnvSecretRevision(secret.Labels)
		if !ok {
			return nil, fmt.Errorf("env secret %s/%s has no placement revision", namespace, secret.Name)
		}
		if secret.Name != locov1alpha1.PlacementEnvSecretName(&app.Spec, revision) {
			continue
		}
		if app.DeletionTimestamp.IsZero() && revision >= currentRevision {
			continue
		}
		unused = append(unused, *secret)
	}
	return unused, nil
}

// finishRunJobs cancels and deletes a deleting Placement's Jobs and reports whether all are gone.
func (r *PlacementReconciler) finishRunJobs(ctx context.Context, app *locov1alpha1.Placement) (bool, error) {
	// The cache can lag a Job created just before the deletion.
	jobs, err := runJobs(ctx, r.APIReader, app)
	if err != nil {
		return false, err
	}
	for i := range jobs {
		job := &jobs[i]
		if err = r.observeRunJob(ctx, app, job); err != nil {
			return false, err
		}
		if job.Annotations[locov1alpha1.AnnotationJobOutcome] != "" && job.DeletionTimestamp.IsZero() {
			if err = r.deleteRunJob(ctx, job); err != nil {
				return false, err
			}
		}
	}
	if err = r.pruneJobEnvSecrets(ctx, app, jobs); err != nil {
		return false, err
	}
	return len(jobs) == 0, nil
}

func runJobName(app *locov1alpha1.Placement, tick time.Time) string {
	return locov1alpha1.PlacementName(app.Spec.ResourceID) + "-" + strconv.FormatInt(tick.Unix()/60, 10)
}

func manualJobName(app *locov1alpha1.Placement, runID string) string {
	sum := sha256.Sum256([]byte(runID))
	suffix := new(big.Int).SetBytes(sum[:]).Text(36)
	return locov1alpha1.PlacementName(app.Spec.ResourceID) + "-m" + suffix[:manualJobSuffix]
}

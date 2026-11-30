package controller

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/team-loco/loco/controller/internal/managed"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// cronLateStart is how late a tick may still start its run; later ticks are missed.
	cronLateStart = 5 * time.Minute
	// cronBacklog is how many finished runs may wait for their report before new ticks are missed.
	cronBacklog = 100
	// cronKeptJobs is how many reported Jobs stay for their logs and pod metadata, newest first.
	cronKeptJobs = 10
	// cronJobRetention is how long a reported Job beyond the kept ones stays.
	cronJobRetention = time.Hour
	// cronMissedLimit bounds the missed ranges status holds until the control plane acknowledges them.
	cronMissedLimit = 50
	// cronDeletionRequeue is how often a deleting cron Application checks its Jobs are gone.
	cronDeletionRequeue = 5 * time.Second
	// labelCronJob selects the pods of one cron Job.
	labelCronJob = "loco.io/cron-job"
	// manualJobSuffix is how many base-36 characters of the run id hash name a manual Job.
	manualJobSuffix = 10
	componentCron   = "cron"
)

var errCronJobOwner = errors.New("a Job of the same name belongs to another run")

// reconcileCron starts the runs the schedule and the manual requests ask for, one at a time.
// Each claim is written to status before its Job exists, and each status write is guarded by the
// Application's resourceVersion, so a restart or a leader change never starts or skips a tick twice.
func (r *ApplicationReconciler) reconcileCron(
	ctx context.Context,
	app *locov1alpha1.Application,
	original *locov1alpha1.Application,
	envSecret envSecretMount,
) (ctrl.Result, error) {
	spec := app.Spec.CronSpec
	schedule, err := locov1alpha1.ParseCronSchedule(spec.Schedule, spec.TimeZone)
	if err != nil {
		return ctrl.Result{}, err
	}
	now := r.Clock.Now()
	if app.Status.Cron == nil {
		app.Status.Cron = &locov1alpha1.CronStatus{}
	}
	run := cronRun{r: r, app: app, original: original, envSecret: envSecret, schedule: schedule, now: now}

	jobs, err := r.cronJobs(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	for i := range jobs {
		if err = r.observeCronJob(ctx, app, &jobs[i]); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err = run.release(ctx, jobs); err != nil {
		return ctrl.Result{}, err
	}
	if err = run.resume(ctx); err != nil {
		return ctrl.Result{}, err
	}
	backlogged := backlog(jobs) >= cronBacklog
	if tick := run.advance(backlogged); !tick.IsZero() {
		claim := locov1alpha1.CronRunRef{JobName: cronJobName(app, tick), ScheduledAt: metav1.NewTime(tick)}
		if err = run.start(ctx, claim); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err = run.startManual(ctx, backlogged); err != nil {
		return ctrl.Result{}, err
	}

	status := app.Status.Cron
	status.StartedManualRuns = slices.DeleteFunc(status.StartedManualRuns, func(id string) bool {
		return !slices.Contains(spec.ManualRuns, id)
	})
	status.NextTick = nil
	if !spec.Suspend {
		status.NextTick = &metav1.Time{Time: schedule.Next(laterOf(now, status.LastTick.Time))}
	}
	if err = r.pruneCronJobs(ctx, jobs, now); err != nil {
		return ctrl.Result{}, err
	}
	if err = r.pruneCronEnvSecrets(ctx, app, jobs); err != nil {
		return ctrl.Result{}, err
	}
	acceptCron(app)
	if status.NextTick == nil {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{RequeueAfter: max(status.NextTick.Sub(now), time.Nanosecond)}, nil
}

// cronRun carries one reconcile's view of a cron Application through its claim steps.
type cronRun struct {
	r         *ApplicationReconciler
	app       *locov1alpha1.Application
	original  *locov1alpha1.Application
	envSecret envSecretMount
	schedule  locov1alpha1.CronSchedule
	now       time.Time
}

// commit writes status now, guarded by the resourceVersion the Application was read at.
func (c *cronRun) commit(ctx context.Context) error {
	if err := c.r.patchStatus(ctx, c.app, c.original); err != nil {
		return err
	}
	*c.original = *c.app.DeepCopy()
	return nil
}

// release drops the claim of a started run whose Job is final or gone.
func (c *cronRun) release(ctx context.Context, jobs []batchv1.Job) error {
	status := c.app.Status.Cron
	active := status.ActiveRun
	if active == nil || c.pending(active) {
		return nil
	}
	for i := range jobs {
		if jobs[i].Name == active.JobName {
			if jobs[i].Annotations[locov1alpha1.AnnotationCronOutcome] != "" {
				status.ActiveRun = nil
			}
			return nil
		}
	}
	job := &batchv1.Job{}
	key := client.ObjectKey{Namespace: c.r.environmentNamespace(c.app), Name: active.JobName}
	err := c.r.APIReader.Get(ctx, key, job)
	if apierrors.IsNotFound(err) {
		status.ActiveRun = nil
		return nil
	}
	if err != nil {
		return fmt.Errorf("get cron job %s: %w", key, err)
	}
	if job.Annotations[locov1alpha1.AnnotationCronOutcome] != "" {
		status.ActiveRun = nil
	}
	return nil
}

// pending is whether the claim's Job may not exist yet: its start is not recorded.
func (c *cronRun) pending(claim *locov1alpha1.CronRunRef) bool {
	status := c.app.Status.Cron
	if claim.RunID != "" {
		return !slices.Contains(status.StartedManualRuns, claim.RunID)
	}
	return status.LastTick == nil || claim.ScheduledAt.After(status.LastTick.Time)
}

// resume finishes a claim an earlier reconcile wrote but did not see through.
func (c *cronRun) resume(ctx context.Context) error {
	status := c.app.Status.Cron
	claim := status.ActiveRun
	if claim == nil || !c.pending(claim) {
		return nil
	}
	exists, err := c.r.cronJobExists(ctx, c.app, claim)
	if err != nil {
		return err
	}
	if exists {
		c.started(claim)
		return nil
	}
	if claim.RunID != "" && !slices.Contains(c.app.Spec.CronSpec.ManualRuns, claim.RunID) {
		status.ActiveRun = nil
		return nil
	}
	if claim.RunID == "" && c.now.Sub(claim.ScheduledAt.Time) > cronLateStart {
		c.miss(locov1alpha1.CronMissedClusterDown, claim.ScheduledAt.Time, claim.ScheduledAt.Time, 1)
		status.LastTick = &claim.ScheduledAt
		status.ActiveRun = nil
		return nil
	}
	if err = c.r.createCronJob(ctx, c.app, *claim, c.envSecret); err != nil {
		return err
	}
	c.started(claim)
	return nil
}

// advance moves the cursor over the ticks due since LastTick and returns the one to start, if any.
func (c *cronRun) advance(backlogged bool) time.Time {
	spec, status := c.app.Spec.CronSpec, c.app.Status.Cron
	if status.LastTick == nil || status.Schedule != spec.Schedule || status.TimeZone != spec.TimeZone {
		c.replaceSchedule()
		return time.Time{}
	}
	first, last, count := c.schedule.Due(status.LastTick.Time, c.now)
	if count == 0 {
		return time.Time{}
	}
	if reason := c.skipReason(last, backlogged); reason != "" {
		c.miss(reason, first, last, count)
		status.LastTick = &metav1.Time{Time: last}
		return time.Time{}
	}
	if count > 1 {
		_, previous, missed := c.schedule.Due(status.LastTick.Time, last.Add(-time.Nanosecond))
		c.miss(locov1alpha1.CronMissedClusterDown, first, previous, missed)
		status.LastTick = &metav1.Time{Time: previous}
	}
	return last
}

// skipReason is why the newest due tick starts no run, or empty when it starts one.
func (c *cronRun) skipReason(tick time.Time, backlogged bool) locov1alpha1.CronMissedReason {
	switch {
	case c.app.Spec.CronSpec.Suspend:
		return locov1alpha1.CronMissedPaused
	case c.app.Status.Cron.ActiveRun != nil:
		return locov1alpha1.CronMissedStillRunning
	case backlogged:
		return locov1alpha1.CronMissedBacklog
	case c.now.Sub(tick) > cronLateStart:
		return locov1alpha1.CronMissedClusterDown
	}
	return ""
}

// replaceSchedule starts the cursor at now for a first or changed schedule; the old schedule's
// unhandled ticks become one missed range.
func (c *cronRun) replaceSchedule() {
	spec, status := c.app.Spec.CronSpec, c.app.Status.Cron
	if status.LastTick != nil {
		if old, err := locov1alpha1.ParseCronSchedule(status.Schedule, status.TimeZone); err == nil {
			if first, last, count := old.Due(status.LastTick.Time, c.now); count > 0 {
				reason := locov1alpha1.CronMissedScheduleChanged
				status.Missed = addMissed(status.Missed, old, reason, first, last, count)
			}
		}
	}
	status.Schedule, status.TimeZone = spec.Schedule, spec.TimeZone
	status.LastTick = &metav1.Time{Time: c.now}
}

// startManual starts the oldest queued manual run once no run is active.
func (c *cronRun) startManual(ctx context.Context, backlogged bool) error {
	spec, status := c.app.Spec.CronSpec, c.app.Status.Cron
	if status.ActiveRun != nil || spec.Suspend || backlogged {
		return nil
	}
	for _, id := range spec.ManualRuns {
		if slices.Contains(status.StartedManualRuns, id) {
			continue
		}
		claim := locov1alpha1.CronRunRef{
			JobName: manualJobName(c.app, id), ScheduledAt: metav1.NewTime(c.now), RunID: id,
		}
		return c.start(ctx, claim)
	}
	return nil
}

// start claims the run in status, creates its Job, then records the start.
func (c *cronRun) start(ctx context.Context, claim locov1alpha1.CronRunRef) error {
	c.app.Status.Cron.ActiveRun = &claim
	if err := c.commit(ctx); err != nil {
		return fmt.Errorf("claim cron run %s: %w", claim.JobName, err)
	}
	if err := c.r.createCronJob(ctx, c.app, claim, c.envSecret); err != nil {
		return err
	}
	c.started(&claim)
	return nil
}

func (c *cronRun) started(claim *locov1alpha1.CronRunRef) {
	status := c.app.Status.Cron
	if claim.RunID != "" {
		if !slices.Contains(status.StartedManualRuns, claim.RunID) {
			status.StartedManualRuns = append(status.StartedManualRuns, claim.RunID)
		}
		return
	}
	status.LastTick = &metav1.Time{Time: claim.ScheduledAt.Time}
}

func (c *cronRun) miss(reason locov1alpha1.CronMissedReason, from, to time.Time, count int) {
	status := c.app.Status.Cron
	status.Missed = addMissed(status.Missed, c.schedule, reason, from, to, count)
}

// addMissed appends a missed range, extending the newest one when it has the same reason and
// ends on the tick before from, and keeps the newest cronMissedLimit ranges.
func addMissed(
	missed []locov1alpha1.CronMissedRange,
	schedule locov1alpha1.CronSchedule,
	reason locov1alpha1.CronMissedReason,
	from, to time.Time,
	count int,
) []locov1alpha1.CronMissedRange {
	if n := len(missed); n > 0 {
		newest := &missed[n-1]
		if newest.Reason == reason && schedule.Next(newest.To.Time).Equal(from) {
			newest.To = metav1.NewTime(to)
			newest.Count += int32(count)
			return missed
		}
	}
	missed = append(missed, locov1alpha1.CronMissedRange{
		From: metav1.NewTime(from), To: metav1.NewTime(to), Count: int32(count), Reason: reason,
	})
	if len(missed) > cronMissedLimit {
		missed = slices.Delete(missed, 0, len(missed)-cronMissedLimit)
	}
	return missed
}

// acceptCron reports the placement revision as installed: the schedule runs on this cluster.
func acceptCron(app *locov1alpha1.Application) {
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

// cronJobs lists the Jobs this Application created, oldest first.
func (r *ApplicationReconciler) cronJobs(ctx context.Context, app *locov1alpha1.Application) ([]batchv1.Job, error) {
	var list batchv1.JobList
	namespace := r.environmentNamespace(app)
	if err := r.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabels(managedLabels(app))); err != nil {
		return nil, fmt.Errorf("list cron jobs in %s: %w", namespace, err)
	}
	jobs := slices.DeleteFunc(list.Items, func(job batchv1.Job) bool { return !ownedByApp(app, &job) })
	slices.SortFunc(jobs, func(a, b batchv1.Job) int {
		return a.CreationTimestamp.Compare(b.CreationTimestamp.Time)
	})
	return jobs, nil
}

// cronJobExists reports whether the claim's Job was created; a Job of that name for another run is an error.
func (r *ApplicationReconciler) cronJobExists(
	ctx context.Context,
	app *locov1alpha1.Application,
	claim *locov1alpha1.CronRunRef,
) (bool, error) {
	job := &batchv1.Job{}
	key := client.ObjectKey{Namespace: r.environmentNamespace(app), Name: claim.JobName}
	err := r.APIReader.Get(ctx, key, job)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get cron job %s: %w", key, err)
	}
	if !servesClaim(app, job, claim) {
		return false, fmt.Errorf("%w: %s", errCronJobOwner, key)
	}
	return true, nil
}

func servesClaim(app *locov1alpha1.Application, job *batchv1.Job, claim *locov1alpha1.CronRunRef) bool {
	if !ownedByApp(app, job) || job.Labels[locov1alpha1.LabelCronRunID] != claim.RunID {
		return false
	}
	return claim.RunID != "" ||
		job.Annotations[locov1alpha1.AnnotationCronScheduledAt] == claim.ScheduledAt.UTC().Format(time.RFC3339)
}

// createCronJob creates the claim's Job with the run-report finalizer already set; a Job the claim
// already created counts as created.
func (r *ApplicationReconciler) createCronJob(
	ctx context.Context,
	app *locov1alpha1.Application,
	claim locov1alpha1.CronRunRef,
	envSecret envSecretMount,
) error {
	job, err := r.desiredCronJob(app, claim, envSecret)
	if err != nil {
		return err
	}
	err = r.Create(ctx, job)
	if apierrors.IsAlreadyExists(err) {
		exists, existsErr := r.cronJobExists(ctx, app, &claim)
		if existsErr == nil && !exists {
			existsErr = fmt.Errorf("cron job %s/%s vanished after a conflicting create", job.Namespace, job.Name)
		}
		return existsErr
	}
	if err != nil {
		return fmt.Errorf("create cron job %s/%s: %w", job.Namespace, job.Name, err)
	}
	return nil
}

func (r *ApplicationReconciler) desiredCronJob(
	app *locov1alpha1.Application,
	claim locov1alpha1.CronRunRef,
	envSecret envSecretMount,
) (*batchv1.Job, error) {
	spec := app.Spec.CronSpec
	namespace := r.environmentNamespace(app)
	template := podTemplate(app, namespace, envSecret, r.Telemetry, &spec.Resources, corev1.RestartPolicyNever)
	template.WithLabels(map[string]string{labelCronJob: claim.JobName})
	raw, err := json.Marshal(template)
	if err != nil {
		return nil, fmt.Errorf("encode the pod template of cron job %s: %w", claim.JobName, err)
	}
	var podTemplate corev1.PodTemplateSpec
	if err = json.Unmarshal(raw, &podTemplate); err != nil {
		return nil, fmt.Errorf("decode the pod template of cron job %s: %w", claim.JobName, err)
	}

	placementID, revision, _ := app.Placement()
	labels := workloadLabels(app)
	labels[managed.LabelComponent] = componentCron
	labels[locov1alpha1.KeyPlacementID] = placementID
	labels[locov1alpha1.KeyPlacementRevision] = strconv.FormatInt(revision, 10)
	if claim.RunID != "" {
		labels[locov1alpha1.LabelCronRunID] = claim.RunID
	}
	annotations := ownerAnnotations(app)
	annotations[locov1alpha1.AnnotationCronScheduledAt] = claim.ScheduledAt.UTC().Format(time.RFC3339)
	annotations[locov1alpha1.AnnotationDeploymentID] = app.Spec.DeploymentID
	return &batchv1.Job{
		Name:        claim.JobName,
		Namespace:   namespace,
		Labels:      labels,
		Annotations: annotations,
		Finalizers:  []string{locov1alpha1.FinalizerCronRunReport},
		Spec: batchv1.JobSpec{
			BackoffLimit:          new(spec.Retries),
			ActiveDeadlineSeconds: new(int64(spec.TimeoutSeconds)),
			PodReplacementPolicy:  new(batchv1.Failed),
			Template:              podTemplate,
		},
	}, nil
}

// observeCronJob records the Job's ended pods, stops it when canceled, and marks its outcome once
// no pod of it runs.
func (r *ApplicationReconciler) observeCronJob(
	ctx context.Context,
	app *locov1alpha1.Application,
	job *batchv1.Job,
) error {
	if job.Annotations[locov1alpha1.AnnotationCronOutcome] != "" {
		return nil
	}
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(job.Namespace),
		client.MatchingLabels{labelCronJob: job.Name}); err != nil {
		return fmt.Errorf("list pods of cron job %s/%s: %w", job.Namespace, job.Name, err)
	}
	original := job.DeepCopy()
	attempts, err := cronAttempts(job)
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
			func(a locov1alpha1.CronAttempt) bool { return a.PodUID == string(pod.UID) },
		) {
			attempts = append(attempts, endedAttempt(pod))
		}
	}
	slices.SortStableFunc(attempts, func(a, b locov1alpha1.CronAttempt) int {
		return ptr.Deref(a.StartedAt, metav1.Time{}).Compare(ptr.Deref(b.StartedAt, metav1.Time{}).Time)
	})
	if len(attempts) > 0 {
		raw, encodeErr := json.Marshal(attempts)
		if encodeErr != nil {
			return fmt.Errorf("encode attempts of cron job %s/%s: %w", job.Namespace, job.Name, encodeErr)
		}
		metav1.SetMetaDataAnnotation(&job.ObjectMeta, locov1alpha1.AnnotationCronAttempts, string(raw))
	}
	canceled := !app.DeletionTimestamp.IsZero() || slices.Contains(app.Spec.CronSpec.CancelJobUIDs, string(job.UID))
	if canceled && !ptr.Deref(job.Spec.Suspend, false) {
		job.Spec.Suspend = new(true)
	}
	if outcome := jobOutcome(job, canceled); outcome != "" && running == 0 {
		metav1.SetMetaDataAnnotation(&job.ObjectMeta, locov1alpha1.AnnotationCronOutcome, string(outcome))
	}
	if equalJobs(original, job) {
		return nil
	}
	if err = r.Patch(
		ctx,
		job,
		client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{}),
	); err != nil {
		return fmt.Errorf("record cron job %s/%s: %w", job.Namespace, job.Name, err)
	}
	return nil
}

func equalJobs(a, b *batchv1.Job) bool {
	return ptr.Deref(a.Spec.Suspend, false) == ptr.Deref(b.Spec.Suspend, false) &&
		a.Annotations[locov1alpha1.AnnotationCronAttempts] == b.Annotations[locov1alpha1.AnnotationCronAttempts] &&
		a.Annotations[locov1alpha1.AnnotationCronOutcome] == b.Annotations[locov1alpha1.AnnotationCronOutcome]
}

// jobOutcome reads the Job's terminal condition; a canceled Job without one ends canceled.
func jobOutcome(job *batchv1.Job, canceled bool) locov1alpha1.CronOutcome {
	for _, condition := range job.Status.Conditions {
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batchv1.JobComplete:
			return locov1alpha1.CronSucceeded
		case batchv1.JobFailed:
			if condition.Reason == batchv1.JobReasonDeadlineExceeded {
				return locov1alpha1.CronTimedOut
			}
			return locov1alpha1.CronFailed
		}
	}
	if canceled {
		return locov1alpha1.CronCanceled
	}
	return ""
}

func cronAttempts(job *batchv1.Job) ([]locov1alpha1.CronAttempt, error) {
	var attempts []locov1alpha1.CronAttempt
	raw := job.Annotations[locov1alpha1.AnnotationCronAttempts]
	if raw == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(raw), &attempts); err != nil {
		return nil, fmt.Errorf("decode attempts of cron job %s/%s: %w", job.Namespace, job.Name, err)
	}
	return attempts, nil
}

func endedAttempt(pod *corev1.Pod) locov1alpha1.CronAttempt {
	attempt := locov1alpha1.CronAttempt{PodUID: string(pod.UID), PodName: pod.Name, StartedAt: pod.Status.StartTime}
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
		if job.Annotations[locov1alpha1.AnnotationCronOutcome] != "" &&
			controllerutil.ContainsFinalizer(job, locov1alpha1.FinalizerCronRunReport) {
			held++
		}
	}
	return held
}

// pruneCronJobs deletes reported Jobs past the newest cronKeptJobs once they are cronJobRetention old.
func (r *ApplicationReconciler) pruneCronJobs(ctx context.Context, jobs []batchv1.Job, now time.Time) error {
	kept := 0
	for i := len(jobs) - 1; i >= 0; i-- {
		job := &jobs[i]
		reported := job.Annotations[locov1alpha1.AnnotationCronOutcome] != "" &&
			!controllerutil.ContainsFinalizer(job, locov1alpha1.FinalizerCronRunReport)
		if !reported || !job.DeletionTimestamp.IsZero() {
			continue
		}
		kept++
		if kept <= cronKeptJobs || now.Sub(job.CreationTimestamp.Time) < cronJobRetention {
			continue
		}
		if err := r.deleteCronJob(ctx, job); err != nil {
			return err
		}
	}
	return nil
}

func (r *ApplicationReconciler) deleteCronJob(ctx context.Context, job *batchv1.Job) error {
	uid := job.UID
	err := r.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground),
		client.Preconditions{UID: &uid})
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete cron job %s/%s: %w", job.Namespace, job.Name, err)
	}
	return nil
}

// pruneCronEnvSecrets deletes the per-version env Secrets neither the current version nor an
// unfinished Job uses.
func (r *ApplicationReconciler) pruneCronEnvSecrets(
	ctx context.Context,
	app *locov1alpha1.Application,
	jobs []batchv1.Job,
) error {
	used := map[string]bool{}
	if app.DeletionTimestamp.IsZero() {
		if ref := app.Spec.Container().EnvSecretRef; ref != nil {
			used[cronEnvSecretName(app, ref.Revision)] = true
		}
	}
	for i := range jobs {
		if jobs[i].Annotations[locov1alpha1.AnnotationCronOutcome] != "" {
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
	var secrets corev1.SecretList
	namespace := r.environmentNamespace(app)
	if err := r.List(
		ctx,
		&secrets,
		client.InNamespace(namespace),
		client.MatchingLabels(managedLabels(app)),
	); err != nil {
		return fmt.Errorf("list env secrets in %s: %w", namespace, err)
	}
	prefix := cronEnvSecretPrefix(app)
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if !strings.HasPrefix(secret.Name, prefix) || used[secret.Name] || !ownedByApp(app, secret) {
			continue
		}
		err := r.Delete(ctx, secret)
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("delete env secret %s/%s: %w", namespace, secret.Name, err)
		}
	}
	return nil
}

// finishCronJobs cancels every unfinished Job of a deleting Application and deletes its Jobs; it
// reports whether they are all gone, which needs the agent to have released every one.
func (r *ApplicationReconciler) finishCronJobs(ctx context.Context, app *locov1alpha1.Application) (bool, error) {
	jobs, err := r.cronJobs(ctx, app)
	if err != nil {
		return false, err
	}
	for i := range jobs {
		job := &jobs[i]
		if err = r.observeCronJob(ctx, app, job); err != nil {
			return false, err
		}
		if job.Annotations[locov1alpha1.AnnotationCronOutcome] != "" && job.DeletionTimestamp.IsZero() {
			if err = r.deleteCronJob(ctx, job); err != nil {
				return false, err
			}
		}
	}
	if err = r.pruneCronEnvSecrets(ctx, app, jobs); err != nil {
		return false, err
	}
	return len(jobs) == 0, nil
}

func cronJobName(app *locov1alpha1.Application, tick time.Time) string {
	return locov1alpha1.WorkloadName(app.Spec.ResourceID) + "-" + strconv.FormatInt(tick.Unix()/60, 10)
}

func manualJobName(app *locov1alpha1.Application, runID string) string {
	sum := sha256.Sum256([]byte(runID))
	suffix := new(big.Int).SetBytes(sum[:]).Text(36)
	return locov1alpha1.WorkloadName(app.Spec.ResourceID) + "-m" + suffix[:manualJobSuffix]
}

func cronEnvSecretPrefix(app *locov1alpha1.Application) string {
	return getEnvSecretName(app) + "-r"
}

func cronEnvSecretName(app *locov1alpha1.Application, revision int64) string {
	return cronEnvSecretPrefix(app) + strconv.FormatInt(revision, 10)
}

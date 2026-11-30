package cronwatch

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testAgentNamespace = "loco-system"
	testJobNamespace   = "ws-env"
	testPlacementID    = "00000000-0000-0000-0000-000000000001"
	testDeploymentID   = "00000000-0000-0000-0000-000000000002"
	testRunID          = "00000000-0000-0000-0000-000000000003"
	testJobUID         = "job-uid"
)

var testTick = time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)

func cronApp(lastTick time.Time) *locoControllerV1.Application {
	return &locoControllerV1.Application{
		Name:      locoControllerV1.ApplicationName(testPlacementID),
		Namespace: testAgentNamespace,
		Spec: locoControllerV1.ApplicationSpec{
			Type:     locoControllerV1.ResourceTypeCron,
			CronSpec: &locoControllerV1.CronSpec{Schedule: "0 3 * * *"},
		},
		Status: locoControllerV1.ApplicationStatus{
			Cron: &locoControllerV1.CronStatus{LastTick: &metav1.Time{Time: lastTick}},
		},
	}
}

func cronJob(runID string, outcome locoControllerV1.CronOutcome) *batchv1.Job {
	job := &batchv1.Job{
		Name:      "resource-abc-29405700",
		Namespace: testJobNamespace,
		UID:       testJobUID,
		Labels: map[string]string{
			locolabels.LabelManagedBy:       locolabels.ControllerManagedBy,
			locoControllerV1.KeyPlacementID: testPlacementID,
		},
		Annotations: map[string]string{
			locolabels.AnnotationApplicationNamespace:  testAgentNamespace,
			locolabels.AnnotationApplicationName:       locoControllerV1.ApplicationName(testPlacementID),
			locoControllerV1.AnnotationCronScheduledAt: testTick.Format(time.RFC3339),
			locoControllerV1.AnnotationDeploymentID:    testDeploymentID,
		},
		Finalizers: []string{locoControllerV1.FinalizerCronRunReport},
		Status:     batchv1.JobStatus{StartTime: &metav1.Time{Time: testTick.Add(time.Second)}},
	}
	if runID != "" {
		job.Labels[locoControllerV1.LabelCronRunID] = runID
	}
	if outcome != "" {
		job.Annotations[locoControllerV1.AnnotationCronOutcome] = string(outcome)
	}
	return job
}

func newTestWatcher(t *testing.T, objects ...client.Object) (*Watcher, client.Client) {
	t.Helper()
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	return New(c, testAgentNamespace), c
}

func holdsFinalizer(t *testing.T, c client.Client, job *batchv1.Job) bool {
	t.Helper()
	live := &batchv1.Job{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(job), live); err != nil {
		t.Fatal(err)
	}
	return controllerutil.ContainsFinalizer(live, locoControllerV1.FinalizerCronRunReport)
}

func ack(outcome deploymentv1.CronRunOutcome) *agentv1.CronRunAck {
	return &agentv1.CronRunAck{JobUid: testJobUID, Outcome: outcome}
}

func TestReportDescribesAFinishedRunFromTheControllersRecord(t *testing.T) {
	job := cronJob("", locoControllerV1.CronFailed)
	ended := metav1.NewTime(testTick.Add(time.Minute))
	attempts, err := json.Marshal([]locoControllerV1.CronAttempt{{
		PodUID: "pod-a", PodName: "pod-a-name", StartedAt: job.Status.StartTime, FinishedAt: &ended,
		ExitCode: new(int32(3)), Reason: "Error",
	}})
	if err != nil {
		t.Fatal(err)
	}
	job.Annotations[locoControllerV1.AnnotationCronAttempts] = string(attempts)
	job.Status.Conditions = []batchv1.JobCondition{{
		Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: ended,
		Message: "Job has reached the specified backoff limit",
	}}
	w, _ := newTestWatcher(t)
	var reports []*agentv1.CronRunReport
	w.Attach(func(r *agentv1.CronRunReport) { reports = append(reports, r) })

	w.observe(job)

	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	got := reports[0]
	if got.GetOutcome() != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_FAILED ||
		got.GetPlacementId() != testPlacementID || got.GetDeploymentId() != testDeploymentID ||
		!got.GetScheduledAt().AsTime().Equal(testTick) || !got.GetFinishedAt().AsTime().Equal(ended.Time) ||
		got.GetMessage() != "Job has reached the specified backoff limit" {
		t.Fatalf("report = %v", got)
	}
	if len(got.GetAttempts()) != 1 || got.GetAttempts()[0].GetExitCode() != 3 {
		t.Fatalf("attempts = %v, want one attempt that exited 3", got.GetAttempts())
	}
}

func TestReportOfARunningJobHasNoEnd(t *testing.T) {
	w, _ := newTestWatcher(t)
	var reports []*agentv1.CronRunReport
	w.Attach(func(r *agentv1.CronRunReport) { reports = append(reports, r) })

	w.observe(cronJob(testRunID, ""))

	if len(reports) != 1 || reports[0].GetOutcome() != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING ||
		reports[0].GetFinishedAt() != nil || reports[0].GetRunId() != testRunID {
		t.Fatalf("reports = %v, want one running report of the manual run", reports)
	}
}

func TestReconnectReplaysOnlyJobsThatHoldTheFinalizer(t *testing.T) {
	w, _ := newTestWatcher(t)
	held := cronJob("", "")
	released := cronJob("", locoControllerV1.CronSucceeded)
	released.UID = "released"
	released.Finalizers = nil
	w.observe(held)
	w.observe(released)

	var replayed []*agentv1.CronRunReport
	w.Attach(func(r *agentv1.CronRunReport) { replayed = append(replayed, r) })()

	if len(replayed) != 1 || replayed[0].GetJobUid() != testJobUID {
		t.Fatalf("replayed = %v, want only the held Job", replayed)
	}
}

func TestFinalizerComesOffOnlyAfterATerminalAck(t *testing.T) {
	job := cronJob("", locoControllerV1.CronSucceeded)
	w, c := newTestWatcher(t, job, cronApp(testTick))
	w.observe(job)

	w.Acknowledge(ack(deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING))
	w.releaseAcked(t.Context())
	if !holdsFinalizer(t, c, job) {
		t.Fatal("a running ack released the Job")
	}

	w.Acknowledge(ack(deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED))
	w.releaseAcked(t.Context())
	if holdsFinalizer(t, c, job) {
		t.Fatal("a terminal ack left the finalizer")
	}
}

func TestFinalizerWaitsForTheControllerToMovePastTheClaim(t *testing.T) {
	cases := map[string]struct {
		runID   string
		pending func(*locoControllerV1.Application)
		passed  func(*locoControllerV1.Application)
	}{
		"scheduled run whose tick is ahead of the cursor": {
			pending: func(app *locoControllerV1.Application) {
				app.Status.Cron.LastTick = &metav1.Time{Time: testTick.Add(-time.Hour)}
			},
			passed: func(app *locoControllerV1.Application) {
				app.Status.Cron.LastTick = &metav1.Time{Time: testTick}
			},
		},
		"manual run not yet recorded as started": {
			runID: testRunID,
			pending: func(app *locoControllerV1.Application) {
				app.Spec.CronSpec.ManualRuns = []string{testRunID}
			},
			passed: func(app *locoControllerV1.Application) {
				app.Status.Cron.StartedManualRuns = []string{testRunID}
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			job := cronJob(tc.runID, locoControllerV1.CronSucceeded)
			app := cronApp(testTick)
			tc.pending(app)
			w, c := newTestWatcher(t, job, app)
			w.observe(job)

			w.Acknowledge(ack(deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED))
			w.releaseAcked(t.Context())
			if !holdsFinalizer(t, c, job) {
				t.Fatal("released a Job the controller could create again")
			}

			live := &locoControllerV1.Application{}
			if err := c.Get(t.Context(), client.ObjectKeyFromObject(app), live); err != nil {
				t.Fatal(err)
			}
			tc.passed(live)
			if err := c.Update(t.Context(), live); err != nil {
				t.Fatal(err)
			}
			w.releaseAcked(t.Context())
			if holdsFinalizer(t, c, job) {
				t.Fatal("the retry left the finalizer after the controller moved past the claim")
			}
		})
	}
}

func TestFinalizerComesOffWhenTheApplicationIsGone(t *testing.T) {
	job := cronJob("", locoControllerV1.CronCanceled)
	w, c := newTestWatcher(t, job)
	w.observe(job)

	w.Acknowledge(ack(deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_CANCELED))
	w.releaseAcked(t.Context())

	if holdsFinalizer(t, c, job) {
		t.Fatal("a Job whose Application is gone kept the finalizer")
	}
}

func TestHeldDeploymentsListTheVersionsOfUnreleasedJobs(t *testing.T) {
	w, _ := newTestWatcher(t)
	job := cronJob("", "")
	w.observe(job)
	if got := w.HeldDeployments()[testPlacementID]; len(got) != 1 || got[0] != testDeploymentID {
		t.Fatalf("held deployments = %v, want %s", got, testDeploymentID)
	}

	job.Finalizers = nil
	job.UID = types.UID(testJobUID)
	w.observe(job)
	if got := w.HeldDeployments(); len(got) != 0 {
		t.Fatalf("held deployments = %v after release, want none", got)
	}
}

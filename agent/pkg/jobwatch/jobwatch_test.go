package jobwatch

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	testScheduledRunID = "00000000-0000-0000-0000-000000000004"
	testJobUID         = "job-uid"
	testPodUID         = "pod-a"
	testResourceID     = "abc"
)

var testTick = time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)

func jobApp(lastTick time.Time) *locoControllerV1.Placement {
	return &locoControllerV1.Placement{
		Name:      locoControllerV1.PlacementName(testResourceID),
		UID:       "job-owner",
		Namespace: testJobNamespace,
		Spec: locoControllerV1.PlacementSpec{PlacementID: testPlacementID,
			Type:    locoControllerV1.ResourceTypeJob,
			JobSpec: &locoControllerV1.JobSpec{Schedule: "0 3 * * *"},
		},
		Status: locoControllerV1.PlacementStatus{
			Job: &locoControllerV1.JobStatus{LastTick: &metav1.Time{Time: lastTick}},
		},
	}
}

// runJob is a Job the controller created for a run of trigger.
func runJob(trigger locoControllerV1.JobTrigger, outcome locoControllerV1.JobOutcome) *batchv1.Job {
	runID := testScheduledRunID
	if trigger == locoControllerV1.JobTriggerManual {
		runID = testRunID
	}
	job := &batchv1.Job{
		Name:      "resource-abc-29405700",
		Namespace: testJobNamespace,
		UID:       testJobUID,
		Labels: map[string]string{
			locolabels.LabelManagedBy:       locolabels.ControllerManagedBy,
			locoControllerV1.KeyPlacementID: testPlacementID,
			locoControllerV1.LabelJobRunID:  runID,
		},
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(jobApp(testTick), locoControllerV1.GroupVersion.WithKind("Placement")),
		},
		Annotations: map[string]string{
			locoControllerV1.AnnotationJobScheduledAt: testTick.Format(time.RFC3339),
			locoControllerV1.AnnotationDeploymentID:   testDeploymentID,
			locoControllerV1.AnnotationJobTrigger:     string(trigger),
		},
		Finalizers: []string{locoControllerV1.FinalizerJobRunReport},
		Status:     batchv1.JobStatus{StartTime: &metav1.Time{Time: testTick.Add(time.Second)}},
	}
	if outcome != "" {
		job.Annotations[locoControllerV1.AnnotationJobOutcome] = string(outcome)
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
	return New(c), c
}

func holdsFinalizer(t *testing.T, c client.Client, job *batchv1.Job) bool {
	t.Helper()
	live := &batchv1.Job{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(job), live); err != nil {
		t.Fatal(err)
	}
	return controllerutil.ContainsFinalizer(live, locoControllerV1.FinalizerJobRunReport)
}

func ack(outcome deploymentv1.JobRunOutcome) *agentv1.JobRunAck {
	return &agentv1.JobRunAck{JobUid: testJobUID, Outcome: outcome}
}

func TestReportDescribesAFinishedRunFromTheControllersRecord(t *testing.T) {
	job := runJob(locoControllerV1.JobTriggerSchedule, locoControllerV1.JobFailed)
	ended := metav1.NewTime(testTick.Add(time.Minute))
	attempts, err := json.Marshal([]locoControllerV1.JobAttempt{{
		PodUID: testPodUID, PodName: "pod-a-name", StartedAt: job.Status.StartTime, FinishedAt: &ended,
		ExitCode: new(int32(3)), Reason: "Error",
	}})
	if err != nil {
		t.Fatal(err)
	}
	job.Annotations[locoControllerV1.AnnotationJobAttempts] = string(attempts)
	job.Status.Conditions = []batchv1.JobCondition{{
		Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: ended,
		Message: "Job has reached the specified backoff limit",
	}}
	w, _ := newTestWatcher(t)
	var reports []*agentv1.JobRunReport
	w.Attach(func(r *agentv1.JobRunReport) { reports = append(reports, r) })

	w.observe(job)

	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	got := reports[0]
	if got.GetOutcome() != deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_FAILED ||
		got.GetPlacementId() != testPlacementID || got.GetDeploymentId() != testDeploymentID ||
		!got.GetScheduledAt().AsTime().Equal(testTick) || !got.GetFinishedAt().AsTime().Equal(ended.Time) ||
		got.GetMessage() != "Job has reached the specified backoff limit" {
		t.Fatalf("report = %v", got)
	}
	if got.GetRunId() != testScheduledRunID || got.GetTrigger() != deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE {
		t.Fatalf("report names run %q of trigger %v, want the scheduled run %q", got.GetRunId(), got.GetTrigger(),
			testScheduledRunID)
	}
	if len(got.GetAttempts()) != 1 || got.GetAttempts()[0].GetExitCode() != 3 {
		t.Fatalf("attempts = %v, want one attempt that exited 3", got.GetAttempts())
	}
}

func TestReportOfARunningJobHasNoEnd(t *testing.T) {
	w, _ := newTestWatcher(t)
	var reports []*agentv1.JobRunReport
	w.Attach(func(r *agentv1.JobRunReport) { reports = append(reports, r) })

	w.observe(runJob(locoControllerV1.JobTriggerManual, ""))

	if len(reports) != 1 || reports[0].GetOutcome() != deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING ||
		reports[0].GetFinishedAt() != nil || reports[0].GetRunId() != testRunID ||
		reports[0].GetTrigger() != deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL {
		t.Fatalf("reports = %v, want one running report of the manual run", reports)
	}
}

func TestReportOfADeletedJobIsCanceledUnlessItsRunEnded(t *testing.T) {
	deletedAt := metav1.NewTime(testTick.Add(time.Minute))
	ended := metav1.NewTime(testTick.Add(30 * time.Second))
	attempts, err := json.Marshal([]locoControllerV1.JobAttempt{{
		PodUID: testPodUID, PodName: "pod-a-name", FinishedAt: &ended, ExitCode: new(int32(1)), Reason: "Error",
	}})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		recorded  locoControllerV1.JobOutcome
		condition batchv1.JobConditionType
		want      deploymentv1.JobRunOutcome
	}{
		"running":            {"", "", deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED},
		"completed":          {"", batchv1.JobComplete, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED},
		"recorded succeeded": {locoControllerV1.JobSucceeded, "", deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			job := runJob(locoControllerV1.JobTriggerSchedule, tc.recorded)
			job.DeletionTimestamp = &deletedAt
			job.Annotations[locoControllerV1.AnnotationJobAttempts] = string(attempts)
			if tc.condition != "" {
				job.Status.Conditions = []batchv1.JobCondition{
					{Type: tc.condition, Status: corev1.ConditionTrue, LastTransitionTime: ended},
				}
			}
			w, c := newTestWatcher(t, job)
			var reports []*agentv1.JobRunReport
			w.Attach(func(r *agentv1.JobRunReport) { reports = append(reports, r) })

			w.observe(job)

			if len(reports) != 1 || reports[0].GetOutcome() != tc.want {
				t.Fatalf("reports = %v, want one %v report", reports, tc.want)
			}
			wantFinished := ended.Time
			if tc.want == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED {
				wantFinished = deletedAt.Time
			}
			if !reports[0].GetFinishedAt().AsTime().Equal(wantFinished) {
				t.Fatalf("finished at %v, want %v", reports[0].GetFinishedAt().AsTime(), wantFinished)
			}
			if got := reports[0].GetAttempts(); len(got) != 1 || got[0].GetPodUid() != testPodUID {
				t.Fatalf("attempts = %v, want the attempt the controller recorded", got)
			}
			w.Acknowledge(ack(tc.want))
			w.releaseAcked(t.Context())
			if err := c.Get(t.Context(), client.ObjectKeyFromObject(job), &batchv1.Job{}); !apierrors.IsNotFound(err) {
				t.Fatalf("the acked deleted Job stays: %v", err)
			}
		})
	}
}

func TestReconnectReplaysOnlyJobsThatHoldTheFinalizer(t *testing.T) {
	w, _ := newTestWatcher(t)
	held := runJob(locoControllerV1.JobTriggerSchedule, "")
	released := runJob(locoControllerV1.JobTriggerSchedule, locoControllerV1.JobSucceeded)
	released.UID = "released"
	released.Finalizers = nil
	w.observe(held)
	w.observe(released)

	var replayed []*agentv1.JobRunReport
	w.Attach(func(r *agentv1.JobRunReport) { replayed = append(replayed, r) })()

	if len(replayed) != 1 || replayed[0].GetJobUid() != testJobUID {
		t.Fatalf("replayed = %v, want only the held Job", replayed)
	}
}

func TestFinalizerComesOffOnlyAfterATerminalAck(t *testing.T) {
	job := runJob(locoControllerV1.JobTriggerSchedule, locoControllerV1.JobSucceeded)
	w, c := newTestWatcher(t, job, jobApp(testTick))
	w.observe(job)

	w.Acknowledge(ack(deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING))
	w.releaseAcked(t.Context())
	if !holdsFinalizer(t, c, job) {
		t.Fatal("a running ack released the Job")
	}

	w.Acknowledge(ack(deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED))
	w.releaseAcked(t.Context())
	if holdsFinalizer(t, c, job) {
		t.Fatal("a terminal ack left the finalizer")
	}
}

func TestFinalizerWaitsForTheControllerToMovePastTheClaim(t *testing.T) {
	cases := map[string]struct {
		trigger locoControllerV1.JobTrigger
		pending func(*locoControllerV1.Placement)
		passed  func(*locoControllerV1.Placement)
	}{
		"scheduled run whose tick is ahead of the cursor": {
			trigger: locoControllerV1.JobTriggerSchedule,
			pending: func(app *locoControllerV1.Placement) {
				app.Status.Job.LastTick = &metav1.Time{Time: testTick.Add(-time.Hour)}
			},
			passed: func(app *locoControllerV1.Placement) {
				app.Status.Job.LastTick = &metav1.Time{Time: testTick}
			},
		},
		"scheduled run whose schedule is removed": {
			trigger: locoControllerV1.JobTriggerSchedule,
			pending: func(app *locoControllerV1.Placement) {
				app.Status.Job.LastTick = &metav1.Time{Time: testTick.Add(-time.Hour)}
			},
			passed: func(app *locoControllerV1.Placement) {
				app.Spec.JobSpec.Schedule = ""
				app.Status.Job.LastTick = nil
			},
		},
		"manual run not yet recorded as started": {
			trigger: locoControllerV1.JobTriggerManual,
			pending: func(app *locoControllerV1.Placement) {
				app.Spec.JobSpec.ManualRuns = []string{testRunID}
			},
			passed: func(app *locoControllerV1.Placement) {
				app.Status.Job.StartedManualRuns = []string{testRunID}
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			job := runJob(tc.trigger, locoControllerV1.JobSucceeded)
			app := jobApp(testTick)
			tc.pending(app)
			w, c := newTestWatcher(t, job, app)
			w.observe(job)

			w.Acknowledge(ack(deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED))
			w.releaseAcked(t.Context())
			if !holdsFinalizer(t, c, job) {
				t.Fatal("released a Job the controller could create again")
			}

			live := &locoControllerV1.Placement{}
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

func TestRunReleasesAnAckedJobSoonAfterItsClaimPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		job := runJob(locoControllerV1.JobTriggerSchedule, locoControllerV1.JobSucceeded)
		app := jobApp(testTick.Add(-time.Hour))
		w, c := newTestWatcher(t, job, app)
		w.observe(job)
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			w.Run(ctx, 10*time.Minute)
		}()
		defer func() { cancel(); <-stopped }()

		w.Acknowledge(ack(deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED))
		synctest.Wait()
		if !holdsFinalizer(t, c, job) {
			t.Fatal("released a Job the controller could create again")
		}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(app), app); err != nil {
			t.Fatal(err)
		}
		app.Status.Job.LastTick = &metav1.Time{Time: testTick}
		if err := c.Update(t.Context(), app); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if holdsFinalizer(t, c, job) {
			t.Fatal("the Job kept its finalizer 5 seconds after its claim passed")
		}
	})
}

func TestFinalizerComesOffWhenTheApplicationIsGone(t *testing.T) {
	job := runJob(locoControllerV1.JobTriggerSchedule, locoControllerV1.JobCanceled)
	w, c := newTestWatcher(t, job)
	w.observe(job)

	w.Acknowledge(ack(deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED))
	w.releaseAcked(t.Context())

	if holdsFinalizer(t, c, job) {
		t.Fatal("a Job whose Placement is gone kept the finalizer")
	}
}

func TestHeldDeploymentsListTheVersionsOfUnreleasedJobs(t *testing.T) {
	w, _ := newTestWatcher(t)
	job := runJob(locoControllerV1.JobTriggerSchedule, "")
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

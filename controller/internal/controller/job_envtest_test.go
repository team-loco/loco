package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	testingclock "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var errSimulatedCrash = errors.New("simulated crash")

// jobStart is 30 seconds after a */5 tick.
var jobStart = time.Date(2027, time.January, 4, 10, 0, 30, 0, time.UTC)

type jobFixture struct {
	app   *locov1alpha1.Placement
	r     *PlacementReconciler
	clock *testingclock.FakePassiveClock
}

func newJobFixture(name, schedule string) *jobFixture {
	GinkgoHelper()
	app := &locov1alpha1.Placement{
		Name: "resource-job-" + name, Namespace: testWorkspaceNamespacePrefix + "env-job-" + name,
		Annotations: map[string]string{
			locov1alpha1.KeyPlacementID:       "p-" + name,
			locov1alpha1.KeyPlacementRevision: "1",
		},
		Spec: locov1alpha1.PlacementSpec{
			PlacementID: "p-" + name,
			Disk:        testDisk,
			Type:        locov1alpha1.ResourceTypeJob, Region: testRegion, ResourceID: "job-" + name, Slug: name,
			WorkspaceID: "ws-job", EnvironmentID: "env-job-" + name, DeploymentID: "d-" + name,
			JobSpec: &locov1alpha1.JobSpec{
				Container:      locov1alpha1.ContainerSpec{Platform: testPlatform, Image: testImage},
				Resources:      locov1alpha1.ContainerResources{CPU: testCPU, Memory: testResources().Memory},
				Schedule:       schedule,
				TimeoutSeconds: 600,
				Retries:        1,
			},
		},
	}
	Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
	Expect(k8sClient.Create(ctx, app)).To(Succeed())
	namespace := &corev1.Namespace{Name: testEnvironmentNamespace(app)}
	Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, namespace))).To(Succeed())
	clock := testingclock.NewFakePassiveClock(jobStart)
	f := &jobFixture{app: app, clock: clock, r: jobReconciler(k8sClient, k8sClient, clock)}
	DeferCleanup(f.remove)
	return f
}

// remove deletes the Placement, so no later manager spec reconciles it.
func (f *jobFixture) remove() {
	GinkgoHelper()
	Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, f.app))).To(Succeed())
}

func jobReconciler(
	c client.Client,
	reader client.Reader,
	clock *testingclock.FakePassiveClock,
) *PlacementReconciler {
	return &PlacementReconciler{
		LocoNamespace: testNamespace,
		Client:        c, APIReader: reader, Scheme: k8sClient.Scheme(), Gateway: testGateway,
		Telemetry: testTelemetry(), Clock: clock,
	}
}

func (f *jobFixture) reconcileWith(r *PlacementReconciler) (ctrl.Result, error) {
	result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.app)})
	if getErr := k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app); !apierrors.IsNotFound(getErr) {
		Expect(getErr).NotTo(HaveOccurred())
	}
	return result, err
}

func (f *jobFixture) reconcile() ctrl.Result {
	GinkgoHelper()
	result, err := f.reconcileWith(f.r)
	Expect(err).NotTo(HaveOccurred())
	return result
}

func (f *jobFixture) at(t time.Time) *jobFixture {
	f.clock.SetTime(t)
	return f
}

func (f *jobFixture) update(change func(*locov1alpha1.JobSpec)) {
	GinkgoHelper()
	change(f.app.Spec.JobSpec)
	Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
}

func (f *jobFixture) jobs() []batchv1.Job {
	GinkgoHelper()
	var list batchv1.JobList
	Expect(k8sClient.List(ctx, &list, client.InNamespace(testEnvironmentNamespace(f.app)),
		client.MatchingLabels(managedLabels(f.app)))).To(Succeed())
	return list.Items
}

func (f *jobFixture) job(name string) *batchv1.Job {
	GinkgoHelper()
	job := &batchv1.Job{}
	Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: testEnvironmentNamespace(f.app), Name: name}, job)).
		To(Succeed())
	return job
}

// missed describes the missed ticks status holds, as missedTicks does.
func (f *jobFixture) missed() []string {
	described := make([]string, 0, len(f.app.Status.Job.Missed))
	for _, t := range f.app.Status.Job.Missed {
		described = append(described, missedTicks(t.Reason, t.BlockedBy, t.At.Time)...)
	}
	return described
}

// runPod stands in for the Job controller and kubelet: a pod of the Job in the given phase.
func runPod(job *batchv1.Job, suffix string, phase corev1.PodPhase, exitCode int32) *corev1.Pod {
	GinkgoHelper()
	pod := &corev1.Pod{
		Name: job.Name + "-" + suffix, Namespace: job.Namespace,
		Labels: job.Spec.Template.Labels, Annotations: job.Spec.Template.Annotations,
		Spec: job.Spec.Template.Spec,
	}
	Expect(k8sClient.Create(ctx, pod)).To(Succeed())
	setPodPhase(pod, phase, exitCode)
	return pod
}

func setPodPhase(pod *corev1.Pod, phase corev1.PodPhase, exitCode int32) {
	GinkgoHelper()
	started := metav1.NewTime(jobStart)
	pod.Status.Phase = phase
	pod.Status.StartTime = &started
	if phase == corev1.PodSucceeded || phase == corev1.PodFailed {
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: pod.Spec.Containers[0].Name, Image: pod.Spec.Containers[0].Image,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode: exitCode, Reason: "Completed", StartedAt: started, FinishedAt: started,
			}},
		}}
	}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
}

// endJob stands in for the Job controller marking the Job terminal.
func endJob(job *batchv1.Job, terminal batchv1.JobConditionType, reason string) {
	GinkgoHelper()
	now := metav1.NewTime(jobStart)
	job.Status.StartTime = &now
	interim := batchv1.JobSuccessCriteriaMet
	if terminal == batchv1.JobFailed {
		interim = batchv1.JobFailureTarget
		job.Status.Failed = 1
	} else {
		job.Status.Succeeded = 1
		job.Status.CompletionTime = &now
	}
	job.Status.Conditions = []batchv1.JobCondition{
		{Type: interim, Status: corev1.ConditionTrue, Reason: reason, LastTransitionTime: now},
		{Type: terminal, Status: corev1.ConditionTrue, Reason: reason, LastTransitionTime: now},
	}
	Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
}

// suspendJob stands in for the Job controller acting on a suspension.
func suspendJob(job *batchv1.Job) {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(job), job)).To(Succeed())
	job.Status.Conditions = append(job.Status.Conditions, batchv1.JobCondition{
		Type: batchv1.JobSuspended, Status: corev1.ConditionTrue, Reason: "JobSuspended",
		LastTransitionTime: metav1.NewTime(jobStart),
	})
	Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
}

func tick(minute int) time.Time {
	return time.Date(2027, time.January, 4, 10, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

// staleReader returns the Placement as it was when frozen, as a former leader's view would.
type staleReader struct {
	client.Reader
	app *locov1alpha1.Placement
}

func (s staleReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if app, ok := obj.(*locov1alpha1.Placement); ok && key == client.ObjectKeyFromObject(s.app) {
		s.app.DeepCopyInto(app)
		return nil
	}
	return s.Reader.Get(ctx, key, obj, opts...)
}

// podlessClient lists no pods, as a pod cache that has not caught up would.
func podlessClient() client.Client {
	GinkgoHelper()
	base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
	Expect(err).NotTo(HaveOccurred())
	return interceptor.NewClient(base, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*corev1.PodList); ok {
				return nil
			}
			return c.List(ctx, list, opts...)
		},
	})
}

// crashingClient fails every Job create, after creating the Job when created is true.
func crashingClient(created bool) client.Client {
	GinkgoHelper()
	base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
	Expect(err).NotTo(HaveOccurred())
	return interceptor.NewClient(base, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*batchv1.Job); !ok {
				return c.Create(ctx, obj, opts...)
			}
			if created {
				if err := c.Create(ctx, obj, opts...); err != nil {
					return err
				}
			}
			return errSimulatedCrash
		},
	})
}

var _ = Describe("Job placements", func() {
	It("runs a scheduleless Job only for a manual request", func() {
		f := newJobFixture("manual", "")
		Expect(f.reconcile().RequeueAfter).To(BeZero())
		f.at(tick(24 * 60)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		Expect(f.app.Status.Job.LastTick).To(BeNil())
		Expect(f.app.Status.Job.NextTick).To(BeNil())
		Expect(f.app.Status.Job.Schedule).To(BeEmpty())
		Expect(f.app.Status.Job.TimeZone).To(BeEmpty())
		Expect(f.missed()).To(BeEmpty())
		f.update(func(spec *locov1alpha1.JobSpec) { spec.ManualRuns = []string{"manual-1"} })
		f.reconcile()
		jobs := f.jobs()
		Expect(jobs).To(HaveLen(1))
		Expect(jobs[0].Labels).To(HaveKeyWithValue(locov1alpha1.LabelJobRunID, "manual-1"))
		Expect(controllerutil.ContainsFinalizer(&jobs[0], locov1alpha1.FinalizerJobRunReport)).To(BeTrue())
		f.at(tick(48 * 60)).reconcile()
		Expect(f.jobs()).To(HaveLen(1))
		Expect(f.missed()).To(BeEmpty())
		Expect(f.app.Status.Job.NextTick).To(BeNil())
	})
	It("discards an unstarted scheduled claim when the schedule is removed", func() {
		f := newJobFixture("remove-schedule", "*/5 * * * *")
		f.reconcile()
		f.app.Status.Job.ActiveRun = &locov1alpha1.JobRunRef{
			JobName: runJobName(f.app, tick(5)), ScheduledAt: metav1.NewTime(tick(5)),
			RunID: "scheduled-1", Trigger: locov1alpha1.JobTriggerSchedule,
		}
		Expect(k8sClient.Status().Update(ctx, f.app)).To(Succeed())
		f.update(func(spec *locov1alpha1.JobSpec) { spec.Schedule = "" })
		f.at(tick(6)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		Expect(f.app.Status.Job.ActiveRun).To(BeNil())
		Expect(f.missed()).To(Equal(missedTicks(locov1alpha1.JobMissedScheduleChanged, "", tick(5))))
		f.update(func(spec *locov1alpha1.JobSpec) { spec.Schedule = "*/5 * * * *" })
		f.at(tick(10)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		f.at(tick(15).Add(time.Second)).reconcile()
		Expect(f.jobs()).To(HaveLen(1))
		Expect(f.missed()).To(Equal(missedTicks(locov1alpha1.JobMissedScheduleChanged, "", tick(5))))
	})
	It("keeps unacknowledged missed ticks when the schedule is removed", func() {
		f := newJobFixture("held-missed", "*/5 * * * *")
		f.reconcile()
		f.at(tick(60).Add(30 * time.Second)).reconcile()
		held := f.missed()
		Expect(held).NotTo(BeEmpty())
		f.update(func(spec *locov1alpha1.JobSpec) { spec.Schedule = "" })
		f.at(tick(62)).reconcile()
		Expect(f.missed()).To(Equal(held))
		f.at(tick(120)).reconcile()
		Expect(f.missed()).To(Equal(held))
		Expect(f.jobs()).To(HaveLen(1))
		Expect(f.app.Status.Job.LastTick).To(BeNil())
		Expect(f.app.Status.Job.NextTick).To(BeNil())
	})

	It("records unhandled ticks when removing a schedule", func() {
		f := newJobFixture("remove-unhandled", "*/5 * * * *")
		f.reconcile()
		f.update(func(spec *locov1alpha1.JobSpec) { spec.Schedule = "" })
		f.at(tick(12)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		Expect(f.missed()).To(Equal(missedTicks(locov1alpha1.JobMissedScheduleChanged, "", tick(5), tick(10))))
		Expect(f.app.Status.Job.LastTick).To(BeNil())
		f.at(tick(24 * 60)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		Expect(f.missed()).To(Equal(missedTicks(locov1alpha1.JobMissedScheduleChanged, "", tick(5), tick(10))))
	})

	It("prunes acknowledged missed ticks and preserves newer ticks", func() {
		f := newJobFixture("missed-ack", "*/5 * * * *")
		f.reconcile()
		f.at(tick(60).Add(30 * time.Second)).reconcile()
		Expect(f.app.Status.Job.Missed).To(HaveLen(11))
		original := f.app.DeepCopy()
		metav1.SetMetaDataAnnotation(
			&f.app.ObjectMeta,
			locov1alpha1.AnnotationJobMissedSavedThrough,
			tick(30).Format(time.RFC3339),
		)
		Expect(
			k8sClient.Patch(ctx, f.app, client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})),
		).To(Succeed())
		f.reconcile()
		Expect(
			f.missed(),
		).To(Equal(missedTicks(locov1alpha1.JobMissedClusterDown, "", tick(35), tick(40), tick(45), tick(50), tick(55))))
		f.reconcile()
		Expect(f.app.Status.Job.Missed).To(HaveLen(5))
	})
	It("reports a reconcile failure when listing run Jobs fails", func() {
		f := newJobFixture("reconcile-failure", "*/5 * * * *")
		watched, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		c := interceptor.NewClient(watched, interceptor.Funcs{
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*batchv1.JobList); ok {
					return errSimulatedCrash
				}
				return cl.List(ctx, list, opts...)
			},
		})
		_, err = f.reconcileWith(jobReconciler(c, k8sClient, f.clock))
		Expect(errors.Is(err, errSimulatedCrash)).To(BeTrue())
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemReconcileFailed))
		Expect(f.app.Status.Rollout.Problem.Detail).To(ContainSubstring(errSimulatedCrash.Error()))
	})
	It("starts one Job per tick, created with the run-report finalizer", func() {
		f := newJobFixture("ticks", "*/5 * * * *")
		result := f.reconcile()
		Expect(f.jobs()).To(BeEmpty(), "no run starts for a tick before the schedule was installed")
		Expect(f.app.Status.Job.LastTick.Time).To(BeTemporally("==", jobStart))
		Expect(f.app.Status.Job.NextTick.Time).To(BeTemporally("==", tick(5)))
		Expect(result.RequeueAfter).To(Equal(tick(5).Sub(jobStart)))
		Expect(f.app.Status.Rollout.DeployedRevision).To(Equal(int64(1)))

		f.at(tick(5).Add(10 * time.Second)).reconcile()
		f.reconcile()
		jobs := f.jobs()
		Expect(jobs).To(HaveLen(1))
		job := jobs[0]
		Expect(job.Name).To(Equal(runJobName(f.app, tick(5))))
		Expect(job.Finalizers).To(ContainElement(locov1alpha1.FinalizerJobRunReport))
		Expect(*job.Spec.BackoffLimit).To(Equal(int32(1)))
		Expect(*job.Spec.ActiveDeadlineSeconds).To(Equal(int64(600)))
		Expect(job.Spec.Template.Spec.RestartPolicy).To(Equal(corev1.RestartPolicyNever))
		Expect(job.Labels).To(HaveKeyWithValue(locov1alpha1.KeyPlacementRevision, "1"))
		Expect(job.Annotations).To(HaveKeyWithValue(locov1alpha1.AnnotationJobScheduledAt, "2027-01-04T10:05:00Z"))
		Expect(job.Annotations).To(HaveKeyWithValue(locov1alpha1.AnnotationDeploymentID, "d-ticks"))
		Expect(job.Annotations).To(HaveKeyWithValue(
			locov1alpha1.AnnotationJobTrigger, string(locov1alpha1.JobTriggerSchedule)))
		Expect(f.app.Status.Job.LastTick.Time).To(BeTemporally("==", tick(5)))
		Expect(f.app.Status.Job.ActiveRun.JobName).To(Equal(job.Name))
		Expect(f.app.Status.Job.NextTick.Time).To(BeTemporally("==", tick(10)))

		runID, err := uuid.Parse(f.app.Status.Job.ActiveRun.RunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(runID.Version()).To(Equal(uuid.Version(7)))
		Expect(job.Labels).To(HaveKeyWithValue(locov1alpha1.LabelJobRunID, runID.String()))
		Expect(job.Spec.Template.Labels).To(HaveKeyWithValue(locov1alpha1.LabelJobRunID, runID.String()))
		f.reconcile()
		Expect(f.job(job.Name).Spec.Suspend).NotTo(HaveValue(BeTrue()), "a scheduled run is not a dropped manual run")
	})

	It("starts the claimed tick once after a crash before its Job was created", func() {
		f := newJobFixture("crash-before", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second))
		_, err := f.reconcileWith(jobReconciler(crashingClient(false), k8sClient, f.clock))
		Expect(err).To(MatchError(errSimulatedCrash))
		Expect(f.jobs()).To(BeEmpty())
		Expect(f.app.Status.Job.ActiveRun.ScheduledAt.Time).To(BeTemporally("==", tick(5)))
		claimed := f.app.Status.Job.ActiveRun.RunID

		f.reconcile()
		f.reconcile()
		Expect(f.jobs()).To(HaveLen(1))
		Expect(f.jobs()[0].Spec.Template.Labels).To(HaveKeyWithValue(locov1alpha1.LabelJobRunID, claimed))
		Expect(f.app.Status.Job.LastTick.Time).To(BeTemporally("==", tick(5)))
		Expect(f.missed()).To(BeEmpty())
	})

	It("records the claimed tick once after a crash right after its Job was created", func() {
		f := newJobFixture("crash-after", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second))
		_, err := f.reconcileWith(jobReconciler(crashingClient(true), k8sClient, f.clock))
		Expect(err).To(MatchError(errSimulatedCrash))
		Expect(f.jobs()).To(HaveLen(1))

		f.at(tick(9)).reconcile()
		Expect(f.jobs()).To(HaveLen(1))
		Expect(f.app.Status.Job.LastTick.Time).To(BeTemporally("==", tick(5)))
		Expect(f.app.Status.Job.ActiveRun.JobName).To(Equal(runJobName(f.app, tick(5))))
	})

	It("misses a claimed tick the controller came back to too late, then starts the next", func() {
		f := newJobFixture("crash-late", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second))
		_, err := f.reconcileWith(jobReconciler(crashingClient(false), k8sClient, f.clock))
		Expect(err).To(MatchError(errSimulatedCrash))

		f.at(tick(11)).reconcile()
		jobs := f.jobs()
		Expect(jobs).To(HaveLen(1))
		Expect(jobs[0].Name).To(Equal(runJobName(f.app, tick(10))))
		Expect(f.missed()).To(Equal(missedTicks(locov1alpha1.JobMissedClusterDown, "", tick(5))))
	})

	It("records no miss for a claimed tick it came back to too late while paused", func() {
		f := newJobFixture("crash-paused", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second))
		_, err := f.reconcileWith(jobReconciler(crashingClient(false), k8sClient, f.clock))
		Expect(err).To(MatchError(errSimulatedCrash))
		f.update(func(spec *locov1alpha1.JobSpec) { spec.Suspend = true })

		f.at(tick(11)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		Expect(f.missed()).To(BeEmpty())
	})

	It("fails a former leader's status write instead of starting a second run", func() {
		f := newJobFixture("leader", "*/5 * * * *")
		f.reconcile()
		stale := f.app.DeepCopy()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		Expect(f.jobs()).To(HaveLen(1))

		former := jobReconciler(k8sClient, staleReader{Reader: k8sClient, app: stale}, f.clock)
		_, err := f.reconcileWith(former)
		Expect(apierrors.IsConflict(err)).To(BeTrue(), "error %v", err)
		Expect(f.jobs()).To(HaveLen(1))
	})

	It("records the ticks missed while the cluster was down and starts the newest on time", func() {
		f := newJobFixture("downtime", "*/5 * * * *")
		f.reconcile()
		f.at(tick(62)).reconcile()
		jobs := f.jobs()
		Expect(jobs).To(HaveLen(1))
		Expect(jobs[0].Name).To(Equal(runJobName(f.app, tick(60))))
		Expect(f.missed()).To(HaveLen(11))
		Expect(f.missed()[0]).To(Equal(missedTicks(locov1alpha1.JobMissedClusterDown, "", tick(5))[0]))
		Expect(f.missed()[10]).To(Equal(missedTicks(locov1alpha1.JobMissedClusterDown, "", tick(55))[0]))
	})

	It("starts nothing when even the newest missed tick is too late", func() {
		f := newJobFixture("outage", "0 * * * *")
		f.reconcile()
		f.at(tick(200)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		Expect(
			f.missed(),
		).To(Equal(missedTicks(locov1alpha1.JobMissedClusterDown, "", tick(60), tick(120), tick(180))))
		Expect(f.app.Status.Job.NextTick.Time).To(BeTemporally("==", tick(240)))
	})

	It("restarts the cursor on a schedule edit and records the old schedule's unhandled ticks", func() {
		f := newJobFixture("edit", "*/5 * * * *")
		f.reconcile()
		f.update(func(spec *locov1alpha1.JobSpec) { spec.Schedule = "0 * * * *" })
		f.at(tick(12)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		Expect(f.missed()).To(Equal(missedTicks(locov1alpha1.JobMissedScheduleChanged, "", tick(5), tick(10))))
		Expect(f.app.Status.Job.LastTick.Time).To(BeTemporally("==", tick(12)))
		Expect(f.app.Status.Job.NextTick.Time).To(BeTemporally("==", tick(60)))
	})

	It("skips ticks during a run and starts Run now once the run ends", func() {
		f := newJobFixture("overlap", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		scheduled := f.job(runJobName(f.app, tick(5)))

		f.at(tick(10).Add(5 * time.Second)).reconcile()
		f.update(func(spec *locov1alpha1.JobSpec) { spec.ManualRuns = []string{"run-1"} })
		f.reconcile()
		Expect(f.jobs()).To(HaveLen(1), "neither the tick nor Run now starts while a run is active")
		Expect(f.missed()).To(Equal(missedTicks(locov1alpha1.JobMissedStillRunning, scheduled.Name, tick(10))))

		runPod(scheduled, "a", corev1.PodSucceeded, 0)
		endJob(scheduled, batchv1.JobComplete, "CompletionsReached")
		f.reconcile()
		done := f.job(scheduled.Name)
		Expect(
			done.Annotations,
		).To(HaveKeyWithValue(locov1alpha1.AnnotationJobOutcome, string(locov1alpha1.JobSucceeded)))
		Expect(done.Annotations[locov1alpha1.AnnotationJobAttempts]).To(ContainSubstring(`"exitCode":0`))
		manual := f.job(manualJobName(f.app, "run-1"))
		Expect(manual.Labels).To(HaveKeyWithValue(locov1alpha1.LabelJobRunID, "run-1"))
		Expect(manual.Spec.Template.Labels).To(HaveKeyWithValue(locov1alpha1.LabelJobRunID, "run-1"))
		Expect(manual.Annotations).To(HaveKeyWithValue(
			locov1alpha1.AnnotationJobTrigger, string(locov1alpha1.JobTriggerManual)))
		Expect(f.app.Status.Job.StartedManualRuns).To(Equal([]string{"run-1"}))
		Expect(f.app.Status.Job.ActiveRun.RunID).To(Equal("run-1"))

		f.at(tick(15).Add(5 * time.Second)).reconcile()
		Expect(f.jobs()).To(HaveLen(2))
		Expect(f.missed()).To(Equal(append(
			missedTicks(locov1alpha1.JobMissedStillRunning, scheduled.Name, tick(10)),
			missedTicks(locov1alpha1.JobMissedStillRunning, manual.Name, tick(15))...,
		)))

		f.update(func(spec *locov1alpha1.JobSpec) { spec.ManualRuns = nil })
		f.reconcile()
		Expect(f.app.Status.Job.StartedManualRuns).To(BeEmpty())
		Expect(f.jobs()).To(HaveLen(2), "a manual run the control plane dropped never runs twice")
	})

	It("waits for every pod before it marks a run final", func() {
		f := newJobFixture("pods", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		job := f.job(runJobName(f.app, tick(5)))
		runPod(job, "a", corev1.PodFailed, 1)
		second := runPod(job, "b", corev1.PodRunning, 0)
		endJob(job, batchv1.JobComplete, "CompletionsReached")
		f.reconcile()
		Expect(f.job(job.Name).Annotations).NotTo(HaveKey(locov1alpha1.AnnotationJobOutcome))
		Expect(f.app.Status.Job.ActiveRun).NotTo(BeNil())

		setPodPhase(second, corev1.PodSucceeded, 0)
		f.reconcile()
		ended := f.job(job.Name)
		Expect(
			ended.Annotations,
		).To(HaveKeyWithValue(locov1alpha1.AnnotationJobOutcome, string(locov1alpha1.JobSucceeded)))
		Expect(ended.Annotations[locov1alpha1.AnnotationJobAttempts]).To(SatisfyAll(
			ContainSubstring(`"exitCode":1`), ContainSubstring(`"exitCode":0`)))
		Expect(f.app.Status.Job.ActiveRun).To(BeNil())
	})

	It("stops a canceled run and ends it canceled", func() {
		f := newJobFixture("cancel", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		job := f.job(runJobName(f.app, tick(5)))
		pod := runPod(job, "a", corev1.PodRunning, 0)
		f.update(func(spec *locov1alpha1.JobSpec) { spec.CancelJobUIDs = []string{string(job.UID)} })
		f.reconcile()
		stopping := f.job(job.Name)
		Expect(*stopping.Spec.Suspend).To(BeTrue())
		Expect(stopping.Annotations).NotTo(HaveKey(locov1alpha1.AnnotationJobOutcome))

		setPodPhase(pod, corev1.PodFailed, 143)
		f.reconcile()
		Expect(f.job(job.Name).Annotations).NotTo(HaveKey(locov1alpha1.AnnotationJobOutcome),
			"a run ends canceled only once the Job controller has acted on the suspension")

		suspendJob(stopping)
		f.reconcile()
		Expect(f.job(job.Name).Annotations).
			To(HaveKeyWithValue(locov1alpha1.AnnotationJobOutcome, string(locov1alpha1.JobCanceled)))
		Expect(f.app.Status.Job.ActiveRun).To(BeNil())
	})

	It("cancels a Run now by its id, queued or running", func() {
		f := newJobFixture("cancel-run", "*/5 * * * *")
		f.update(func(spec *locov1alpha1.JobSpec) { spec.ManualRuns = []string{"running", "queued"} })
		f.reconcile()
		running := f.job(manualJobName(f.app, "running"))
		pod := runPod(running, "a", corev1.PodRunning, 0)

		f.update(func(spec *locov1alpha1.JobSpec) { spec.CancelRunIDs = []string{"running", "queued"} })
		f.reconcile()
		queued := f.job(manualJobName(f.app, "queued"))
		Expect(*queued.Spec.Suspend).To(BeTrue())
		Expect(queued.Finalizers).To(ContainElement(locov1alpha1.FinalizerJobRunReport))
		Expect(
			queued.Annotations,
		).To(HaveKeyWithValue(locov1alpha1.AnnotationJobOutcome, string(locov1alpha1.JobCanceled)))
		Expect(f.app.Status.Job.StartedManualRuns).To(ConsistOf("running", "queued"))
		Expect(
			f.app.Status.Job.ActiveRun.RunID,
		).To(Equal("running"), "a run canceled before it started takes no claim")
		Expect(*f.job(running.Name).Spec.Suspend).To(BeTrue())

		setPodPhase(pod, corev1.PodFailed, 143)
		suspendJob(running)
		f.reconcile()
		Expect(f.job(running.Name).Annotations).
			To(HaveKeyWithValue(locov1alpha1.AnnotationJobOutcome, string(locov1alpha1.JobCanceled)))
		Expect(f.app.Status.Job.ActiveRun).To(BeNil())
		Expect(f.jobs()).To(HaveLen(2))
	})

	It("records every ended pod even when the pod cache lags the Job", func() {
		f := newJobFixture("lagging", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		job := f.job(runJobName(f.app, tick(5)))
		runPod(job, "a", corev1.PodFailed, 3)
		endJob(job, batchv1.JobFailed, "BackoffLimitExceeded")
		_, err := f.reconcileWith(jobReconciler(podlessClient(), k8sClient, f.clock))
		Expect(err).NotTo(HaveOccurred())
		ended := f.job(job.Name)
		Expect(
			ended.Annotations,
		).To(HaveKeyWithValue(locov1alpha1.AnnotationJobOutcome, string(locov1alpha1.JobFailed)))
		Expect(ended.Annotations[locov1alpha1.AnnotationJobAttempts]).To(ContainSubstring(`"exitCode":3`))
	})

	It("records when and why a pod ended without a finished container", func() {
		f := newJobFixture("no-exit", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		job := f.job(runJobName(f.app, tick(5)))

		evicted := runPod(job, "evicted", corev1.PodFailed, 137)
		evicted.Status.Reason = "Evicted"
		evicted.Status.ContainerStatuses[0].State.Terminated = &corev1.ContainerStateTerminated{
			ExitCode: 137, Reason: "ContainerStatusUnknown",
		}
		evicted.Status.Conditions = []corev1.PodCondition{{
			Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue,
			LastTransitionTime: metav1.NewTime(tick(5).Add(5 * time.Second)),
		}}
		Expect(k8sClient.Status().Update(ctx, evicted)).To(Succeed())
		rejected := runPod(job, "rejected", corev1.PodRunning, 0)
		rejected.Status.Phase = corev1.PodFailed
		rejected.Status.Reason = "OutOfmemory"
		Expect(k8sClient.Status().Update(ctx, rejected)).To(Succeed())

		drained := runPod(job, "drained", corev1.PodFailed, 143)
		drained.Status.Conditions = []corev1.PodCondition{{
			Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(jobStart),
		}}
		Expect(k8sClient.Status().Update(ctx, drained)).To(Succeed())

		endJob(job, batchv1.JobFailed, "BackoffLimitExceeded")
		f.reconcile()
		var attempts []locov1alpha1.JobAttempt
		Expect(json.Unmarshal(
			[]byte(f.job(job.Name).Annotations[locov1alpha1.AnnotationJobAttempts]), &attempts)).To(Succeed())
		ended := map[string]string{}
		for _, a := range attempts {
			Expect(a.FinishedAt).NotTo(BeNil(), a.PodName)
			ended[a.PodName] = a.Reason + " " + a.FinishedAt.UTC().Format(time.TimeOnly)
		}
		Expect(ended).To(Equal(map[string]string{
			evicted.Name:  "Evicted 10:05:05",
			rejected.Name: "OutOfmemory 10:05:10",
			drained.Name:  "Evicted 10:00:30",
		}))
	})

	It("ends a run that hit its time limit timed out", func() {
		f := newJobFixture("timeout", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		job := f.job(runJobName(f.app, tick(5)))
		runPod(job, "a", corev1.PodFailed, 137)
		endJob(job, batchv1.JobFailed, batchv1.JobReasonDeadlineExceeded)
		f.reconcile()
		Expect(f.job(job.Name).Annotations).
			To(HaveKeyWithValue(locov1alpha1.AnnotationJobOutcome, string(locov1alpha1.JobTimedOut)))
	})

	It("records no ticks while paused, plans no next tick and still starts a Run now", func() {
		f := newJobFixture("paused", "*/5 * * * *")
		f.reconcile()
		f.update(func(spec *locov1alpha1.JobSpec) {
			spec.Suspend = true
			spec.ManualRuns = []string{"held"}
		})
		result := f.at(tick(6)).reconcile()
		jobs := f.jobs()
		Expect(jobs).To(HaveLen(1))
		Expect(jobs[0].Name).To(Equal(manualJobName(f.app, "held")), "only the Run now starts")
		Expect(f.missed()).To(BeEmpty())
		Expect(f.app.Status.Job.LastTick.Time).To(BeTemporally("==", tick(5)))
		Expect(f.app.Status.Job.NextTick).To(BeNil())
		Expect(result.RequeueAfter).To(Equal(tick(10).Sub(tick(6))), "a paused job still wakes to move its cursor")
	})

	It("starts the first tick after a resume and records none of the paused ones", func() {
		f := newJobFixture("resume", "*/5 * * * *")
		f.reconcile()
		f.update(func(spec *locov1alpha1.JobSpec) { spec.Suspend = true })
		f.at(tick(5).Add(5 * time.Second)).reconcile()
		f.at(tick(10).Add(5 * time.Second)).reconcile()
		f.at(tick(12))
		f.update(func(spec *locov1alpha1.JobSpec) { spec.Suspend = false })
		f.reconcile()
		Expect(f.jobs()).To(BeEmpty())
		f.at(tick(15).Add(5 * time.Second)).reconcile()
		Expect(f.jobs()).To(HaveLen(1))
		Expect(f.missed()).To(BeEmpty())
	})

	It("stops a Run now the control plane dropped while it ran, and releases it once it ends", func() {
		f := newJobFixture("dropped", "*/5 * * * *")
		f.update(func(spec *locov1alpha1.JobSpec) { spec.ManualRuns = []string{"run-2"} })
		f.reconcile()
		manual := f.job(manualJobName(f.app, "run-2"))
		f.update(func(spec *locov1alpha1.JobSpec) { spec.ManualRuns = nil })
		f.reconcile()
		Expect(f.app.Status.Job.ActiveRun).NotTo(BeNil(), "the run still holds the claim while it runs")
		Expect(
			*f.job(manual.Name).Spec.Suspend,
		).To(BeTrue(), "an unfinished run the control plane dropped was canceled")

		runPod(manual, "a", corev1.PodSucceeded, 0)
		endJob(f.job(manual.Name), batchv1.JobComplete, "CompletionsReached")
		f.reconcile()
		Expect(f.app.Status.Job.ActiveRun).To(BeNil())
		f.at(tick(5).Add(5 * time.Second)).reconcile()
		Expect(f.jobs()).To(HaveLen(2), "the next tick starts")
		Expect(f.missed()).To(BeEmpty())
	})

	It("requeues manual Job retention without starting a run", func() {
		f := newJobFixture("manual-retention", "")
		for i := range jobKeptJobs + 1 {
			claim := locov1alpha1.JobRunRef{
				RunID:   fmt.Sprintf("run-%d", i),
				Trigger: locov1alpha1.JobTriggerManual,
				JobName: fmt.Sprintf("%s-done-%d", testAppName(f.app), i),
			}
			job, err := f.r.desiredRunJob(f.app, claim, envSecretMount{})
			Expect(err).NotTo(HaveOccurred())
			job.Annotations[locov1alpha1.AnnotationJobOutcome] = string(locov1alpha1.JobSucceeded)
			job.Finalizers = nil
			Expect(k8sClient.Create(ctx, job)).To(Succeed())
		}
		created := f.jobs()[0].CreationTimestamp.Time
		result := f.at(created.Add(30 * time.Minute)).reconcile()
		Expect(result.RequeueAfter).To(Equal(30 * time.Minute))
		Expect(f.jobs()).To(HaveLen(jobKeptJobs + 1))
		result = f.at(created.Add(runJobRetention)).reconcile()
		Expect(result.RequeueAfter).To(BeZero())
		Expect(f.jobs()).To(HaveLen(jobKeptJobs))
		Expect(f.app.Status.Job.NextTick).To(BeNil())
		Expect(f.missed()).To(BeEmpty())
	})

	It("misses new ticks while too many finished runs wait to be reported", func() {
		f := newJobFixture("backlog", "*/5 * * * *")
		f.reconcile()
		for i := range jobBacklog {
			claim := locov1alpha1.JobRunRef{JobName: fmt.Sprintf("%s-held-%d", testAppName(f.app), i)}
			job, err := f.r.desiredRunJob(f.app, claim, envSecretMount{})
			Expect(err).NotTo(HaveOccurred())
			job.Annotations[locov1alpha1.AnnotationJobOutcome] = string(locov1alpha1.JobSucceeded)
			Expect(k8sClient.Create(ctx, job)).To(Succeed())
		}
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		Expect(f.jobs()).To(HaveLen(jobBacklog))
		Expect(f.missed()).To(Equal(missedTicks(locov1alpha1.JobMissedBacklog, "", tick(5))))
	})

	It("frees a deleted run Job's claim and leaves its outcome to the agent", func() {
		f := newJobFixture("delete", "*/5 * * * *")
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		job := f.job(runJobName(f.app, tick(5)))
		Expect(metav1.IsControlledBy(job, f.app)).To(BeTrue())
		Expect(metav1.GetControllerOf(job).BlockOwnerDeletion).To(HaveValue(BeTrue()))
		Expect(f.app.Status.Job.ActiveRun).NotTo(BeNil())
		Expect(k8sClient.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground))).To(Succeed())
		f.reconcile()
		Expect(f.app.Status.Job.ActiveRun).To(BeNil())
		Expect(f.job(job.Name).Annotations).NotTo(HaveKey(locov1alpha1.AnnotationJobOutcome))
	})

	It("starts no run while its Placement waits for the garbage collector", func() {
		f := newJobFixture("foreground", "*/5 * * * *")
		f.reconcile()
		Expect(k8sClient.Delete(ctx, f.app, client.PropagationPolicy(metav1.DeletePropagationForeground))).
			To(Succeed())
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		Expect(f.jobs()).To(BeEmpty())
		Expect(f.app.Finalizers).To(ConsistOf(metav1.FinalizerDeleteDependents))
		controllerutil.RemoveFinalizer(f.app, metav1.FinalizerDeleteDependents)
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
	})

	It("preserves a newer revision's Secret during an older reconcile", func() {
		f := newJobFixture("secret-prune-race", "*/5 * * * *")
		secrets := make([]*corev1.Secret, 0, 2)
		for _, revision := range []int64{1, 2} {
			secret := &corev1.Secret{
				Name:            locov1alpha1.PlacementEnvSecretName(&f.app.Spec, revision),
				Namespace:       f.app.Namespace,
				OwnerReferences: testOwnerReferences(f.app),
				Labels:          managedLabels(f.app),
				Data:            map[string][]byte{"REVISION_VALUE": []byte(strconv.FormatInt(revision, 10))},
			}
			secret.Labels[locov1alpha1.KeyPlacementRevision] = strconv.FormatInt(revision, 10)
			secrets = append(secrets, secret)
		}
		f.app.Spec.JobSpec.Container.EnvSecretRef = &locov1alpha1.EnvSecretRef{Name: secrets[0].Name, Revision: 1}
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		Expect(k8sClient.Create(ctx, secrets[0])).To(Succeed())
		snapshot := f.app.DeepCopy()
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		f.app.Spec.JobSpec.Container.EnvSecretRef = &locov1alpha1.EnvSecretRef{Name: secrets[1].Name, Revision: 2}
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		Expect(k8sClient.Create(ctx, secrets[1])).To(Succeed())
		Expect(f.r.pruneJobEnvSecrets(ctx, snapshot, nil)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(secrets[1]), &corev1.Secret{})).To(Succeed())
		Expect(f.r.pruneJobEnvSecrets(ctx, f.app, nil)).To(Succeed())
		Expect(
			apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(secrets[0]), &corev1.Secret{})),
		).To(BeTrue())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(secrets[1]), &corev1.Secret{})).To(Succeed())
	})

	It("mounts the env values of the version that started the run", func() {
		f := newJobFixture("secrets", "*/5 * * * *")
		staged := &corev1.Secret{
			Name: locov1alpha1.StagedEnvSecretName(f.app.Spec.PlacementID), Namespace: testNamespace,
			Labels: map[string]string{locov1alpha1.KeyPlacementID: f.app.Spec.PlacementID},
			Data:   map[string][]byte{testEnvSecretKey: []byte("one")},
		}
		staged.Labels[locov1alpha1.KeyPlacementRevision] = "1"
		Expect(k8sClient.Create(ctx, staged)).To(Succeed())
		f.app.Spec.JobSpec.Container.EnvSecretRef = &locov1alpha1.EnvSecretRef{Name: staged.Name, Revision: 1}
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		f.reconcile()
		f.at(tick(5).Add(10 * time.Second)).reconcile()
		job := f.job(runJobName(f.app, tick(5)))
		Expect(
			job.Spec.Template.Spec.Containers[0].EnvFrom[0].SecretRef.Name,
		).To(Equal(locov1alpha1.PlacementEnvSecretName(&f.app.Spec, 1)))

		staged.Labels[locov1alpha1.KeyPlacementRevision] = "2"
		staged.Data[testEnvSecretKey] = []byte("two")
		Expect(k8sClient.Update(ctx, staged)).To(Succeed())
		f.app.Spec.JobSpec.Container.EnvSecretRef.Name = staged.Name
		f.app.Spec.JobSpec.Container.EnvSecretRef.Revision = 2
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		f.reconcile()
		namespace := testEnvironmentNamespace(f.app)
		first := &corev1.Secret{}
		Expect(
			k8sClient.Get(
				ctx,
				client.ObjectKey{Namespace: namespace, Name: locov1alpha1.PlacementEnvSecretName(&f.app.Spec, 1)},
				first,
			),
		).
			To(Succeed(), "the running Job's values stay")
		Expect(string(first.Data[testEnvSecretKey])).To(Equal("one"))

		runPod(job, "a", corev1.PodSucceeded, 0)
		endJob(job, batchv1.JobComplete, "CompletionsReached")
		f.reconcile()
		err := k8sClient.Get(
			ctx,
			client.ObjectKey{Namespace: namespace, Name: locov1alpha1.PlacementEnvSecretName(&f.app.Spec, 1)},
			first,
		)
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the old version's values go once no run uses them")
	})
})

// missedTicks describes missed ticks at the given times, each with reason and blockedBy.
func missedTicks(reason locov1alpha1.JobMissedReason, blockedBy string, at ...time.Time) []string {
	described := make([]string, 0, len(at))
	for _, t := range at {
		described = append(described, fmt.Sprintf("%s %s %s", t.UTC().Format(time.RFC3339), reason, blockedBy))
	}
	return described
}

package controller

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func TestPullEvents(t *testing.T) {
	app := workspaceApp("pulls", "pulls")
	pod := &corev1.Pod{UID: "pod", Name: "pod", Namespace: testEnvironmentNamespace(app),
		Labels: map[string]string{labelApp: testAppName(app)}, OwnerReferences: testOwnerReferences(app)}
	other := pod.DeepCopy()
	other.Name, other.UID = "second-pod", "second-pod"
	other.OwnerReferences = testOwnerReferences(workspaceApp("second-pod", "second-pod"))
	kube := fake.NewClientBuilder().
		WithScheme(workspaceTestScheme(t)).
		WithObjects(pod, other, &corev1.Namespace{Name: pod.Namespace, Labels: environmentNamespaceLabels(app)}).
		Build()
	r := &PlacementReconciler{Client: kube, APIReader: kube}
	now := time.Now().Truncate(time.Microsecond)
	e := &eventsv1.Event{Namespace: pod.Namespace, Reason: pullReasonPulling, EventTime: metav1.NewMicroTime(now),
		Regarding: corev1.ObjectReference{Kind: podKind, Name: pod.Name, Namespace: pod.Namespace, UID: pod.UID}}
	if got := r.placementForPodEvent(
		t.Context(),
		e,
	); len(got) != 1 ||
		got[0].NamespacedName != client.ObjectKeyFromObject(app) {
		t.Fatalf("application requests = %v", got)
	}
	e.EventTime = metav1.NewMicroTime(now.Add(-time.Second))
	e.Reason = pullReasonPulled
	r.placementForPodEvent(t.Context(), e)
	if got := r.podEvents[client.ObjectKeyFromObject(app)][0]; got.pull != pullReasonPulling {
		t.Fatalf("older replaced newest: %+v", got)
	}
	e.Reason = pullReasonPulled
	e.Note = "Successfully pulled image in 2s. Image size: 42 bytes."
	e.Series = &eventsv1.EventSeries{LastObservedTime: metav1.NewMicroTime(now.Add(time.Second)), Count: 2}
	r.placementForPodEvent(t.Context(), e)
	if got := r.podEvents[client.ObjectKeyFromObject(app)][0]; got.pull != pullReasonPulled ||
		!got.pulledAt.Time.Equal(e.Series.LastObservedTime.Time) {
		t.Fatalf("series update = %+v", got)
	}
	for _, change := range []func(*eventsv1.Event){
		func(e *eventsv1.Event) { e.Reason = "Started" },
		func(e *eventsv1.Event) { e.Reason = "Failed" },
		func(e *eventsv1.Event) { e.Namespace = "outside-workspace" },
		func(e *eventsv1.Event) { e.Regarding.Kind = "Node" },
		func(e *eventsv1.Event) { e.Regarding.UID = "old-incarnation" },
	} {
		ignored := e.DeepCopy()
		change(ignored)
		if got := r.placementForPodEvent(t.Context(), ignored); len(got) != 0 {
			t.Fatalf("accepted event: %+v", ignored)
		}
	}
	e.Regarding.Name, e.Regarding.UID = other.Name, other.UID
	r.placementForPodEvent(t.Context(), e)
	dep := appsv1ac.Deployment(testAppName(app), pod.Namespace).
		WithUID(testDeploymentUID(app)).
		WithSpec(appsv1ac.DeploymentSpec().WithReplicas(1))
	if err := r.Delete(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	if _, err := r.observeReplicas(t.Context(), app, dep, now); err != nil {
		t.Fatal(err)
	}
	if len(r.podEvents[client.ObjectKeyFromObject(app)]) != 0 {
		t.Fatal("unlisted pod retained")
	}
	if len(r.podEvents[client.ObjectKeyFromObject(workspaceApp("second-pod", "second-pod"))]) != 1 {
		t.Fatal("other application's event removed")
	}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	defer q.ShutDown()
	h := r.podHandler(handler.EnqueueRequestsFromMapFunc(placementForObject))
	h.Delete(t.Context(), event.DeleteEvent{Object: other, DeleteStateUnknown: true}, q)
	if len(r.podEvents) != 0 {
		t.Fatal("deleted pod retained")
	}
}

func TestPullEventTime(t *testing.T) {
	now := time.Now()
	for _, tt := range []struct {
		event eventsv1.Event
		want  time.Time
	}{
		{eventsv1.Event{EventTime: metav1.NewMicroTime(now)}, now},
		{eventsv1.Event{EventTime: metav1.NewMicroTime(now),
			Series: &eventsv1.EventSeries{LastObservedTime: metav1.NewMicroTime(now.Add(time.Second))}},
			now.Add(time.Second)},
		{eventsv1.Event{DeprecatedLastTimestamp: metav1.NewTime(now)}, now},
		{eventsv1.Event{CreationTimestamp: metav1.NewTime(now)}, now},
	} {
		if got := eventTime(&tt.event); !got.Time.Equal(tt.want) {
			t.Fatalf("time = %v, want %v", got, tt.want)
		}
	}
}

func TestReadinessProbeFailureIsTheProblemDetail(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	started := metav1.NewTime(now.Add(-time.Hour))
	app := workspaceApp("readiness", "readiness")
	app.Spec.ServiceSpec.Deployment.HealthCheck = &loco.HealthCheckSpec{
		Path: "/healthz", Interval: 10, Timeout: 1, FailThreshold: 3,
	}
	app.Annotations = map[string]string{loco.KeyPlacementRevision: "1"}
	pod := &corev1.Pod{UID: "readiness-uid", Name: "readiness-replica", Namespace: testEnvironmentNamespace(app),
		Labels: map[string]string{labelApp: testAppName(app)}, OwnerReferences: testOwnerReferences(app),
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", ReadinessProbe: &corev1.Probe{
			PeriodSeconds: 10, FailureThreshold: 3,
		}}}},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
				{Type: corev1.PodReady, Status: corev1.ConditionFalse},
			},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "web", Started: new(true),
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: started}}}},
		}}
	set := ownedAtRevision(app, pod, "1")
	r := &PlacementReconciler{
		Client: fake.NewClientBuilder().WithScheme(workspaceTestScheme(t)).WithObjects(
			set, pod, &corev1.Namespace{Name: pod.Namespace, Labels: environmentNamespaceLabels(app)},
		).Build(),

		HealthyAfter: testHealthyAfter,
	}
	dep := appsv1ac.Deployment(testAppName(app), pod.Namespace).
		WithUID(testDeploymentUID(app)).
		WithSpec(appsv1ac.DeploymentSpec().WithReplicas(1))
	// detail returns the rollout problem's detail and the replica's detail.
	detail := func() (string, string) {
		t.Helper()
		if _, err := r.observeReplicas(t.Context(), app, dep, now); err != nil {
			t.Fatal(err)
		}
		problem := app.Status.Rollout.Problem
		if problem == nil || problem.Reason != loco.ProblemHealthCheckFailing {
			t.Fatalf("problem = %+v, want a failing health check", problem)
		}
		return problem.Detail, app.Status.Rollout.Replicas[0].Detail
	}
	unhealthy := func(note string, at time.Time) *eventsv1.Event {
		return &eventsv1.Event{Namespace: pod.Namespace, Reason: reasonUnhealthy, Note: note,
			EventTime: metav1.NewMicroTime(at),
			Regarding: corev1.ObjectReference{Kind: podKind, Name: pod.Name, Namespace: pod.Namespace, UID: pod.UID}}
	}

	timedOut := `Readiness probe failed: Get "http://10.0.0.7:8080/healthz": context deadline exceeded`
	stale := unhealthy(timedOut, started.Add(-time.Minute))
	r.placementForPodEvent(t.Context(), stale)
	got, replica := detail()
	if got != "Health check GET :8080/healthz failed" || replica != detailWaitingForReadiness {
		t.Fatalf("details with only a failure from before the start = %q, %q", got, replica)
	}
	refused := `Readiness probe failed: Get "http://10.0.0.7:8080/healthz": ` +
		"dial tcp 10.0.0.7:8080: connect: connection refused"
	if got := r.placementForPodEvent(t.Context(), unhealthy(refused, now.Add(-time.Minute))); len(got) != 1 {
		t.Fatalf("readiness event requests = %v", got)
	}
	liveness := unhealthy("Liveness probe failed: HTTP probe failed with statuscode: 500", now)
	r.placementForPodEvent(t.Context(), liveness)
	older := unhealthy("Readiness probe failed: HTTP probe failed with statuscode: 503", now.Add(-2*time.Minute))
	r.placementForPodEvent(t.Context(), older)
	want := "Health check GET :8080/healthz failed: connection refused"
	if got, replica = detail(); got != want || replica != want {
		t.Fatalf("details = %q, %q, want %q", got, replica, want)
	}
}

func TestTrimPodEventKeepsOnlyWhatTheExplanationsRead(t *testing.T) {
	at := metav1.NewMicroTime(time.Now().Truncate(time.Microsecond))
	identity := eventsv1.Event{Name: "readiness-event", Namespace: "workspace-ns", ResourceVersion: "7"}
	full := identity.DeepCopy()
	full.UID, full.CreationTimestamp = "event", metav1.NewTime(at.Time)
	full.Labels = map[string]string{"large": "label"}
	full.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubelet"}}
	full.Reason, full.Action, full.ReportingController = reasonUnhealthy, "Probe", "kubelet"
	full.Note = kubeletReadinessFailed + " HTTP probe failed with statuscode: 503"
	full.EventTime = at
	full.Series = &eventsv1.EventSeries{Count: 4, LastObservedTime: at}
	full.Regarding = corev1.ObjectReference{Kind: podKind, APIVersion: "v1", Name: "replica", Namespace: "workspace-ns"}
	want := identity.DeepCopy()
	want.CreationTimestamp = full.CreationTimestamp
	want.Reason, want.Note, want.EventTime = full.Reason, full.Note, at
	want.Series = &eventsv1.EventSeries{LastObservedTime: at}
	want.Regarding = corev1.ObjectReference{Kind: podKind, Name: "replica"}
	if got := trimmedPodEvent(t, full); !equality.Semantic.DeepEqual(got, want) {
		t.Fatalf("trimmed = %+v, want %+v", got, want)
	}

	refused := full.DeepCopy()
	refused.Reason, refused.Note = reasonSandboxFailed, strings.Repeat("e", 4096)
	if got := trimmedPodEvent(t, refused); got.Note != strings.Repeat("e", maxSandboxNoteBytes) {
		t.Fatalf("sandbox failure kept %d bytes of text, want %d", len(got.Note), maxSandboxNoteBytes)
	}

	created := full.DeepCopy()
	created.Reason, created.Note = "Created", "Created container web"
	if got := trimmedPodEvent(t, created); !equality.Semantic.DeepEqual(*got, identity) {
		t.Fatalf("unread event kept %+v", *got)
	}
}

func trimmedPodEvent(t *testing.T, e *eventsv1.Event) *eventsv1.Event {
	t.Helper()
	trimmed, err := trimPodEvent(e.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	kept, ok := trimmed.(*eventsv1.Event)
	if !ok {
		t.Fatalf("trimmed to %T", trimmed)
	}
	return kept
}

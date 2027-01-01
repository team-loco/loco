package controller

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestRolloutProblemPriority(t *testing.T) {
	now := time.Now()
	crash := corev1.Pod{
		Name: "crash",
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{
				{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reasonCrashLoopBackOff}}},
			},
		},
	}
	oom := crash.DeepCopy()
	oom.Name = "oom"
	oom.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{
		Reason: reasonOOMKilled, FinishedAt: metav1.NewTime(now),
	}
	got := replicaProblem(observed(now, crash, *oom), testRestartPolicy, testHealthyAfter, now)
	if got == nil || got.Reason != locov1alpha1.ProblemOutOfMemory {
		t.Fatalf("problem = %+v", got)
	}
}
func observed(now time.Time, pods ...corev1.Pod) []observedReplica {
	replicas := make([]observedReplica, 0, len(pods))
	for _, pod := range pods {
		status := replicaState(&pod, nil, now)
		status.Name = pod.Name
		trackRestarts(&status, nil, time.Time{}, now)
		replicas = append(replicas, observedReplica{pod: pod, status: status})
	}
	return replicas
}

func TestDeletedReplicaExpiry(t *testing.T) {
	r := &PlacementReconciler{}
	now := time.Now()
	key := types.NamespacedName{Namespace: "rollout-control", Name: "rollout-app"}
	pod := &corev1.Pod{UID: "deleted-pod", Name: "deleted-replica"}
	r.recordDeletedPod(key, pod, now)
	if got := r.deletedReplicas(key, now); len(got) != 1 {
		t.Fatalf("deleted = %v", got)
	}
	if got := r.deletedReplicas(key, now.Add(deletedPodRetention)); len(got) != 0 {
		t.Fatalf("expired = %v", got)
	}
}

func TestPodDeleteHandler(t *testing.T) {
	r := &PlacementReconciler{}
	key := types.NamespacedName{Namespace: "rollout-control", Name: "rollout-app"}
	pod := &corev1.Pod{
		UID:       "deleted-pod",
		Namespace: key.Namespace,
		Labels:    map[string]string{labelApp: key.Name},
	}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	defer q.ShutDown()
	h := r.podHandler(handler.EnqueueRequestsFromMapFunc(placementForObject))
	h.Delete(context.Background(), event.DeleteEvent{Object: pod, DeleteStateUnknown: true}, q)
	if got := r.deletedReplicas(key, time.Now()); len(got) != 0 {
		t.Fatalf("unknown delete recorded: %v", got)
	}
	h.Delete(context.Background(), event.DeleteEvent{Object: pod}, q)
	if got := r.deletedReplicas(key, time.Now()); len(got) != 1 {
		t.Fatalf("delete not recorded: %v", got)
	}
	if q.Len() != 1 {
		t.Fatalf("queue length = %d", q.Len())
	}
}

func TestObserveDeletedReplica(t *testing.T) {
	now := time.Now()
	app := workspaceApp("deleted-observe", "deleted-observe")
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
	app.Status.ObservedPlacementRevision = 2
	pod := &corev1.Pod{
		UID: "deleted-uid", Name: "deleted-name", Namespace: testEnvironmentNamespace(app),
		Labels:            map[string]string{labelApp: testAppName(app)},
		DeletionTimestamp: new(metav1.NewTime(now)),
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{
				State: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{
						ExitCode:   143,
						FinishedAt: metav1.NewTime(now.Add(-time.Second)),
					},
				},
			},
		}},
	}
	set := ownedAtRevision(app, pod, "1")
	kube := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(set).Build()
	r := &PlacementReconciler{Client: kube, APIReader: kube}
	r.recordDeletedPod(types.NamespacedName{Namespace: app.Namespace, Name: app.Name}, pod, now)
	dep := appsv1ac.Deployment(testAppName(app), pod.Namespace).WithUID(testDeploymentUID(app)).WithGeneration(1).
		WithSpec(appsv1ac.DeploymentSpec().WithReplicas(2)).
		WithStatus(appsv1ac.DeploymentStatus().WithObservedGeneration(1))
	if _, err := r.observeReplicas(context.Background(), app, dep, now); err != nil {
		t.Fatal(err)
	}
	got := app.Status.Rollout.Replicas
	if len(got) != 1 || got[0].State != locov1alpha1.ReplicaStopped || got[0].LastExit == nil ||
		got[0].LastExit.ExitCode != 143 {
		t.Fatalf("deleted replicas=%+v", got)
	}
	pod.Status.ContainerStatuses[0].State.Terminated.ExitCode = 137
	pod.Status.ContainerStatuses[0].State.Terminated.FinishedAt = metav1.NewTime(now)
	if err := kube.Delete(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	r.recordDeletedPod(client.ObjectKeyFromObject(app), pod, now)
	next, err := r.observeReplicas(t.Context(), app, dep, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := app.Status.Rollout.Problem; got == nil || got.Reason != locov1alpha1.ProblemUncleanShutdown {
		t.Fatalf("killed problem=%+v", got)
	}
	if !next.at.Equal(now.Add(deletedPodRetention)) {
		t.Fatalf("killed replica expiry = %s", next.at)
	}
	if _, err := r.observeReplicas(t.Context(), app, dep, next.at); err != nil {
		t.Fatal(err)
	}
	if len(app.Status.Rollout.Replicas) != 0 {
		t.Fatalf("expired replica remains: %+v", app.Status.Rollout.Replicas)
	}
	if app.Status.Rollout.Problem != nil {
		t.Fatalf("expired shutdown problem remains: %+v", app.Status.Rollout.Problem)
	}
	set.ResourceVersion = ""
	set.UID = "current-replica-set"
	pod.OwnerReferences[0].UID = set.UID
	if err := kube.Create(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	pod.DeletionTimestamp = nil
	pod.Status.ContainerStatuses = nil
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	r.recordDeletedPod(client.ObjectKeyFromObject(app), pod, now)
	if _, err := r.observeReplicas(context.Background(), app, dep, now); err != nil {
		t.Fatal(err)
	}
	setReadyReplicas(app)
	if app.Status.Rollout.Replicas[0].Ready || app.Status.ReadyReplicas != 0 {
		t.Fatalf("force-deleted Pod still reported ready: %+v", app.Status)
	}
	listed := pod.DeepCopy()
	listed.DeletionTimestamp = nil
	listed.Status.ContainerStatuses = nil
	listed.Status.Conditions = []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
		{Type: corev1.PodReady, Status: corev1.ConditionTrue},
	}
	if err := r.Create(context.Background(), listed); err != nil {
		t.Fatal(err)
	}
	if _, err := r.observeReplicas(context.Background(), app, dep, now); err != nil {
		t.Fatal(err)
	}
	if got := app.Status.Rollout.Replicas[0].State; got != locov1alpha1.ReplicaServing {
		t.Fatalf("listed state=%s", got)
	}
}

func TestEvictedReplicaIsGone(t *testing.T) {
	now := time.Now()
	app := workspaceApp("evicted-observe", "evicted-observe")
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
	app.Status.ObservedPlacementRevision = 2
	evicted := &corev1.Pod{
		UID: "evicted-uid", Name: "evicted-name", Namespace: testEnvironmentNamespace(app),
		Labels: map[string]string{labelApp: testAppName(app)},
		Status: corev1.PodStatus{
			Phase:  corev1.PodFailed,
			Reason: "Evicted",
			ContainerStatuses: []corev1.ContainerStatus{
				{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137}}},
			},
		},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(ownedAtRevision(app, evicted, "2"), evicted).
		WithStatusSubresource(evicted).Build()
	r := &PlacementReconciler{Client: kube, APIReader: kube}
	dep := appsv1ac.Deployment(testAppName(app), evicted.Namespace).WithUID(testDeploymentUID(app)).WithGeneration(1).
		WithSpec(appsv1ac.DeploymentSpec().WithReplicas(1)).
		WithStatus(appsv1ac.DeploymentStatus().WithObservedGeneration(1))
	if _, err := r.observeReplicas(t.Context(), app, dep, now); err != nil {
		t.Fatal(err)
	}
	if got := app.Status.Rollout; len(got.Replicas) != 0 || got.Problem != nil {
		t.Fatalf("evicted replica observed: replicas=%+v problem=%+v", got.Replicas, got.Problem)
	}
}

func TestReplicaProblemDetail(t *testing.T) {
	now := time.Now()
	for _, tt := range []struct {
		name  string
		pod   corev1.Pod
		want  string
		facts locov1alpha1.ProblemFacts
	}{
		{"scheduler", corev1.Pod{Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			Message: "insufficient cpu",
		}}}}, "insufficient cpu", locov1alpha1.ProblemFacts{}},
		{"memory exhaustion", corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			RestartCount: 3,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				Reason: reasonOOMKilled, ExitCode: 137,
			}},
		}}}}, "OOMKilled", locov1alpha1.ProblemFacts{ExitCode: new(int32(137)), Restarts: new(int32(3))}},
		{"between restarts", corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			RestartCount: 2,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
				Reason: reasonCrashLoopBackOff, Message: "back-off retry",
			}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode: 1, FinishedAt: metav1.NewTime(now.Add(-time.Second)),
			}},
		}}}}, "", locov1alpha1.ProblemFacts{ExitCode: new(int32(1)), Restarts: new(int32(1)), MaxRestarts: new(int32(2))}},
		{"exited before its first restart", corev1.Pod{Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{ExitCode: 3},
			}}},
		}}, "", locov1alpha1.ProblemFacts{ExitCode: new(int32(3)), Restarts: new(int32(0)), MaxRestarts: new(int32(2))}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := replicaProblem(observed(now, tt.pod), testRestartPolicy, testHealthyAfter, now)
			if got == nil || got.Detail != tt.want || !reflect.DeepEqual(got.Facts, tt.facts) {
				t.Fatalf("problem = %+v", got)
			}
		})
	}
}

func TestARestartSaysThatADiskIsFull(t *testing.T) {
	now := time.Now()
	withVolume := map[string]string{locolabels.LabelVolumeID: "pgdata"}
	for _, tt := range []struct {
		name, output string
		labels       map[string]string
		want         string
	}{
		{"PostgreSQL", "PANIC:  could not write: No space left on device\nLOG:  shut down", withVolume, detailDiskFull},
		{"Node.js", "Error: ENOSPC: no space left on device, write", withVolume, detailDiskFull},
		{"another failure", "PANIC:  could not open file: Permission denied", withVolume, ""},
		{"no volume", "No space left on device", nil, ""},
	} {
		exit := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			ExitCode: 1, FinishedAt: metav1.NewTime(now.Add(-time.Second)), Message: tt.output,
		}}
		waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reasonCrashLoopBackOff}}
		for state, status := range map[string]corev1.ContainerStatus{
			"exited":           {State: exit},
			"between restarts": {RestartCount: 3, State: waiting, LastTerminationState: exit},
		} {
			t.Run(tt.name+" "+state, func(t *testing.T) {
				pod := corev1.Pod{Labels: tt.labels}
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{status}
				got := replicaProblem(observed(now, pod), testRestartPolicy, testHealthyAfter, now)
				if got == nil || got.Reason != locov1alpha1.ProblemRestarting || got.Detail != tt.want {
					t.Fatalf("problem = %+v, want the detail %q", got, tt.want)
				}
			})
		}
	}
}

func TestProblemIgnoresEarlierRevisions(t *testing.T) {
	for _, tt := range []struct {
		revision string
		want     bool
	}{
		{"2", true},
		{"1", false},
		{"", false},
	} {
		app := workspaceApp("problem-revision", "problem-revision")
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		app.Spec.ServiceSpec.RestartPolicy = locov1alpha1.RestartPolicySpec{
			Mode: locov1alpha1.RestartOnFailure, MaxRestarts: 3,
		}
		pod := &corev1.Pod{
			UID: "crash-uid", Name: "crash-replica", Namespace: testEnvironmentNamespace(app),
			Labels: map[string]string{labelApp: testAppName(app)},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: reasonCrashLoopBackOff},
			}}}},
		}
		objects := []client.Object{pod, ownedAtRevision(app, pod, tt.revision)}
		kube := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(objects...).Build()
		r := &PlacementReconciler{
			Client: kube, APIReader: kube}
		dep := appsv1ac.Deployment(testAppName(app), pod.Namespace).
			WithUID(testDeploymentUID(app)).
			WithSpec(appsv1ac.DeploymentSpec().WithReplicas(1))
		if _, err := r.observeReplicas(context.Background(), app, dep, time.Now()); err != nil {
			t.Fatal(err)
		}
		if got := app.Status.Rollout.Problem != nil; got != tt.want {
			t.Errorf("revision %q problem = %+v", tt.revision, app.Status.Rollout.Problem)
		}
		policy := app.Status.Rollout.Replicas[0].RestartPolicy
		if !tt.want {
			if policy != nil {
				t.Errorf("revision %q has a restart budget outside the current revision: %+v", tt.revision, policy)
			}
			continue
		}
		if policy == nil || *policy != app.Spec.ServiceSpec.RestartPolicy {
			t.Fatalf("observed restart policy = %+v", policy)
		}
		app.Spec.ServiceSpec.RestartPolicy.MaxRestarts = 7
		if policy.MaxRestarts != 3 {
			t.Fatalf("observed policy followed a later desired policy: %+v", policy)
		}
	}
}

func TestDeletedReplicaKeepsItsPreviousExit(t *testing.T) {
	now := time.Now()
	app := workspaceApp("deleted-previous-exit", "deleted-previous-exit")
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "1"}
	exited := metav1.NewTime(now.Add(-time.Minute))
	pod := &corev1.Pod{
		UID: "previous-exit-uid", Name: "previous-exit", Namespace: testEnvironmentNamespace(app),
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			RestartCount: 1,
			State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				Reason: exitReasonError, ExitCode: 1, FinishedAt: exited,
			}},
		}}},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(ownedAtRevision(app, pod, "1")).Build()
	r := &PlacementReconciler{Client: kube, APIReader: kube}
	r.recordDeletedPod(client.ObjectKeyFromObject(app), pod, now)
	dep := appsv1ac.Deployment(testAppName(app), pod.Namespace).WithUID(testDeploymentUID(app)).WithGeneration(1).
		WithSpec(appsv1ac.DeploymentSpec().WithReplicas(1)).
		WithStatus(appsv1ac.DeploymentStatus().WithObservedGeneration(1))
	if _, err := r.observeReplicas(context.Background(), app, dep, now); err != nil {
		t.Fatal(err)
	}
	got := app.Status.Rollout.Replicas
	if len(got) != 1 || got[0].State != locov1alpha1.ReplicaStopped {
		t.Fatalf("deleted replicas = %+v, want one stopped", got)
	}
	if exit := got[0].LastExit; exit == nil || exit.Reason != exitReasonError || exit.ExitCode != 1 {
		t.Fatalf("deleted replica last exit = %+v, want its previous run's exit", exit)
	}
	if got[0].Detail != "" {
		t.Fatalf("deleted replica detail = %q, want none beside its last exit", got[0].Detail)
	}
}

// ownedAtRevision gives a Pod the Deployment and ReplicaSet lineage of the recorded revision.
func ownedAtRevision(app *locov1alpha1.Placement, pod *corev1.Pod, revision string) *appsv1.ReplicaSet {
	labels := map[string]string{labelApp: testAppName(app)}
	suffix := revision
	if suffix == "" {
		suffix = "unrecorded"
	}
	set := &appsv1.ReplicaSet{
		Name:      testAppName(app) + "-" + suffix,
		Namespace: testEnvironmentNamespace(app),
		UID:       types.UID("rs-" + suffix),
		Labels:    labels,
		OwnerReferences: []metav1.OwnerReference{
			{
				APIVersion: appsv1.SchemeGroupVersion.String(),
				Kind:       "Deployment",
				Name:       testAppName(app),
				UID:        testDeploymentUID(app),
				Controller: new(true),
			},
		},
		Annotations: map[string]string{locov1alpha1.KeyPlacementRevision: revision},
		Spec:        appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Labels: labels}},
	}
	pod.OwnerReferences = []metav1.OwnerReference{
		*metav1.NewControllerRef(set, appsv1.SchemeGroupVersion.WithKind("ReplicaSet")),
	}
	return set
}

func TestMissingPlacementDropsOnlyItsReplicaState(t *testing.T) {
	r := &PlacementReconciler{APIReader: fake.NewClientBuilder().WithScheme(workspaceTestScheme(t)).Build()}
	key := types.NamespacedName{Namespace: "control", Name: "removed"}
	other := types.NamespacedName{Namespace: key.Namespace, Name: "remaining"}
	now := time.Now()
	for _, owner := range []types.NamespacedName{key, other} {
		r.recordDeletedPod(owner, &corev1.Pod{UID: "deleted-owner-pod"}, now)
	}
	r.podEvents = map[types.NamespacedName][]podEvent{
		key: {{uid: "removed-pod"}}, other: {{uid: "remaining-pod"}},
	}
	if _, err := r.reconcile(t.Context(), reconcile.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if len(r.podEvents[key]) != 0 || len(r.deletedPods[key]) != 0 {
		t.Fatal("removed application's state retained")
	}
	if len(r.podEvents[other]) != 1 || len(r.deletedReplicas(other, now)) != 1 {
		t.Fatal("other application's state removed")
	}
}

func TestInvalidPlacementDropsDeletedReplicasAndPreservesPodEvents(t *testing.T) {
	app := workspaceApp("invalid-replicas", "invalid-replicas")
	app.Spec.ServiceSpec = nil
	kube := fake.NewClientBuilder().WithScheme(workspaceTestScheme(t)).WithObjects(app).
		WithStatusSubresource(app).Build()
	r := &PlacementReconciler{Client: kube, APIReader: kube}
	key := client.ObjectKeyFromObject(app)
	other := types.NamespacedName{Namespace: key.Namespace, Name: "other-owner"}
	now := time.Now()
	r.recordDeletedPod(key, &corev1.Pod{UID: "expired-owner-pod"}, now.Add(-deletedPodRetention))
	r.recordDeletedPod(key, &corev1.Pod{UID: "recent-owner-pod"}, now)
	r.recordDeletedPod(other, &corev1.Pod{UID: "other-expired-pod"}, now.Add(-deletedPodRetention))
	recorded := podEvent{uid: "live-owner-pod", pull: pullReasonPulled, pulledAt: metav1.NewTime(now)}
	r.podEvents = map[types.NamespacedName][]podEvent{key: {recorded}}
	_, err := r.reconcile(t.Context(), reconcile.Request{NamespacedName: key})
	if !errors.Is(err, reconcile.TerminalError(nil)) {
		t.Fatalf("error=%v, want terminal validation error", err)
	}
	if len(r.deletedPods[key]) != 0 {
		t.Fatal("invalid owner's deleted copies retained")
	}
	if len(r.deletedPods[other]) != 1 {
		t.Fatal("other owner's state pruned")
	}
	if events := r.podEvents[key]; len(events) != 1 || events[0] != recorded {
		t.Fatalf("pod event changed across invalid spec: %+v", events)
	}
}

func TestReadFailureStillPrunesExpiredOwnerReplicas(t *testing.T) {
	readErr := errors.New("injected API read failure")
	kube := fake.NewClientBuilder().WithScheme(workspaceTestScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return readErr
		},
	}).Build()
	r := &PlacementReconciler{APIReader: kube}
	key := types.NamespacedName{Namespace: "unreadable-control", Name: "unreadable"}
	other := types.NamespacedName{Namespace: key.Namespace, Name: "other-owner"}
	expired := time.Now().Add(-deletedPodRetention)
	for _, owner := range []types.NamespacedName{key, other} {
		r.recordDeletedPod(owner, &corev1.Pod{UID: "expired-owner-pod"}, expired)
	}
	_, err := r.reconcile(t.Context(), reconcile.Request{NamespacedName: key})
	if !errors.Is(err, readErr) {
		t.Fatalf("error=%v, want API read failure", err)
	}
	if len(r.deletedPods[key]) != 0 {
		t.Fatal("unreadable owner's expired copies retained")
	}
	if len(r.deletedPods[other]) != 1 {
		t.Fatal("other owner's state pruned")
	}
}

func TestReplacementPlacementIgnoresPredecessorPods(t *testing.T) {
	now := time.Now()
	app := workspaceApp("reused-name", "reused-name")
	app.UID = "new-placement"
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
	app.Status.ObservedPlacementRevision = 2
	pod := &corev1.Pod{
		Name:              "old-pod",
		Namespace:         app.Namespace,
		UID:               "old-pod-uid",
		Labels:            map[string]string{labelApp: app.Name},
		Finalizers:        []string{"test/cache"},
		DeletionTimestamp: new(metav1.NewTime(now)),
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{
				{
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, FinishedAt: metav1.NewTime(now)},
					},
				},
			},
		},
	}
	set := ownedAtRevision(app, pod, "1")
	set.OwnerReferences[0].UID = "old-deployment"
	kube := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(set, pod).Build()
	r := &PlacementReconciler{Client: kube, APIReader: kube}
	dep := appsv1ac.Deployment(app.Name, app.Namespace).WithUID(testDeploymentUID(app)).WithGeneration(1).
		WithSpec(appsv1ac.DeploymentSpec().WithReplicas(1).
			WithTemplate(corev1ac.PodTemplateSpec().WithLabels(set.Spec.Template.Labels))).
		WithStatus(appsv1ac.DeploymentStatus().WithObservedGeneration(1))
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	defer queue.ShutDown()
	deliver := func() {
		r.podHandler(handler.EnqueueRequestsFromMapFunc(placementForObject)).
			Delete(t.Context(), event.DeleteEvent{Object: pod}, queue)
	}
	observe := func() {
		t.Helper()
		if _, err := r.observeReplicas(t.Context(), app, dep, now); err != nil {
			t.Fatal(err)
		}
		if len(app.Status.Rollout.Replicas) != 0 || app.Status.Rollout.Problem != nil {
			t.Fatalf("replacement inherited predecessor state: %+v", app.Status.Rollout)
		}
	}
	deliver()
	observe()
	deliver()
	observe()
	found := &appsv1.ReplicaSet{}
	if err := kube.Get(t.Context(), client.ObjectKeyFromObject(set), found); err != nil {
		t.Fatal(err)
	}
	if found.Annotations[locov1alpha1.KeyPlacementRevision] != "1" {
		t.Fatal("predecessor ReplicaSet revision changed")
	}
	if err := kube.Delete(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	replacement := set.DeepCopy()
	replacement.ResourceVersion, replacement.UID = "", "new-replica-set"
	replacement.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
	replacement.OwnerReferences[0].UID = *dep.UID
	if err := kube.Create(t.Context(), replacement); err != nil {
		t.Fatal(err)
	}
	observe()
}

func testDeploymentUID(app *locov1alpha1.Placement) types.UID {
	return types.UID("deployment-" + string(app.UID))
}

func TestRolloutIsUnavailableWhileItsReplicasAreNotReady(t *testing.T) {
	now := replicaTestNow
	app := workspaceApp("stale-deployment", "stale-deployment")
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
	app.Status.ObservedPlacementRevision = 2
	serving := &corev1.Pod{
		Name:      "counted-pod",
		UID:       "counted-pod",
		Namespace: testEnvironmentNamespace(app),
		Labels:    map[string]string{labelApp: testAppName(app)},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
		}},
	}
	set := ownedAtRevision(app, serving, "2")
	c := fake.NewClientBuilder().WithScheme(workspaceTestScheme(t)).WithObjects(serving, set).Build()
	r := &PlacementReconciler{Client: c, APIReader: c, HealthyAfter: testHealthyAfter}
	// The Deployment's status still counts the deleted pod.
	dep := appsv1ac.Deployment(testAppName(app), serving.Namespace).WithUID(testDeploymentUID(app)).WithGeneration(1).
		WithSpec(appsv1ac.DeploymentSpec().WithReplicas(1)).
		WithStatus(appsv1ac.DeploymentStatus().WithObservedGeneration(1).
			WithReplicas(1).WithUpdatedReplicas(1).WithReadyReplicas(1).WithAvailableReplicas(1))
	observe := func() *locov1alpha1.RolloutStatus {
		t.Helper()
		if _, err := r.observeReplicas(t.Context(), app, dep, now); err != nil {
			t.Fatal(err)
		}
		return app.Status.Rollout
	}
	if rollout := observe(); !rollout.Available || !rollout.Healthy {
		t.Fatalf("serving rollout = %+v, want available and healthy", rollout)
	}
	if err := c.Delete(t.Context(), serving); err != nil {
		t.Fatal(err)
	}
	if rollout := observe(); rollout.Available || rollout.Healthy {
		t.Errorf("rollout without a ready replica: available %t, healthy %t, want neither",
			rollout.Available, rollout.Healthy)
	}
}

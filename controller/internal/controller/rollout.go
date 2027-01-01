package controller

import (
	"cmp"
	"context"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/internal/clip"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const deletedPodRetention = 2 * time.Minute

type deletedReplica struct {
	pod *corev1.Pod
	at  time.Time
}

func (r *PlacementReconciler) recordDeletedPod(key types.NamespacedName, pod *corev1.Pod, now time.Time) {
	r.deletedMu.Lock()
	defer r.deletedMu.Unlock()
	if r.deletedPods == nil {
		r.deletedPods = make(map[types.NamespacedName]map[types.UID]deletedReplica)
	}
	if r.deletedPods[key] == nil {
		r.deletedPods[key] = make(map[types.UID]deletedReplica)
	}
	r.deletedPods[key][pod.UID] = deletedReplica{pod.DeepCopy(), now}
}
func (r *PlacementReconciler) deletedReplicas(key types.NamespacedName, now time.Time) []corev1.Pod {
	r.deletedMu.Lock()
	defer r.deletedMu.Unlock()
	r.pruneDeletedPods(key, now)
	records := r.deletedPods[key]
	pods := make([]corev1.Pod, 0, len(records))
	for _, record := range records {
		pod := record.pod.DeepCopy()
		if pod.DeletionTimestamp == nil {
			at := metav1.NewTime(record.at)
			pod.DeletionTimestamp = &at
		}
		pods = append(pods, *pod)
	}
	return pods
}

// pruneDeletedPods requires deletedMu to be held.
func (r *PlacementReconciler) pruneDeletedPods(key types.NamespacedName, now time.Time) {
	records := r.deletedPods[key]
	for uid, pod := range records {
		if now.Sub(pod.at) >= deletedPodRetention {
			delete(records, uid)
		}
	}
	if len(records) == 0 {
		delete(r.deletedPods, key)
	}
}

// observedReplica pairs a pod with the replica status and health check failure observed from it.
type observedReplica struct {
	pod         corev1.Pod
	status      locov1alpha1.ReplicaStatus
	healthCheck string
}

func replicaProblem(
	replicas []observedReplica,
	policy locov1alpha1.RestartPolicySpec,
	healthyAfter time.Duration,
	now time.Time,
) *locov1alpha1.Problem {
	var best *locov1alpha1.Problem
	for _, replica := range replicas {
		reason := replicaProblemReason(replica.pod, replica.status, healthyAfter, now)
		if reason == "" {
			continue
		}
		if best == nil || locov1alpha1.ProblemHigherPriority(reason, best.Reason) ||
			reason == best.Reason && replica.pod.Name < best.Replica {
			at := metav1.NewTime(now)
			detail, facts := replicaProblemCause(replica, reason, policy)
			best = &locov1alpha1.Problem{
				Reason:  reason,
				Replica: replica.pod.Name,
				Detail:  clip.Bytes(detail, 1024),
				Facts:   facts,
				Since:   &at,
			}
		}
	}
	return best
}

func (r *PlacementReconciler) observeReplicas(
	ctx context.Context,
	app *locov1alpha1.Placement,
	dep *appsv1ac.DeploymentApplyConfiguration,
	now time.Time,
) (observationDeadline, error) {
	revisions, err := r.replicaSetRevisions(ctx, app, dep)
	if err != nil {
		return observationDeadline{}, err
	}
	listed, events, err := r.listRolloutPods(ctx, app)
	if err != nil {
		return observationDeadline{}, err
	}
	previous := app.Status.Rollout
	if previous == nil {
		previous = &locov1alpha1.RolloutStatus{}
	}
	pods, deleted := mergeRolloutPods(
		r.deletedReplicas(client.ObjectKeyFromObject(app), now),
		listed,
		previous.Replicas,
		revisions,
	)
	policy := app.Spec.ServiceSpec.RestartPolicy
	rollout := &locov1alpha1.RolloutStatus{
		DesiredReplicas: ptr.Deref(dep.Spec.Replicas, 0),
		Stopped:         stoppedRevision(app),
	}
	if rollout.Stopped != nil && rollout.DesiredReplicas == 0 {
		rollout.DesiredReplicas = previous.DesiredReplicas
		if resources := app.Spec.ServiceSpec.Resources; !resources.Scalers.Enabled {
			rollout.DesiredReplicas = resources.Replicas.Min
		}
	}
	var current []observedReplica
	revision, placed := app.PlacementRevision()
	for _, pod := range pods {
		podEvents := events[pod.UID]
		replica := observeReplica(&pod, &podEvents, podRevision(&pod, revisions), deleted[pod.UID], previous,
			r.HealthyAfter, now)
		failure := podEvents.currentReadinessFailure(&pod)
		health := healthCheckDetail(app.Spec.ServiceSpec.Deployment, failure)
		if failure != "" && health != "" && replica.Detail == detailWaitingForReadiness {
			replica.Detail = health
		}
		if placed && replica.PlacementRevision == revision && pod.DeletionTimestamp == nil {
			replica.RestartPolicy = new(policy)
			current = append(current, observedReplica{pod: pod, status: replica, healthCheck: health})
		}
		rollout.Replicas = append(rollout.Replicas, replica)
	}
	sort.Slice(rollout.Replicas, func(i, j int) bool { return rollout.Replicas[i].Name < rollout.Replicas[j].Name })
	sort.Slice(current, func(i, j int) bool { return current[i].pod.Name < current[j].pod.Name })
	// The Deployment's status can still count a pod that is gone or unready.
	available := rolloutAvailable(dep, app) && readyReplicas(rollout.Replicas) >= ptr.Deref(dep.Spec.Replicas, 0)
	rollout.Available = available || keepsServing(previous, current, revision, rollout.DesiredReplicas)
	rollout.ProvenRevision = previous.ProvenRevision
	rollout.DeployedRevision = previous.DeployedRevision
	// Restarts stop a revision only until it proves itself; a proven revision keeps running.
	exhausted := exhaustedRevision(current, revision, policy, now)
	if rollout.Stopped == nil && placed && previous.ProvenRevision != revision {
		rollout.Stopped = cmp.Or(startupFailedRevision(current, revision, now), exhausted)
	}
	settled := rolloutSettled(dep, app)
	r.observeHealth(rollout, current, revision, settled, now)
	rollout.Problem = replicaProblem(current, policy, r.HealthyAfter, now)
	if placed {
		observeDeadline(rollout, previous, revision, settled, app.Spec.ServiceSpec.DeployTimeoutSeconds, now)
	}
	if app.Spec.ServiceSpec.Volume != nil {
		noteNothingServes(rollout, previous, revision)
	}
	if stopped := cmp.Or(rollout.Stopped, exhausted); stopped != nil {
		rollout.Problem = &locov1alpha1.Problem{
			Reason:  stopped.Reason,
			Replica: stopped.Replica,
			Detail:  stopped.Detail,
			Facts:   stopped.Facts,
			Since:   stopped.At.DeepCopy(),
		}
	}
	if rollout.Problem == nil {
		for _, replica := range rollout.Replicas {
			if replica.State == locov1alpha1.ReplicaKilled {
				rollout.Problem = &locov1alpha1.Problem{
					Reason:  locov1alpha1.ProblemUncleanShutdown,
					Replica: replica.Name,
					Detail:  replica.Detail,
					Since:   replica.StateSince,
				}
				break
			}
		}
	}
	if rollout.Problem != nil && previous.Problem != nil && previous.Problem.Reason == rollout.Problem.Reason {
		rollout.Problem.Since = previous.Problem.Since
	}
	app.Status.Rollout = rollout
	return r.nextObservation(app, current, now), nil
}

// noteNothingServes says what a stopped version of a service with a volume leaves behind: the previous version's
// replica stopped before the new one started.
func noteNothingServes(rollout, previous *locov1alpha1.RolloutStatus, revision int64) {
	replaced := previous.DeployedRevision != 0 && previous.DeployedRevision != revision
	stoppedNow := rollout.Stopped != nil && previous.Stopped == nil
	if replaced && stoppedNow {
		detail := detailNothingServes
		if cause := rollout.Stopped.Detail; cause != "" {
			detail = clip.Bytes(cause, 1024-len("; "+detail)) + "; " + detail
		}
		rollout.Stopped.Detail = detail
	}
}

// startProblem is why a replica of the revision never started on its node, nil when none reports it.
func startProblem(replicas []locov1alpha1.ReplicaStatus, revision int64) *locov1alpha1.Problem {
	for _, replica := range replicas {
		if replica.PlacementRevision != revision {
			continue
		}
		switch replica.Detail {
		case detailNodeCannotStart, detailVolumeNotOnNode, detailVolumeInUse:
			return &locov1alpha1.Problem{Detail: replica.Detail}
		}
	}
	return nil
}

// keepsServing is whether a deployed, available revision still has the ready replicas its desired count needs.
func keepsServing(
	previous *locov1alpha1.RolloutStatus,
	current []observedReplica,
	revision int64,
	desired int32,
) bool {
	if !previous.Available || previous.DeployedRevision != revision {
		return false
	}
	ready := make(map[string]bool, len(current))
	for _, replica := range current {
		ready[replica.status.UID] = replica.status.Ready
	}
	var served, kept int32
	for _, replica := range previous.Replicas {
		if !replica.Ready || replica.PlacementRevision != revision {
			continue
		}
		served++
		stillReady, running := ready[replica.UID]
		if running && !stillReady {
			return false
		}
		if stillReady {
			kept++
		}
	}
	return kept > 0 && kept >= min(served, desired)
}

func observeReplica(
	pod *corev1.Pod,
	events *podEvent,
	revision int64,
	deleted bool,
	previous *locov1alpha1.RolloutStatus,
	healthyAfter time.Duration,
	now time.Time,
) locov1alpha1.ReplicaStatus {
	replica := replicaState(pod, events, now)
	if deleted && replica.State != locov1alpha1.ReplicaKilled && replica.State != locov1alpha1.ReplicaStopped {
		replica.State = locov1alpha1.ReplicaStopped
		replica.StateDeadline = nil
		replica.Detail = ""
		if replica.LastExit == nil {
			replica.Detail = "no exit code seen"
		}
	}
	replica.PlacementRevision = revision
	replica.UID = string(pod.UID)
	replica.Name = pod.Name
	replica.Node = pod.Spec.NodeName
	var old *locov1alpha1.ReplicaStatus
	for i := range previous.Replicas {
		if previous.Replicas[i].UID == replica.UID {
			old = &previous.Replicas[i]
		}
	}
	if old != nil && old.State == replica.State && replica.State != locov1alpha1.ReplicaPulling {
		replica.StateSince = old.StateSince
	}
	trackRestarts(&replica, old, quietSince(pod, healthyAfter, now), now)
	return replica
}

// observeDeadline records the revision as deployed once it is healthy and settled, and until then holds
// it to the deadline its deploy timeout set when the controller first observed it, stopping it past that.
func observeDeadline(
	rollout, previous *locov1alpha1.RolloutStatus,
	revision int64,
	settled bool,
	timeoutSeconds int32,
	now time.Time,
) {
	if rollout.Healthy && settled {
		rollout.DeployedRevision = revision
	}
	if rollout.DeployedRevision == revision {
		return
	}
	rollout.Deadline = previous.Deadline
	if rollout.Deadline == nil || rollout.Deadline.PlacementRevision != revision {
		at := metav1.NewTime(now.Add(time.Duration(timeoutSeconds) * time.Second))
		rollout.Deadline = &locov1alpha1.DeployDeadline{PlacementRevision: revision, At: at}
	}
	if rollout.Stopped != nil || now.Before(rollout.Deadline.At.Time) {
		return
	}
	problem := rollout.Problem
	if problem == nil {
		problem = startProblem(rollout.Replicas, revision)
	}
	rollout.Stopped = timedOutRevision(revision, timeoutSeconds, problem, now)
	rollout.Available = false
	rollout.Healthy = false
	rollout.HealthyAt = nil
}

// observeHealth marks an available rollout healthy once no current replica restarted within
// HealthyAfter, and its settled revision proven once every current replica has also served that long.
func (r *PlacementReconciler) observeHealth(
	rollout *locov1alpha1.RolloutStatus,
	current []observedReplica,
	revision int64,
	settled bool,
	now time.Time,
) {
	if rollout.Stopped != nil {
		rollout.Available = false
		return
	}
	if !rollout.Available {
		return
	}
	var newest time.Time
	for _, replica := range current {
		if restartedWithin(replica.status, r.HealthyAfter, now) && replica.status.LastRestart.At.After(newest) {
			newest = replica.status.LastRestart.At.Time
		}
	}
	rollout.Healthy = newest.IsZero()
	if !rollout.Healthy {
		rollout.HealthyAt = new(metav1.NewTime(newest.Add(r.HealthyAfter)))
		return
	}
	for _, replica := range current {
		since := replica.status.StateSince
		if replica.status.State != locov1alpha1.ReplicaServing || since == nil || now.Sub(since.Time) < r.HealthyAfter {
			return
		}
	}
	if settled && len(current) > 0 {
		rollout.ProvenRevision = revision
	}
}

func replicaProblemCause(
	replica observedReplica,
	reason locov1alpha1.ProblemReason,
	policy locov1alpha1.RestartPolicySpec,
) (string, locov1alpha1.ProblemFacts) {
	pod := replica.pod
	if reason == locov1alpha1.ProblemRestarting {
		restart := replica.status.LastRestart
		for _, status := range pod.Status.ContainerStatuses {
			if exit := status.State.Terminated; exit != nil {
				restart = &locov1alpha1.ReplicaRestart{Cause: locov1alpha1.RestartExit, ExitCode: exit.ExitCode}
			}
		}
		if restart != nil {
			cause, facts := restartProblemCause(restart, len(replica.status.RestartsAt), policy)
			return fullDiskCause(&pod, cause), facts
		}
	}
	if reason == locov1alpha1.ProblemHealthCheckFailing {
		return cmp.Or(replica.healthCheck, detailWaitingForReadiness), locov1alpha1.ProblemFacts{}
	}
	if reason == locov1alpha1.ProblemUnschedulable {
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodScheduled {
				detail := schedulingDetail(condition.Message)
				if detail == detailVolumeInUse {
					detail += detailNodeDown
				}
				return detail, locov1alpha1.ProblemFacts{}
			}
		}
	}
	for _, status := range pod.Status.ContainerStatuses {
		restarts := locov1alpha1.ProblemFacts{Restarts: new(status.RestartCount)}
		if reason == locov1alpha1.ProblemOutOfMemory {
			for _, exit := range []*corev1.ContainerStateTerminated{
				status.State.Terminated,
				status.LastTerminationState.Terminated,
			} {
				if exit != nil && exit.Reason == reasonOOMKilled {
					restarts.ExitCode = new(exit.ExitCode)
					return exit.Reason, restarts
				}
			}
			continue
		}
		if waiting := status.State.Waiting; waiting != nil {
			return waiting.Reason + ": " + waiting.Message, restarts
		}
		for _, exit := range []*corev1.ContainerStateTerminated{
			status.State.Terminated,
			status.LastTerminationState.Terminated,
		} {
			if exit != nil {
				restarts.ExitCode = new(exit.ExitCode)
				return exit.Reason, restarts
			}
		}
	}
	return detailWaitingForReadiness, locov1alpha1.ProblemFacts{}
}

// observationDeadline describes the next state transition that can occur without a watch event.
type observationDeadline struct {
	at     time.Time
	reason string
}

func (r *PlacementReconciler) nextObservation(
	app *locov1alpha1.Placement,
	current []observedReplica,
	now time.Time,
) observationDeadline {
	var next observationDeadline
	consider := func(at time.Time, reason string) {
		if !at.After(now) {
			return
		}
		if next.at.IsZero() || at.Before(next.at) {
			next = observationDeadline{at: at, reason: reason}
		}
	}
	r.deletedMu.Lock()
	for _, record := range r.deletedPods[client.ObjectKeyFromObject(app)] {
		consider(record.at.Add(deletedPodRetention), "deleted replica expiry")
	}
	r.deletedMu.Unlock()
	rollout := app.Status.Rollout
	for _, replica := range rollout.Replicas {
		if replica.StateDeadline != nil {
			consider(replica.StateDeadline.Time, "termination deadline")
		}
	}
	if rollout.Stopped != nil {
		return next
	}
	if rollout.Deadline != nil {
		consider(rollout.Deadline.At.Time, "deployment deadline")
	}
	if rollout.HealthyAt != nil {
		consider(rollout.HealthyAt.Time, "restart recovery")
	}
	revision, _ := app.PlacementRevision()
	proving := rollout.ProvenRevision != revision
	for _, replica := range current {
		consider(volumeReleaseDeadline(replica.status), "volume release")
		if proving && replica.status.State == locov1alpha1.ReplicaServing {
			if since := replica.status.StateSince; since != nil {
				consider(since.Add(r.HealthyAfter), "stability qualification")
			}
		}
		if restart := replica.status.LastRestart; restart != nil {
			consider(restart.At.Add(r.HealthyAfter), "restart recovery")
		}
		for _, status := range replica.pod.Status.ContainerStatuses {
			if running := status.State.Running; running != nil && len(replica.status.RestartsAt) > 0 {
				consider(running.StartedAt.Add(r.HealthyAfter), "restart budget recovery")
			}
			consider(readinessFailureAt(replica.pod, status), "readiness grace")
		}
	}
	return next
}

// knownRolloutPod excludes a predecessor's Pods after a Placement name is reused.
func knownRolloutPod(pod *corev1.Pod, revisions map[types.UID]int64, observed map[types.UID]bool) bool {
	if observed[pod.UID] {
		return true
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return false
	}
	_, known := revisions[owner.UID]
	return known
}

// mergeRolloutPods keeps retained and cached Pods within this Placement's observed lineage.
func mergeRolloutPods(
	retained, listed []corev1.Pod,
	replicas []locov1alpha1.ReplicaStatus,
	revisions map[types.UID]int64,
) (map[types.UID]corev1.Pod, map[types.UID]bool) {
	observed := make(map[types.UID]bool, len(replicas))
	for _, replica := range replicas {
		observed[types.UID(replica.UID)] = true
	}
	pods := make(map[types.UID]corev1.Pod)
	for _, pod := range retained {
		if knownRolloutPod(&pod, revisions, observed) {
			pods[pod.UID] = pod
		}
	}
	deleted := make(map[types.UID]bool)
	for uid := range pods {
		deleted[uid] = true
	}
	for _, pod := range listed {
		delete(deleted, pod.UID)
		if knownRolloutPod(&pod, revisions, observed) {
			pods[pod.UID] = pod
		}
	}
	return pods, deleted
}

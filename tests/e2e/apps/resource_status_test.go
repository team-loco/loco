package apps

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	statusTimeout    = 3 * time.Minute
	revisionTimeout  = time.Minute
	suspensionReason = "e2e suspension"
	imageBuild       = "image"
)

// TestResourceStatus follows what the API reports about a resource: healthy after a deploy and a
// restart, unavailable while its pods cannot run, unknown while its cluster is silent, mutations
// accepted during a rollout, stopped while its organization is suspended, one restarting event
// across an agent reconnect, a failed rollout that keeps the old version serving, and a worker
// without a port. It cordons the node and stops the agent, so it runs before the parallel tests.
func TestResourceStatus(t *testing.T) {
	w := p.NewTenant(t)
	const app = statusApp
	dir := t.TempDir()
	s := &status{w: w, dir: dir}
	platform.WriteLocoFile(
		t,
		dir,
		locofile.File{Partial: app, Services: map[string]locofile.Service{app: platform.ImageService(p.PublicImage)}},
	)

	t.Run("a deploy reports healthy", s.deployReportsHealthy)

	s.id = w.ResourceID(t, app)
	s.selector = "app=resource-" + s.id

	t.Run("a restart keeps the deployment", s.restartKeepsDeployment)

	t.Run("pods that cannot run report unavailable", s.unavailable)

	t.Run("a silent cluster reports unknown", func(t *testing.T) {
		p.StopAgent()
		waitStatus(t, w, resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN)
		if err := p.StartAgent(t.Context(), p.APIURL, ""); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, w, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY)
	})

	t.Run("a rollout accepts runtime mutations", s.rolloutAcceptsMutations)

	t.Run("a canceled rollout keeps the previous version serving", s.cancelKeepsPreviousServing)

	t.Run("suspension stops pods and resume restores them", s.suspension)

	t.Run("a restarting replica records one event across a reconnect", s.restartingEvent)

	t.Run("a failed rollout keeps the old version serving", s.failedRolloutKeepsServing)

	t.Run("a worker without a port runs", func(t *testing.T) {
		const worker = "e2e-worker"
		workerDir := t.TempDir()
		platform.WriteLocoFile(t, workerDir, locofile.File{Partial: worker, Services: map[string]locofile.Service{
			worker: {Image: p.WorkerImage, Regions: map[string]locofile.Region{p.Region: platform.OneReplica()}},
		}})
		if out := w.MustLoco(
			t,
			workerDir,
			"deploy",
			"--yes",
			"--wait",
		).Stdout; !strings.Contains(
			out,
			"has no port, so it runs as a worker",
		) {
			t.Errorf("loco deploy does not say the worker takes no traffic:\n%s", out)
		}
		workerID := w.ResourceID(t, worker)
		for _, pod := range appPods(t, w, "app=resource-"+workerID) {
			if pod.Spec.Containers[0].ReadinessProbe != nil {
				t.Errorf("the worker's pod %s has a readiness probe", pod.Name)
			}
		}
		for _, name := range []string{"resource-" + workerID, worker} {
			if found, err := p.Exists(t.Context(), "-n", w.Namespace, "service", name); err != nil || found {
				t.Errorf("the worker has Service %s (%v)", name, err)
			}
		}
	})
}

// statusApp is the app most of TestResourceStatus follows.
const statusApp = "e2e-status"

// status is the app TestResourceStatus follows and where its loco.yaml is.
type status struct {
	w        *platform.Workspace
	dir      string
	id       string
	selector string
}

// failedRolloutKeepsServing deploys two replicas behind the gateway, then a version that exits
// without listening: the rollout fails, requests keep succeeding, and the old ReplicaSet keeps
// both ready replicas.
func (s *status) failedRolloutKeepsServing(t *testing.T) {
	w := s.w
	const app = "e2e-rollout"
	host := w.Host(app)
	dir := t.TempDir()
	// No health check: the next version runs for a few seconds without listening and exits, and
	// must not displace any old replica in that time.
	service := platform.ImageService(p.PublicImage, host)
	service.Health = nil
	service.Regions = map[string]locofile.Region{p.Region: twoReplicas()}
	file := locofile.File{Partial: app, Services: map[string]locofile.Service{app: service}}
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--yes")
	twoReady := func(ctx context.Context) error {
		current, err := statusOf(ctx, w, app)
		if err != nil {
			return err
		}
		if current.status != resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY ||
			current.region.GetReadyReplicas() != 2 ||
			current.region.GetDesiredReplicas() != 2 {
			return fmt.Errorf(
				"%v with %d of %d ready",
				current.status,
				current.region.GetReadyReplicas(),
				current.region.GetDesiredReplicas(),
			)
		}
		return nil
	}
	platform.Eventually(
		t,
		statusTimeout,
		app+" to finish its first rollout on two replicas",
		func(ctx context.Context) error {
			if err := twoReady(ctx); err != nil {
				return err
			}
			if region := regionStatus(
				t,
				w,
				app,
			); region.GetPlacementStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING {
				return fmt.Errorf("deployment %v", region.GetPlacementStatus())
			}
			return nil
		},
	)
	oldDeployment := regionStatus(t, w, app).GetDeploymentId()
	id := w.ResourceID(t, app)
	selector := "app=resource-" + id
	var replicaSets appsv1.ReplicaSetList
	p.MustGet(t, &replicaSets, "-n", w.Namespace, "replicasets", "-l", selector)
	oldHash := replicaSets.Items[0].Labels["pod-template-hash"]

	gateway, err := p.GatewayService(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const poller = "e2e-rollout-poller"
	p.StartPod(t, platform.ProbePod{Namespace: p.Namespace, Name: poller, Command: []string{
		"sh",
		"-c",
		fmt.Sprintf(
			`while :; do if wget -q -T 2 -O /dev/null --header "Host: %s" "http://%s.%s.svc.cluster.local/"; `+
				`then echo ok; else echo fail; fi; sleep 0.2; done`,
			host,
			gateway,
			p.Namespace,
		),
	}})
	p.DeleteOnCleanup(t, "-n", p.Namespace, "pod", poller)
	count := func(result string) int {
		logs, err := p.Kubectl(t.Context(), "-n", p.Namespace, "logs", poller)
		if err != nil {
			t.Log(err)
		}
		return strings.Count("\n"+logs, "\n"+result+"\n")
	}
	platform.Eventually(t, 2*time.Minute, "requests through the gateway to reach "+app, func(context.Context) error {
		if served := count("ok"); served < 10 {
			return fmt.Errorf("%d requests served", served)
		}
		return nil
	})
	servedBefore := count("ok")
	samples := sampleReplicaSets(t, w.Namespace, selector)

	crashingService := withImage(file.Services[app], p.CrashingImage)
	crashingService.Deploy = &locofile.Deploy{Timeout: new(int32(locofile.MinDeployTimeout))}
	file.Services[app] = crashingService
	platform.WriteLocoFile(t, dir, file)
	crashing := w.Loco(t.Context(), dir, nil, "deploy", "--yes", "--wait")
	newDeployment := regionStatus(t, w, app).GetDeploymentId()
	failure := fmt.Sprintf("deployment %s for %s in %s failed", newDeployment, app, p.Region)
	if crashing.Err == nil || !strings.Contains(strings.Join(strings.Fields(crashing.Output()), " "), failure) {
		t.Errorf("loco deploy --wait of the crashing version: %v, want an error naming %q:\n%s",
			crashing.Err, failure, crashing.Output())
	}
	platform.Eventually(t, 2*time.Minute, "the stopped version's replica to go away", func(context.Context) error {
		for _, pod := range appPods(t, w, selector) {
			if pod.Labels["pod-template-hash"] != oldHash {
				return fmt.Errorf("replica %s of the stopped version remains", pod.Name)
			}
		}
		return nil
	})
	recorded := samples.stop()
	served, failed := count("ok"), count("fail")
	if served <= servedBefore {
		t.Errorf(
			"requests stopped reaching the app during the failed rollout (%d served before, %d after)",
			servedBefore,
			served,
		)
	}
	if failed != 0 {
		t.Errorf("%d requests failed during the failed rollout", failed)
	}
	newSamples := 0
	for _, sample := range recorded {
		if sample.hash != oldHash {
			newSamples++
			if sample.replicas > 1 {
				t.Errorf("the rollout started %d new replicas, want at most one", sample.replicas)
			}
		} else if sample.replicas < 2 || sample.ready < 2 {
			t.Errorf("the old ReplicaSet dropped to %d desired, %d ready replicas", sample.replicas, sample.ready)
		}
	}
	if newSamples < 10 {
		t.Errorf("%d replica samples cover the new ReplicaSet, want at least 10", newSamples)
	}
	if status := getDeployment(
		t,
		newDeployment,
	).GetStatus(); status != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED {
		t.Errorf("the API reports the new deployment %v, want failed", status)
	}
	checkDeploymentFailedEvent(t, w, id, newDeployment, app)
	if err := twoReady(t.Context()); err != nil {
		t.Errorf("the API does not report the app healthy while the old replicas serve: %v", err)
	}
	if region := regionStatus(t, w, app); region.GetDeploymentId() != newDeployment ||
		region.GetServingDeploymentId() != oldDeployment {
		t.Errorf("the region reports deployment %s serving %s, want %s serving %s",
			region.GetDeploymentId(), region.GetServingDeploymentId(), newDeployment, oldDeployment)
	}
	requireServingReplicas(t, getDeployment(t, newDeployment), oldDeployment, 2)
	if getDeployment(t, oldDeployment).GetPlacements()[0].GetLive() {
		t.Error("the serving deployment is reported active")
	}
}

func requireServingReplicas(t *testing.T, observed *deploymentv1.Deployment, deploymentID string, want int) {
	t.Helper()
	placement := observed.GetPlacements()[0]
	if !placement.GetLive() {
		t.Fatal("the observed desired deployment is not live")
	}
	ready := 0
	for _, replica := range placement.GetReplicas() {
		if !replica.GetReady() {
			continue
		}
		if replica.GetDeploymentId() != deploymentID {
			t.Fatalf("ready replica belongs to %q, want %q", replica.GetDeploymentId(), deploymentID)
		}
		ready++
	}
	if ready != want {
		t.Fatalf("deployment %s has %d reported ready replicas, want %d", deploymentID, ready, want)
	}
}

// checkDeploymentFailedEvent checks one deployment.failed event names the deployment, its region and
// its resource, and the cluster's agent that reported it.
func checkDeploymentFailedEvent(t *testing.T, w *platform.Workspace, resourceID, deploymentID, app string) {
	t.Helper()
	failedEvents := slices.DeleteFunc(
		resourceEvents(t.Context(), t, w, resourceID, "deployment.failed"),
		func(event *eventv1.Event) bool { return event.GetSubjectId() != deploymentID },
	)
	if len(failedEvents) != 1 {
		t.Fatalf("%d deployment.failed events name deployment %s, want one", len(failedEvents), deploymentID)
	}
	data := failedEvents[0].GetData().GetFields()
	regions := data["regions"].GetListValue().GetValues()
	if len(regions) != 1 || regions[0].GetStringValue() != p.Region {
		t.Errorf("the deployment.failed event names regions %v, want %q", regions, p.Region)
	}
	if name := data["resource_name"].GetStringValue(); name != app {
		t.Errorf("the deployment.failed event names resource %q, want %q", name, app)
	}
	if producer := failedEvents[0].GetProducer(); producer.GetType() != "agent" || producer.GetId() == "" {
		t.Errorf("the deployment.failed event's producer is %v, want a cluster's agent", producer)
	}
}

func withImage(service locofile.Service, image string) locofile.Service {
	service.Image = image
	return service
}

type replicaSample struct {
	hash            string
	replicas, ready int32
}

type sampler struct {
	stopped chan struct{}
	done    sync.WaitGroup
	samples []replicaSample
}

// sampleReplicaSets records each second the desired and ready replicas of every ReplicaSet the
// selector matches, until stop.
func sampleReplicaSets(t *testing.T, namespace, selector string) *sampler {
	t.Helper()
	s := &sampler{stopped: make(chan struct{})}
	s.done.Go(func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			var list appsv1.ReplicaSetList
			if err := p.Get(t.Context(), &list, "-n", namespace, "replicasets", "-l", selector); err == nil {
				for _, set := range list.Items {
					replicas := int32(0)
					if set.Spec.Replicas != nil {
						replicas = *set.Spec.Replicas
					}
					s.samples = append(
						s.samples,
						replicaSample{set.Labels["pod-template-hash"], replicas, set.Status.ReadyReplicas},
					)
				}
			}
			select {
			case <-s.stopped:
				return
			case <-ticker.C:
			}
		}
	})
	t.Cleanup(func() { s.stop() })
	return s
}

func (s *sampler) stop() []replicaSample {
	select {
	case <-s.stopped:
	default:
		close(s.stopped)
	}
	s.done.Wait()
	return s.samples
}

func appPods(t *testing.T, w *platform.Workspace, selector string) []corev1.Pod {
	t.Helper()
	var pods corev1.PodList
	p.MustGet(t, &pods, "-n", w.Namespace, "pods", "-l", selector)
	return pods.Items
}

func getDeployment(t *testing.T, id string) *deploymentv1.Deployment {
	t.Helper()
	response, err := p.User.Deployment.GetDeployment(t.Context(), &deploymentv1.GetDeploymentRequest{DeploymentId: id})
	if err != nil {
		t.Fatal(err)
	}
	return response.GetDeployment()
}

// appStatus is the resource's status in its one environment, and its one region's status there.
type appStatus struct {
	status resourcev1.ResourceStatus
	region *resourcev1.RegionStatus
}

func statusOf(ctx context.Context, w *platform.Workspace, app string) (appStatus, error) {
	resource, err := w.Resource(ctx, app)
	if err != nil {
		return appStatus{}, err
	}
	for _, environment := range resource.GetEnvironmentStatuses() {
		if environment.GetEnvironmentId() == w.EnvironmentID && len(environment.GetRegions()) > 0 {
			return appStatus{status: environment.GetStatus(), region: environment.GetRegions()[0]}, nil
		}
	}
	return appStatus{}, fmt.Errorf("%s reports no region status in environment %s", app, w.EnvironmentID)
}

func regionStatus(t *testing.T, w *platform.Workspace, app string) *resourcev1.RegionStatus {
	t.Helper()
	status, err := statusOf(t.Context(), w, app)
	if err != nil {
		t.Fatal(err)
	}
	return status.region
}

func waitStatus(t *testing.T, w *platform.Workspace, want resourcev1.ResourceStatus) {
	t.Helper()
	const app = statusApp
	platform.Eventually(
		t,
		statusTimeout,
		fmt.Sprintf("the API to report %s %v", app, want),
		func(ctx context.Context) error {
			current, err := statusOf(ctx, w, app)
			if err != nil {
				return err
			}
			if current.status != want {
				return fmt.Errorf("status %v", current.status)
			}
			return nil
		},
	)
}

func waitRolloutFinished(t *testing.T, w *platform.Workspace, app string) {
	t.Helper()
	platform.Eventually(t, statusTimeout, app+"'s rollout to finish", func(ctx context.Context) error {
		current, err := statusOf(ctx, w, app)
		if err != nil {
			return err
		}
		if current.region.GetPlacementStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING ||
			current.status != resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY {
			return fmt.Errorf("deployment %v, status %v", current.region.GetPlacementStatus(), current.status)
		}
		var started bool
		if err := p.DB.QueryRow(ctx, "SELECT started_at IS NOT NULL FROM deployments WHERE id = $1",
			current.region.GetDeploymentId()).Scan(&started); err != nil {
			return err
		}
		if !started {
			return errors.New("deployment running but not yet started")
		}
		return nil
	})
}

func templateRestartedAt(t *testing.T, w *platform.Workspace, selector string) string {
	t.Helper()
	var deployments appsv1.DeploymentList
	p.MustGet(t, &deployments, "-n", w.Namespace, "deployments", "-l", selector)
	if len(deployments.Items) == 0 {
		t.Fatalf("no Deployment matches %s", selector)
	}
	return deployments.Items[0].Spec.Template.Annotations[locolabels.AnnotationRestartedAt]
}

func deploymentCount(t *testing.T, resourceID string) int {
	t.Helper()
	var count int
	if err := p.DB.QueryRow(t.Context(), "SELECT count(*) FROM deployments WHERE resource_id = $1", resourceID).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func restartingEvents(ctx context.Context, t *testing.T, w *platform.Workspace, resourceID string) []*eventv1.Event {
	t.Helper()
	var crashes []*eventv1.Event
	for _, event := range resourceEvents(ctx, t, w, resourceID, "resource.degraded") {
		if event.GetReason() == "restarting" {
			crashes = append(crashes, event)
		}
	}
	return crashes
}

func eventIDs(t *testing.T, w *platform.Workspace, resourceID string) []string {
	t.Helper()
	events := resourceEvents(t.Context(), t, w, resourceID, "resource.degraded")
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.GetId())
	}
	slices.Sort(ids)
	return ids
}

func resourceEvents(
	ctx context.Context,
	t *testing.T,
	w *platform.Workspace,
	resourceID, eventType string,
) []*eventv1.Event {
	t.Helper()
	listed, err := p.User.Event.ListEvents(ctx, &eventv1.ListEventsRequest{
		OrgId:         w.OrgID,
		WorkspaceId:   w.ID,
		ResourceId:    resourceID,
		EnvironmentId: w.EnvironmentID,
		Filter:        &eventv1.EventFilter{Types: []string{eventType}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return listed.GetEvents()
}

func dumpPlacement(t *testing.T, w *platform.Workspace, resourceID string) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	rows, err := p.DB.Query(
		ctx,
		`SELECT p.desired_revision, p.applied_revision, p.ready_replicas, p.status_updated_at, p.rollout
 FROM placements p
 WHERE p.resource_id = $1`,
		resourceID,
	)
	if err == nil {
		for rows.Next() {
			values, err := rows.Values()
			t.Logf("placement: %v %v", values, err)
		}
		rows.Close()
	}
	for _, args := range [][]string{
		{"-n", w.Namespace, "get", "placements", "-l", "loco.io/resource-id=" + resourceID, "-o", "jsonpath={.status}"},
		{"-n", w.Namespace, "get", "pods", "-l", "app=resource-" + resourceID, "-o", "yaml"},
	} {
		out, err := p.Kubectl(ctx, args...)
		t.Logf("kubectl %s:\n%s%v", strings.Join(args, " "), out, err)
	}
}

func (s *status) deployReportsHealthy(t *testing.T) {
	const app = statusApp
	w, dir := s.w, s.dir
	w.MustLoco(t, dir, "deploy", "--yes")
	waitRolloutFinished(t, w, app)
	resource, err := w.Resource(t.Context(), app)
	if err != nil {
		t.Fatal(err)
	}
	if got := resource.GetCreatedBy(); got != p.UserID {
		t.Errorf("resource creator = %q, want %s", got, p.UserID)
	}
	region := regionStatus(t, w, app)
	ready := resourceEvents(t.Context(), t, w, w.ResourceID(t, app), "deployment.ready")
	if len(ready) != 1 || ready[0].GetSubjectId() != region.GetDeploymentId() {
		t.Fatalf("deployment.ready events = %v, want the running deployment", ready)
	}
	if region.GetReadyReplicas() != 1 || region.GetDesiredReplicas() != 1 {
		t.Errorf(
			"region reports %d of %d replicas ready, want 1 of 1",
			region.GetReadyReplicas(),
			region.GetDesiredReplicas(),
		)
	}
	if out := w.MustLoco(t, dir, "resource", "status", app).Stdout; !strings.Contains(out, "Healthy") {
		t.Errorf("the table view does not show the environment healthy:\n%s", out)
	}
	listed, err := p.User.Deployment.ListDeployments(
		t.Context(),
		&deploymentv1.ListDeploymentsRequest{WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.GetDeployments()) == 0 {
		t.Error("the environment's deployment list omits the running resource")
	}
	for _, deployment := range listed.GetDeployments() {
		started, created := deployment.GetStartedAt(), deployment.GetCreatedAt()
		if started == nil || started.AsTime().Before(created.AsTime()) {
			t.Errorf("deployment start = %v, created = %v", started, created)
		}
		if deployment.GetEnvironmentId() != w.EnvironmentID {
			t.Errorf(
				"the environment's deployment list holds a deployment of environment %s",
				deployment.GetEnvironmentId(),
			)
		}
	}
	w.WithoutScope(t, func() {
		out := w.MustLoco(t, dir, "resource", "status", app, "--org", w.OrgName, "--workspace", w.Name).Stdout
		if !strings.Contains(out, "Healthy") {
			t.Errorf("a workspace member resolving the workspace by name sees no Healthy status:\n%s", out)
		}
	})
}

func (s *status) restartKeepsDeployment(t *testing.T) {
	const app = statusApp
	w, dir, id, selector := s.w, s.dir, s.id, s.selector
	// A replica reports ready before it has stayed ready long enough to finish the rollout.
	waitRolloutFinished(t, w, app)
	before := templateRestartedAt(t, w, selector)
	pods := appPods(t, w, selector)
	deploymentID := regionStatus(t, w, app).GetDeploymentId()
	count := deploymentCount(t, id)
	w.MustLoco(t, dir, "resource", "restart", app, "--env", platform.Production)
	platform.Eventually(
		t,
		revisionTimeout,
		"the restart to reach the pod template",
		func(context.Context) error {
			if restarted := templateRestartedAt(t, w, selector); restarted == before {
				return fmt.Errorf("restart time still %q", restarted)
			}
			return nil
		},
	)
	p.MustKubectl(t, "-n", w.Namespace, "rollout", "status", "deployment", "-l", selector, "--timeout=180s")
	waitStatus(t, w, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY)
	for _, after := range appPods(t, w, selector) {
		for _, pod := range pods {
			if pod.UID == after.UID && after.DeletionTimestamp == nil {
				t.Errorf("pod %s kept running through the restart", pod.Name)
			}
		}
	}
	if got := regionStatus(t, w, app).GetDeploymentId(); got != deploymentID {
		t.Errorf("the restart replaced deployment %s with %s", deploymentID, got)
	}
	if got := deploymentCount(t, id); got != count {
		t.Errorf("the restart created %d deployment records", got-count)
	}
	restarts, err := p.User.Audit.ListAudit(t.Context(), &auditv1.ListAuditRequest{
		OrgId: w.OrgID, ResourceId: id, Actions: []string{"resource.restarted"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(restarts.GetRecords()) == 0 {
		t.Error("the audit log lacks resource.restarted")
	}
}

func (s *status) unavailable(t *testing.T) {
	const app = statusApp
	w, selector := s.w, s.selector
	p.MustKubectl(t, "cordon", p.Node())
	t.Cleanup(func() {
		if _, err := p.Kubectl(context.WithoutCancel(t.Context()), "uncordon", p.Node()); err != nil {
			t.Error(err)
		}
	})
	p.MustKubectl(t, "-n", w.Namespace, "delete", "pods", "-l", selector, "--wait=false")
	waitStatus(t, w, resourcev1.ResourceStatus_RESOURCE_STATUS_UNAVAILABLE)
	region := regionStatus(t, w, app)
	problem := environmentProblem(t, w, app)
	p.MustKubectl(t, "uncordon", p.Node())
	if problem.GetStatus() != region.GetStatus() || problem.GetRegion() != region.GetRegion() ||
		problem.GetMessage() != region.GetMessage() {
		t.Errorf("the environment's problem %v differs from the region %v", problem, region)
	}
	if region.GetPlacementStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_DEGRADED {
		t.Errorf("the deployment reads %v while its pods cannot run, want degraded", region.GetPlacementStatus())
	}
	if region.GetReadyReplicas() != 0 {
		t.Errorf("the region reports %d ready replicas, want none", region.GetReadyReplicas())
	}
	waitStatus(t, w, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY)
	if problem := environmentProblem(t, w, app); problem != nil {
		t.Errorf("healthy %s still lists the problem %v", app, problem)
	}
}

// environmentProblem is app's problem in the workspace's environment, nil when it has none.
func environmentProblem(t *testing.T, w *platform.Workspace, app string) *resourcev1.ResourceProblem {
	t.Helper()
	response, err := p.User.Resource.ListEnvironmentProblems(t.Context(), &resourcev1.ListEnvironmentProblemsRequest{
		WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, PageSize: 200,
	})
	if err != nil {
		t.Fatalf("list environment problems: %v", err)
	}
	for _, problem := range response.GetProblems() {
		if problem.GetName() == app {
			return problem
		}
	}
	return nil
}

func (s *status) rolloutAcceptsMutations(t *testing.T) {
	const app = statusApp
	w, dir, id := s.w, s.dir, s.id
	if err := p.SignalAgent(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	resumed := false
	resume := func() {
		if !resumed {
			resumed = true
			if err := p.SignalAgent(syscall.SIGCONT); err != nil {
				t.Error(err)
			}
		}
	}
	defer resume()
	before := deploymentCount(t, id)
	w.MustLoco(t, dir, "resource", "scale", app, "--cpu", "125m")
	w.MustLoco(t, dir, "resource", "scale", app, "--cpu", "150m")
	w.MustLoco(t, dir, "secret", "set", "--env", platform.Production, "ROLLOUT_TEST=changed")
	replacement, err := p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
		ResourceId:    id,
		EnvironmentId: w.EnvironmentID,
		Regions:       []string{p.Region},
		Spec: &deploymentv1.DeploymentSpec{
			Spec: &deploymentv1.DeploymentSpec_Service{Service: &deploymentv1.ServiceDeploymentSpec{
				Build: &deploymentv1.BuildSource{Type: imageBuild, Image: p.PublicImage},
				Port:  new(int32(8080)),
				Env:   map[string]string{"ROLLOUT_TEST": "changed"},
			}},
		},
	})
	if err != nil {
		t.Fatalf("a replacement deployment during a rollout: %v", err)
	}
	resume()
	waitRolloutFinished(t, w, app)
	rows, err := p.DB.Query(
		t.Context(),
		`SELECT id::text, status::text FROM deployments WHERE resource_id = $1 ORDER BY created_at, id OFFSET $2`,
		id,
		before,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	var last string
	for rows.Next() {
		var deploymentID, status string
		if scanErr := rows.Scan(&deploymentID, &status); scanErr != nil {
			t.Fatal(scanErr)
		}
		got, last = append(got, status), deploymentID
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	want := []string{"canceled", "canceled", "running"}
	if !slices.Equal(got, want) || last != replacement.GetDeploymentId() {
		t.Errorf("deployments after the rollout = %v ending with %s, want %v ending with %s",
			got, last, want, replacement.GetDeploymentId())
	}
}

func (s *status) cancelKeepsPreviousServing(t *testing.T) {
	const app = statusApp
	w, id := s.w, s.id
	waitRolloutFinished(t, w, app)
	previous := regionStatus(t, w, app).GetDeploymentId()
	created, err := p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
		ResourceId:    id,
		EnvironmentId: w.EnvironmentID,
		Regions:       []string{p.Region},
		Spec: &deploymentv1.DeploymentSpec{
			Spec: &deploymentv1.DeploymentSpec_Service{Service: &deploymentv1.ServiceDeploymentSpec{
				Build: &deploymentv1.BuildSource{Type: imageBuild, Image: p.WorkerImage},
				Port:  new(int32(8080)),
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.User.Deployment.CancelDeployment(t.Context(), &deploymentv1.CancelDeploymentRequest{
		DeploymentId: created.GetDeploymentId(),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := p.User.Deployment.GetDeployment(t.Context(), &deploymentv1.GetDeploymentRequest{
		DeploymentId: created.GetDeploymentId(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetDeployment().GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELED ||
		got.GetDeployment().GetCanceledBy().GetType() != "user" {
		t.Errorf("the canceled deployment reads %v canceled by %v, want canceled by the user",
			got.GetDeployment().GetStatus(), got.GetDeployment().GetCanceledBy())
	}
	runsPrevious := func(ctx context.Context) error {
		out, kubectlErr := p.Kubectl(
			ctx,
			"-n", w.Namespace, "get", "placements", "-l", "loco.io/resource-id="+id,
			"-o", "jsonpath={.items[0].spec.deploymentId}",
		)
		if kubectlErr != nil {
			return kubectlErr
		}
		if strings.TrimSpace(out) != previous {
			return fmt.Errorf("deployment %q, want %s", out, previous)
		}
		return nil
	}
	platform.Eventually(t, statusTimeout, "the Application to run the previous deployment", runsPrevious)
	waitRolloutFinished(t, w, app)
	if current := regionStatus(t, w, app).GetDeploymentId(); current != previous {
		t.Errorf("the region runs %s after the cancel, want %s", current, previous)
	}
}

func (s *status) suspension(t *testing.T) {
	const app = statusApp
	w, dir, selector := s.w, s.dir, s.selector
	_, err := p.User.OrgAdmin.SuspendOrg(
		t.Context(),
		&adminv1.SuspendOrgRequest{OrgId: w.OrgID, Reason: suspensionReason},
	)
	if code := connect.CodeOf(err); code != connect.CodePermissionDenied {
		t.Errorf(
			"an organization member suspending the organization: code %v (%v), want permission_denied",
			code,
			err,
		)
	}
	suspended, err := p.Admin.OrgAdmin.SuspendOrg(
		t.Context(),
		&adminv1.SuspendOrgRequest{OrgId: w.OrgID, Reason: suspensionReason},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(suspended.String(), suspensionReason) {
		t.Errorf("the suspended organization %v does not carry the reason", suspended)
	}
	platform.Eventually(t, 2*time.Minute, "the suspended app's pods to stop", func(context.Context) error {
		if pods := appPods(t, w, selector); len(pods) != 0 {
			return fmt.Errorf("%d pods", len(pods))
		}
		return nil
	})
	if result := w.Loco(
		t.Context(),
		dir,
		nil,
		"resource",
		"scale",
		app,
		"--cpu",
		"175m",
	); result.Err == nil ||
		!strings.Contains(result.Output(), suspensionReason) {
		t.Errorf("scaling while suspended: %v\n%s", result.Err, result.Output())
	}
	if out := w.MustLoco(t, dir, "resource", "status", app).Stdout; !strings.Contains(out, app) {
		t.Errorf("the service does not read while suspended:\n%s", out)
	}
	if _, err := p.Admin.OrgAdmin.ResumeOrg(t.Context(), &adminv1.ResumeOrgRequest{OrgId: w.OrgID}); err != nil {
		t.Fatal(err)
	}
	platform.Eventually(t, statusTimeout, "the resumed app's pod to run", func(context.Context) error {
		for _, pod := range appPods(t, w, selector) {
			if pod.Status.Phase == corev1.PodRunning {
				return nil
			}
		}
		return errors.New("no running pod")
	})
	waitStatus(t, w, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY)
	w.MustLoco(t, dir, "resource", "scale", app, "--cpu", "175m")
	waitRolloutFinished(t, w, app)
}

func (s *status) restartingEvent(t *testing.T) {
	w := s.w
	const crashing = "e2e-runtime-crash"
	crashDir := t.TempDir()
	service := platform.ImageService(p.PublicImage)
	service.Health = &locofile.Health{
		Path:          "/missing-health-check",
		Interval:      new(int32(5)),
		Timeout:       new(int32(1)),
		FailThreshold: new(int32(1)),
	}
	service.Deploy = &locofile.Deploy{Restart: locofile.RestartAlways}
	platform.WriteLocoFile(
		t,
		crashDir,
		locofile.File{Partial: crashing, Services: map[string]locofile.Service{crashing: service}},
	)
	// Deployment acceptance succeeds before the runtime failure is observed.
	w.MustLoco(t, crashDir, "deploy", "--yes")
	crashID := w.ResourceID(t, crashing)
	t.Cleanup(func() {
		if t.Failed() {
			dumpPlacement(t, w, crashID)
		}
	})
	platform.Eventually(
		t,
		statusTimeout,
		"one restarting event through ListEvents",
		func(ctx context.Context) error {
			if events := restartingEvents(ctx, t, w, crashID); len(events) != 1 {
				return fmt.Errorf("%d restarting events", len(events))
			}
			return nil
		},
	)
	before := eventIDs(t, w, crashID)
	p.StopAgent()
	var reconnectAfter time.Time
	if err := p.DB.QueryRow(t.Context(), "SELECT status_updated_at FROM placements WHERE resource_id = $1", crashID).
		Scan(&reconnectAfter); err != nil {
		t.Fatal(err)
	}
	if err := p.StartAgent(t.Context(), p.APIURL, ""); err != nil {
		t.Fatal(err)
	}
	platform.Eventually(
		t,
		2*time.Minute,
		"the reconnected agent to report the crashing placement",
		func(ctx context.Context) error {
			var reported bool
			const query = "SELECT status_updated_at > $2 FROM placements WHERE resource_id = $1"
			if err := p.DB.QueryRow(ctx, query, crashID, reconnectAfter).
				Scan(&reported); err != nil {
				return err
			}
			if !reported {
				return fmt.Errorf("no report since %s", reconnectAfter)
			}
			return nil
		},
	)
	if after := eventIDs(t, w, crashID); !slices.Equal(after, before) {
		t.Errorf("the replay changed the resource's degradation events from %v to %v", before, after)
	}
	if events := restartingEvents(t.Context(), t, w, crashID); len(events) != 1 {
		t.Errorf("%d restarting events after the replay, want 1", len(events))
	}
}

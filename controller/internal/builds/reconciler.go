package builds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/team-loco/loco/controller/internal/isolation"
	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/tracing"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	labelJobName           = "batch.kubernetes.io/job-name"
	labelJobControllerUID  = "batch.kubernetes.io/controller-uid"
	policyPrivateEgress    = "allow-private-egress"
	maxBuildMessageLength  = 1024
	buildCacheLagRequeue   = time.Second
	jobReasonDeadline      = "DeadlineExceeded"
	reasonOOMKilled        = "OOMKilled"
	buildMessageWaiting    = "waiting for the build pod to start"
	buildMessageRunning    = "building"
	buildMessageSucceeded  = "build succeeded"
	buildMessageJobDeleted = "the build job was deleted before it finished"
	reconcileSpan          = "build.reconcile"
	buildIDAttr            = "loco.build.id"
	resourceIDAttr         = "loco.resource.id"
)

var (
	errBuildPodGone = errors.New("the build pod is gone, so the pushed digest is unknown")
	sha256Digest    = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	stuckReasons    = []string{
		"CreateContainerError",
		"ErrImagePull",
		"ErrImageNeverPull",
		"ImagePullBackOff",
		"InvalidImageName",
	}
)

type Reconciler struct {
	client.Client
	Scheme            *runtime.Scheme
	APIReader         client.Reader
	Config            Config
	LocoNamespace     string
	PullSecretName    string
	RegistryTokenMode bool
}

// buildResult is the termination message the builder writes; keep it in sync with
// result in builder/main.go.
type buildResult struct {
	ImageDigest string   `json:"imageDigest"`
	CacheDigest string   `json:"cacheDigest"`
	Cmd         []string `json:"cmd"`
	// Volumes is nil when the builder reports none of the image's VOLUME folders, not even an empty list.
	Volumes []string `json:"volumes"`
}

// +kubebuilder:rbac:groups=infra.loco.io,namespace=loco-builds,resources=builds,verbs=get;list;watch
// +kubebuilder:rbac:groups=infra.loco.io,namespace=loco-builds,resources=builds/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infra.loco.io,namespace=loco-builds,resources=builds/finalizers,verbs=update
// +kubebuilder:rbac:groups=batch,namespace=loco-builds,resources=jobs,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=core,namespace=loco-builds,resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,namespace=loco-builds,resources=secrets,verbs=create;patch
// +kubebuilder:rbac:groups=networking.k8s.io,namespace=loco-builds,resources=networkpolicies,verbs=create;patch
// +kubebuilder:rbac:groups=core,resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=servicecidrs,verbs=get;list;watch

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return tracing.Reconcile(ctx, reconcileSpan, req, func(ctx context.Context) (ctrl.Result, error) {
		return r.reconcile(ctx, req)
	})
}

func (r *Reconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	build := &locov1alpha1.Build{}
	if err := r.Get(ctx, req.NamespacedName, build); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get build: %w", err)
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String(buildIDAttr, build.Spec.BuildID),
		attribute.String(resourceIDAttr, build.Spec.ResourceID),
	)
	tracing.Link(ctx, build.Annotations[locov1alpha1.KeyTraceparent])
	if build.Finished() || !build.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	original := build.DeepCopy()
	result, err := r.reconcileBuild(ctx, build)
	if statusErr := r.patchBuildStatus(ctx, build, original); statusErr != nil {
		return ctrl.Result{}, errors.Join(err, statusErr)
	}
	return result, err
}

func (r *Reconciler) reconcileBuild(ctx context.Context, build *locov1alpha1.Build) (ctrl.Result, error) {
	key := client.ObjectKeyFromObject(build)
	job := &batchv1.Job{}
	err := r.Get(ctx, key, job)
	if apierrors.IsNotFound(err) {
		if build.Status.Phase == "" {
			return r.startBuild(ctx, build)
		}
		return r.handleMissingJob(ctx, build)
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get job %s: %w", key, err)
	}
	if !metav1.IsControlledBy(job, build) {
		message := fmt.Sprintf("job %s already exists and does not belong to this build", key)
		finishBuild(build, locov1alpha1.BuildPhaseFailed, message)
		return ctrl.Result{}, nil
	}
	return r.observeJob(ctx, build, job)
}

func (r *Reconciler) handleMissingJob(ctx context.Context, build *locov1alpha1.Build) (ctrl.Result, error) {
	key := client.ObjectKeyFromObject(build)
	live := &batchv1.Job{}
	err := r.APIReader.Get(ctx, key, live)
	if err == nil {
		return ctrl.Result{RequeueAfter: buildCacheLagRequeue}, nil
	}
	if !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("get job %s: %w", key, err)
	}
	finishBuild(build, locov1alpha1.BuildPhaseCanceled, buildMessageJobDeleted)
	return ctrl.Result{}, nil
}

func (r *Reconciler) startBuild(ctx context.Context, build *locov1alpha1.Build) (ctrl.Result, error) {
	if err := r.ensureBuildNetworkPolicies(ctx); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.copyStaticSecrets(ctx); err != nil {
		return ctrl.Result{}, err
	}
	job, err := r.buildJob(build)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Create(ctx, job); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return ctrl.Result{RequeueAfter: buildCacheLagRequeue}, nil
		}
		return ctrl.Result{}, fmt.Errorf("create job %s/%s: %w", job.Namespace, job.Name, err)
	}
	slog.InfoContext(ctx, "build job created", "namespace", job.Namespace, "name", job.Name)
	build.Status.Phase = locov1alpha1.BuildPhasePending
	build.Status.Message = buildMessageWaiting
	return ctrl.Result{}, nil
}

func (r *Reconciler) observeJob(
	ctx context.Context,
	build *locov1alpha1.Build,
	job *batchv1.Job,
) (ctrl.Result, error) {
	if jobConditionTrue(job, batchv1.JobComplete) {
		return r.completeBuild(ctx, build, job)
	}
	if cond := jobCondition(job, batchv1.JobFailed); cond != nil && cond.Status == corev1.ConditionTrue {
		pod, err := newestBuildPod(ctx, r.APIReader, job)
		if err != nil {
			return ctrl.Result{}, err
		}
		observeBuildStage(build, pod)
		logFailure(ctx, build, pod)
		message := r.failureMessage(cond, pod)
		finishBuild(build, locov1alpha1.BuildPhaseFailed, message)
		return ctrl.Result{}, nil
	}
	pod, err := newestBuildPod(ctx, r.Client, job)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pod == nil {
		return ctrl.Result{}, nil
	}
	observeBuildStage(build, pod)
	if message, stuck := stuckContainer(pod); stuck {
		finishBuild(build, locov1alpha1.BuildPhaseFailed, message)
		propagation := client.PropagationPolicy(metav1.DeletePropagationBackground)
		if err := r.Delete(ctx, job, propagation); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("delete stuck job %s/%s: %w", job.Namespace, job.Name, err)
		}
		return ctrl.Result{}, nil
	}
	if podStarted(pod) && build.Status.Phase != locov1alpha1.BuildPhaseRunning {
		build.Status.Phase = locov1alpha1.BuildPhaseRunning
		build.Status.Message = buildMessageRunning
		started := metav1.Now()
		if pod.Status.StartTime != nil {
			started = *pod.Status.StartTime
		}
		build.Status.StartedAt = &started
	}
	return ctrl.Result{}, nil
}

func (r *Reconciler) completeBuild(
	ctx context.Context,
	build *locov1alpha1.Build,
	job *batchv1.Job,
) (ctrl.Result, error) {
	pod, err := newestBuildPod(ctx, r.APIReader, job)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pod == nil {
		finishBuild(build, locov1alpha1.BuildPhaseFailed, errBuildPodGone.Error())
		return ctrl.Result{}, nil
	}
	observeBuildStage(build, pod)
	terminated := pushStatus(pod)
	if terminated == nil {
		return ctrl.Result{RequeueAfter: buildCacheLagRequeue}, nil
	}
	result, err := parsePushResult(terminated.Message)
	if err != nil {
		finishBuild(build, locov1alpha1.BuildPhaseFailed, err.Error())
		return ctrl.Result{}, nil
	}
	build.Status.ImageDigest = result.ImageDigest
	build.Status.CacheDigest = result.CacheDigest
	if railpackBuild(build) {
		build.Status.StartCommand = railpackStartCommand(result.Cmd)
	}
	// Postgres cannot store a path with a NUL byte.
	if result.Volumes != nil && !strings.Contains(strings.Join(result.Volumes, "/"), "\x00") {
		build.Status.ImageVolumes = &locov1alpha1.ImageVolumes{Paths: result.Volumes}
	}
	finishBuild(build, locov1alpha1.BuildPhaseSucceeded, buildMessageSucceeded)
	return ctrl.Result{}, nil
}

type buildStep struct {
	container string
	stage     locov1alpha1.BuildStage
}

var buildSteps = []buildStep{
	{buildContainerFetch, locov1alpha1.BuildStageFetch},
	{buildContainerPrepare, locov1alpha1.BuildStagePrepare},
	{buildContainerBuild, locov1alpha1.BuildStageBuild},
	{buildContainerPush, locov1alpha1.BuildStagePush},
}

func observeBuildStage(build *locov1alpha1.Build, pod *corev1.Pod) {
	if pod == nil {
		return
	}
	stage, started := buildStage(pod)
	if build.Status.Stage != stage {
		build.Status.Stage = stage
		build.Status.StageSince = nil
	}
	if build.Status.StageSince == nil && !started.IsZero() {
		build.Status.StageSince = &started
	}
}

// buildStage returns the earliest step that has not succeeded, or Push once every step has.
func buildStage(pod *corev1.Pod) (locov1alpha1.BuildStage, metav1.Time) {
	statuses := allContainerStatuses(pod)
	steps := podSteps(pod)
	if pod.Status.Phase == corev1.PodSucceeded {
		steps = buildSteps[len(buildSteps)-1:]
	}
	stage := steps[0].stage
	for i, step := range steps {
		at := slices.IndexFunc(statuses, func(s corev1.ContainerStatus) bool { return s.Name == step.container })
		if at < 0 {
			continue
		}
		stage = step.stage
		state := statuses[at].State
		switch {
		case state.Running != nil:
			return stage, state.Running.StartedAt
		case state.Terminated == nil:
			return stage, metav1.Time{}
		case state.Terminated.ExitCode != 0 || i == len(steps)-1:
			return stage, state.Terminated.StartedAt
		}
		stage = steps[i+1].stage
	}
	return stage, metav1.Time{}
}

// podSteps returns the steps the pod runs; a Dockerfile build has no Prepare step.
func podSteps(pod *corev1.Pod) []buildStep {
	containers := slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers)
	return slices.DeleteFunc(slices.Clone(buildSteps), func(step buildStep) bool {
		return !slices.ContainsFunc(containers, func(c corev1.Container) bool { return c.Name == step.container })
	})
}

func newestBuildPod(ctx context.Context, reader client.Reader, job *batchv1.Job) (*corev1.Pod, error) {
	pods := &corev1.PodList{}
	selector := client.MatchingLabels{labelJobControllerUID: string(job.UID)}
	namespace := client.InNamespace(job.Namespace)
	if err := reader.List(ctx, pods, namespace, selector); err != nil {
		return nil, fmt.Errorf("list pods of job %s/%s: %w", job.Namespace, job.Name, err)
	}
	var newest *corev1.Pod
	for i := range pods.Items {
		pod := &pods.Items[i]
		if newest == nil || newest.CreationTimestamp.Before(&pod.CreationTimestamp) {
			newest = pod
		}
	}
	return newest, nil
}

func jobCondition(job *batchv1.Job, conditionType batchv1.JobConditionType) *batchv1.JobCondition {
	for i := range job.Status.Conditions {
		if job.Status.Conditions[i].Type == conditionType {
			return &job.Status.Conditions[i]
		}
	}
	return nil
}

func jobConditionTrue(job *batchv1.Job, conditionType batchv1.JobConditionType) bool {
	cond := jobCondition(job, conditionType)
	return cond != nil && cond.Status == corev1.ConditionTrue
}

func podStarted(pod *corev1.Pod) bool {
	if pod.Status.Phase == corev1.PodRunning {
		return true
	}
	for _, status := range pod.Status.InitContainerStatuses {
		if status.State.Running != nil || status.State.Terminated != nil {
			return true
		}
	}
	return false
}

func allContainerStatuses(pod *corev1.Pod) []corev1.ContainerStatus {
	statuses := slices.Clone(pod.Status.InitContainerStatuses)
	return append(statuses, pod.Status.ContainerStatuses...)
}

func stuckContainer(pod *corev1.Pod) (string, bool) {
	for _, status := range allContainerStatuses(pod) {
		waiting := status.State.Waiting
		if waiting == nil || !slices.Contains(stuckReasons, waiting.Reason) {
			continue
		}
		return truncateMessage(waitingContainerMessage(status)), true
	}
	return "", false
}

func waitingContainerMessage(status corev1.ContainerStatus) string {
	waiting := status.State.Waiting
	message := fmt.Sprintf("%s step could not start: %s", status.Name, waiting.Reason)
	if waiting.Message != "" {
		message += ": " + waiting.Message
	}
	return message
}

// logFailure records the Kubernetes reasons that the build's message leaves out.
func logFailure(ctx context.Context, build *locov1alpha1.Build, pod *corev1.Pod) {
	if pod == nil {
		return
	}
	attrs := []any{"namespace", build.Namespace, "name", build.Name, "podReason", pod.Status.Reason}
	for _, status := range allContainerStatuses(pod) {
		if ended := status.State.Terminated; ended != nil && ended.ExitCode != 0 {
			attrs = append(attrs, slog.Group(status.Name, "reason", ended.Reason, "exitCode", ended.ExitCode))
		}
	}
	slog.WarnContext(ctx, "build pod failed", attrs...)
}

func (r *Reconciler) failureMessage(cond *batchv1.JobCondition, pod *corev1.Pod) string {
	if cond.Reason == jobReasonDeadline {
		message := fmt.Sprintf("build did not finish within %s", r.Config.Timeout.Duration)
		if pod != nil {
			for _, status := range allContainerStatuses(pod) {
				if status.State.Waiting == nil {
					continue
				}
				return truncateMessage(message + ": " + waitingContainerMessage(status))
			}
		}
		return truncateMessage(message)
	}
	if pod != nil {
		for _, status := range allContainerStatuses(pod) {
			terminated := status.State.Terminated
			if terminated == nil || terminated.ExitCode == 0 {
				continue
			}
			message := fmt.Sprintf("%s step failed with exit code %d", status.Name, terminated.ExitCode)
			if terminated.Reason == reasonOOMKilled {
				message = status.Name + " step ran out of memory"
			}
			if terminated.Message != "" {
				message += ": " + terminated.Message
			}
			return truncateMessage(message)
		}
	}
	if cond.Message != "" {
		return truncateMessage("build failed: " + cond.Message)
	}
	return "build failed"
}

// keeps the tail; internal/clip.Bytes keeps the head, update both together.
func truncateMessage(message string) string {
	if len(message) <= maxBuildMessageLength {
		return message
	}
	start := len(message) - maxBuildMessageLength
	for start < len(message) && !utf8.RuneStart(message[start]) {
		start++
	}
	return "..." + message[start:]
}

func pushStatus(pod *corev1.Pod) *corev1.ContainerStateTerminated {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == buildContainerPush && status.State.Terminated != nil {
			return status.State.Terminated
		}
	}
	return nil
}

func parsePushResult(message string) (buildResult, error) {
	var result buildResult
	if err := json.Unmarshal([]byte(message), &result); err != nil {
		return buildResult{}, fmt.Errorf("push step reported an unreadable result: %w", err)
	}
	if !sha256Digest.MatchString(result.ImageDigest) {
		return buildResult{}, fmt.Errorf("push step reported an invalid image digest %q", result.ImageDigest)
	}
	if result.CacheDigest != "" && !sha256Digest.MatchString(result.CacheDigest) {
		return buildResult{}, fmt.Errorf("push step reported an invalid cache digest %q", result.CacheDigest)
	}
	return result, nil
}

// railpackNoStartCommand is the CMD Railpack gives an image whose start command it did not detect.
const railpackNoStartCommand = "/bin/bash"

// railpackStartCommand is the line a Railpack image gives /bin/bash -c; Postgres cannot store one with a NUL byte.
func railpackStartCommand(cmd []string) *string {
	if len(cmd) != 1 || strings.ContainsRune(cmd[0], 0) {
		return nil
	}
	command := cmd[0]
	if command == railpackNoStartCommand {
		command = ""
	}
	return &command
}

func finishBuild(build *locov1alpha1.Build, phase, message string) {
	now := metav1.Now()
	build.Status.Phase = phase
	build.Status.Message = message
	build.Status.FinishedAt = &now
}

func (r *Reconciler) patchBuildStatus(
	ctx context.Context,
	build *locov1alpha1.Build,
	original *locov1alpha1.Build,
) error {
	if equality.Semantic.DeepEqual(original.Status, build.Status) {
		return nil
	}
	patch := client.MergeFrom(original)
	if err := r.Status().Patch(ctx, build, patch); err != nil {
		return fmt.Errorf("patch build status: %w", err)
	}
	return nil
}

func (r *Reconciler) copyStaticSecrets(ctx context.Context) error {
	if r.RegistryTokenMode {
		return nil
	}
	if err := r.copySecret(ctx, r.Config.PushSecretName, buildPushSecret); err != nil {
		return err
	}
	if r.PullSecretName == "" {
		return nil
	}
	return r.copySecret(ctx, r.PullSecretName, buildPullSecret)
}

func (r *Reconciler) copySecret(ctx context.Context, sourceName, targetName string) error {
	source := client.ObjectKey{Namespace: r.LocoNamespace, Name: sourceName}
	target := client.ObjectKey{Namespace: r.Config.Namespace, Name: targetName}
	labels := managed.Labels()
	return managed.CopyDockerConfig(ctx, r.APIReader, r.Client, source, target, labels)
}

func (r *Reconciler) buildNetworkPolicies(
	exclusions isolation.EgressExclusions,
) []*networkingv1ac.NetworkPolicyApplyConfiguration {
	namespace := r.Config.Namespace
	labels := managed.Labels()
	denyAll := isolation.DenyAllSpec()
	dnsEgress := isolation.DNSEgressSpec()
	internetEgress := isolation.InternetEgressSpec(exclusions)
	policies := make([]*networkingv1ac.NetworkPolicyApplyConfiguration, 0, 4)
	policies = append(policies,
		isolation.NamespacePolicy(isolation.PolicyDefaultDeny, namespace, labels, denyAll),
		isolation.NamespacePolicy(isolation.PolicyDNSEgress, namespace, labels, dnsEgress),
		isolation.NamespacePolicy(isolation.PolicyInternetEgress, namespace, labels, internetEgress),
	)
	rules := make([]*networkingv1ac.NetworkPolicyEgressRuleApplyConfiguration, 0, len(r.Config.PrivateEgress))
	for _, entry := range r.Config.PrivateEgress {
		block := networkingv1ac.IPBlock().WithCIDR(entry.CIDR)
		peer := networkingv1ac.NetworkPolicyPeer().WithIPBlock(block)
		port := networkingv1ac.NetworkPolicyPort().
			WithProtocol(corev1.ProtocolTCP).
			WithPort(intstr.FromInt32(entry.Port))
		rules = append(rules, networkingv1ac.NetworkPolicyEgressRule().WithTo(peer).WithPorts(port))
	}
	privateEgress := networkingv1ac.NetworkPolicySpec().
		WithPolicyTypes(networkingv1.PolicyTypeEgress).
		WithEgress(rules...)
	privatePolicy := isolation.NamespacePolicy(policyPrivateEgress, namespace, labels, privateEgress)
	return append(policies, privatePolicy)
}

func (r *Reconciler) ensureBuildNetworkPolicies(ctx context.Context) error {
	exclusions, err := isolation.DiscoverEgressExclusions(ctx, r.Client)
	if err != nil {
		return err
	}
	policies := r.buildNetworkPolicies(exclusions)
	return isolation.ApplyPolicies(ctx, r.Client, policies)
}

func buildForPod(_ context.Context, obj client.Object) []reconcile.Request {
	labels := obj.GetLabels()
	if labels[managed.LabelComponent] != componentBuild {
		return nil
	}
	jobName, ok := labels[labelJobName]
	if !ok || jobName == "" {
		return nil
	}
	key := types.NamespacedName{Namespace: obj.GetNamespace(), Name: jobName}
	return []reconcile.Request{{NamespacedName: key}}
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	podHandler := handler.EnqueueRequestsFromMapFunc(buildForPod)
	return ctrl.NewControllerManagedBy(mgr).
		For(&locov1alpha1.Build{}).
		Owns(&batchv1.Job{}).
		Watches(&corev1.Pod{}, podHandler).
		Named("build").
		Complete(r)
}

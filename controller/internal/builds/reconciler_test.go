package builds

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/team-loco/loco/controller/internal/builds/buildstest"
	"github.com/team-loco/loco/controller/internal/isolation"
	"github.com/team-loco/loco/controller/internal/managed"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testBuildNamespace  = "builds-envtest"
	testBuildWorkspace  = "ws-build"
	testBuildOrg        = "org-build"
	testPushSecretName  = "registry-builder"
	testBuildRepository = "registry.example.com/loco/ws-1/res-1"
	testImageDigest     = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testCacheDigest     = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

func testBuild(name string) *locov1alpha1.Build {
	return &locov1alpha1.Build{
		Name: name, Namespace: testBuildNamespace,
		Spec: locov1alpha1.BuildSpec{
			Platform:        "linux/amd64",
			BuildID:         name,
			OrganizationID:  testBuildOrg,
			WorkspaceID:     testBuildWorkspace,
			ResourceID:      "res-1",
			SourceURL:       "https://bucket.example.com/sources/" + name + ".tar.gz?X-Amz-Signature=abc",
			DockerfilePath:  "deploy/Dockerfile.prod",
			Context:         ".",
			ImageRepository: testBuildRepository,
			CacheRef:        testBuildRepository + "@" + testCacheDigest,
		},
	}
}

func chartDefaults() Config {
	raw, err := buildstest.ChartConfigJSON(nil)
	Expect(err).NotTo(HaveOccurred())
	cfg, err := ParseConfig(raw)
	Expect(err).NotTo(HaveOccurred())
	return cfg
}

func testReconciler() *Reconciler {
	cfg := chartDefaults()
	cfg.Namespace = testBuildNamespace
	cfg.PushSecretName = testPushSecretName
	cfg.PrivateEgress = []PrivateEgress{{CIDR: "10.1.2.3/32", Port: 5000}, {CIDR: egressCIDRv6, Port: 9000}}
	cfg.RuntimeClassName = "gvisor"
	cfg.NodeSelector = map[string]string{"loco.io/pool": "builds"}
	return &Reconciler{
		Client:         k8sClient,
		Scheme:         k8sClient.Scheme(),
		APIReader:      k8sClient,
		Config:         cfg,
		LocoNamespace:  testNamespace,
		PullSecretName: testPullSecretName,
	}
}

func dockerConfigSecret(name string, payload string) *corev1.Secret {
	return &corev1.Secret{
		Name: name, Namespace: testNamespace,
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(payload)},
	}
}

func reconcileBuild(r *Reconciler, build *locov1alpha1.Build) reconcile.Result {
	key := client.ObjectKeyFromObject(build)
	result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient.Get(ctx, key, build)).To(Succeed())
	return result
}

func observeBuildJob(r *Reconciler, build *locov1alpha1.Build, job *batchv1.Job) reconcile.Result {
	result, err := r.observeJob(ctx, build, job)
	Expect(err).NotTo(HaveOccurred())
	return result
}

type stalePodClient struct {
	client.Client
	pods []corev1.Pod
}

func (c stalePodClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	podList, ok := list.(*corev1.PodList)
	if !ok {
		return c.Client.List(ctx, list, opts...)
	}
	podList.Items = slices.Clone(c.pods)
	return nil
}

func buildJobFor(build *locov1alpha1.Build) *batchv1.Job {
	job := &batchv1.Job{}
	key := client.ObjectKeyFromObject(build)
	Expect(k8sClient.Get(ctx, key, job)).To(Succeed())
	return job
}

func findContainer(containers []corev1.Container, name string) corev1.Container {
	for _, c := range containers {
		if c.Name == name {
			return c
		}
	}
	Fail("no container " + name)
	return corev1.Container{}
}

func mountNames(c corev1.Container) []string {
	names := make([]string, 0, len(c.VolumeMounts))
	for _, m := range c.VolumeMounts {
		names = append(names, m.Name)
	}
	return names
}

func createBuildPod(job *batchv1.Job, status corev1.PodStatus) *corev1.Pod {
	labels := map[string]string{
		labelJobControllerUID:     string(job.UID),
		labelJobName:              job.Name,
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		managed.LabelComponent:    componentBuild,
	}
	pod := &corev1.Pod{
		GenerateName: job.Name + "-",
		Namespace:    job.Namespace,
		Labels:       labels,
		Spec:         *job.Spec.Template.Spec.DeepCopy(),
	}
	pod.Spec.RuntimeClassName = nil
	Expect(k8sClient.Create(ctx, pod)).To(Succeed())
	pod.Status = status
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	return pod
}

func terminated(name string, exitCode int32, message string) corev1.ContainerStatus {
	return corev1.ContainerStatus{
		Name: name,
		State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{ExitCode: exitCode, Message: message},
		},
	}
}

func runningPushStatus() corev1.PodStatus {
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	return corev1.PodStatus{
		Phase:             corev1.PodRunning,
		ContainerStatuses: []corev1.ContainerStatus{{Name: buildContainerPush, State: running}},
	}
}

func waiting(name, reason string) corev1.ContainerStatus {
	return corev1.ContainerStatus{
		Name:  name,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: "details"}},
	}
}

func withCondition(job *batchv1.Job, conditionType batchv1.JobConditionType, reason string) *batchv1.Job {
	observed := job.DeepCopy()
	observed.Status.Conditions = append(observed.Status.Conditions, batchv1.JobCondition{
		Type:   conditionType,
		Status: corev1.ConditionTrue,
		Reason: reason,
	})
	return observed
}

var _ = Describe("Build reconcile", Ordered, func() {
	var pushSecret, pullSecret *corev1.Secret

	BeforeAll(func() {
		namespace := &corev1.Namespace{Name: testBuildNamespace}
		Expect(k8sClient.Create(ctx, namespace)).To(Succeed())
		pushSecret = dockerConfigSecret(testPushSecretName, `{"auths":{"registry.example.com":{"auth":"cHVzaA=="}}}`)
		Expect(k8sClient.Create(ctx, pushSecret)).To(Succeed())
		pullSecret = dockerConfigSecret(testPullSecretName, `{"auths":{"registry.example.com":{"auth":"cHVsbA=="}}}`)
		Expect(k8sClient.Create(ctx, pullSecret)).To(Succeed())
	})

	AfterAll(func() {
		Expect(k8sClient.Delete(ctx, pushSecret)).To(Succeed())
		Expect(k8sClient.Delete(ctx, pullSecret)).To(Succeed())
	})

	It("rejects invalid specs and spec changes", func() {
		build := testBuild("invalid-path")
		build.Spec.DockerfilePath = "../Dockerfile"
		Expect(k8sClient.Create(ctx, build)).NotTo(Succeed())

		build = testBuild("tagged-cache")
		build.Spec.CacheRef = testBuildRepository + ":latest"
		Expect(k8sClient.Create(ctx, build)).NotTo(Succeed())

		build = testBuild("context-outside")
		build.Spec.Context = "../services"
		Expect(k8sClient.Create(ctx, build)).NotTo(Succeed())

		build = testBuild("immutable")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		build.Spec.DockerfilePath = "Dockerfile"
		Expect(k8sClient.Update(ctx, build)).NotTo(Succeed())
		Expect(k8sClient.Delete(ctx, build)).To(Succeed())
	})

	It("creates a locked-down job with secrets only where they are needed", func() {
		r := testReconciler()
		build := testBuild("shape")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())

		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhasePending))

		job := buildJobFor(build)
		Expect(metav1.IsControlledBy(job, build)).To(BeTrue())
		Expect(job.Spec.BackoffLimit).To(HaveValue(BeZero()))
		Expect(job.Spec.ActiveDeadlineSeconds).To(HaveValue(Equal(int64(1800))))
		Expect(job.Spec.TTLSecondsAfterFinished).To(HaveValue(BeNumerically(">=", 120)))
		wantLabels := map[string]string{
			locolabels.LabelOrganizationID: testBuildOrg,
			locolabels.LabelWorkspaceID:    testBuildWorkspace,
			locolabels.LabelResourceID:     "res-1",
			locolabels.LabelBuildID:        "shape",
			locolabels.LabelManagedBy:      locolabels.ControllerManagedBy,
		}
		for key, value := range wantLabels {
			Expect(job.Labels).To(HaveKeyWithValue(key, value))
			Expect(job.Spec.Template.Labels).To(HaveKeyWithValue(key, value))
		}

		spec := job.Spec.Template.Spec
		Expect(spec.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(spec.EnableServiceLinks).To(HaveValue(BeFalse()))
		Expect(spec.RestartPolicy).To(Equal(corev1.RestartPolicyNever))
		Expect(spec.RuntimeClassName).To(HaveValue(Equal("gvisor")))
		Expect(spec.NodeSelector).To(HaveKeyWithValue("loco.io/pool", "builds"))
		Expect(spec.ShareProcessNamespace).To(BeNil())
		Expect(spec.HostNetwork).To(BeFalse())
		Expect(spec.HostPID).To(BeFalse())
		Expect(spec.SecurityContext.FSGroup).To(HaveValue(Equal(buildUser)))

		Expect(spec.InitContainers).To(HaveLen(2))
		Expect(spec.Containers).To(HaveLen(1))
		fetch := findContainer(spec.InitContainers, buildContainerFetch)
		buildkit := findContainer(spec.InitContainers, buildContainerBuild)
		push := findContainer(spec.Containers, buildContainerPush)
		Expect(spec.InitContainers[0].Name).To(Equal(buildContainerFetch))
		Expect(buildkit.Env).To(ContainElement(corev1.EnvVar{Name: "BUILDCTL_CONNECT_RETRIES_MAX", Value: "49"}))

		Expect(mountNames(push)).To(ContainElement(buildVolumePushCreds))
		Expect(mountNames(push)).NotTo(ContainElement(buildVolumePullCreds))
		Expect(mountNames(fetch)).To(ContainElement(buildVolumePullCreds))
		Expect(mountNames(fetch)).NotTo(ContainElement(buildVolumePushCreds))
		Expect(mountNames(buildkit)).NotTo(ContainElement(buildVolumePushCreds))
		Expect(mountNames(buildkit)).NotTo(ContainElement(buildVolumePullCreds))
		for _, c := range []corev1.Container{fetch, buildkit, push} {
			Expect(c.EnvFrom).To(BeEmpty())
			for _, env := range c.Env {
				if env.ValueFrom != nil {
					Expect(env.ValueFrom.SecretKeyRef).To(BeNil(), env.Name)
				}
			}
		}
		for _, m := range buildkit.VolumeMounts {
			if m.Name == buildVolumeWorkspace || m.Name == buildVolumeCache {
				Expect(m.ReadOnly).To(BeTrue(), m.Name)
			}
		}
		for _, m := range push.VolumeMounts {
			Expect(m.ReadOnly).To(BeTrue(), m.Name)
		}

		Expect(fetch.Args).To(ContainElement("--dockerfile=deploy/Dockerfile.prod"))
		Expect(buildkit.Args).To(ContainElements(
			"--local=dockerfile=/workspace/deploy",
			"--opt=filename=Dockerfile.prod",
			"--local=context=/workspace",
		))

		nested := testBuild("nested-context")
		nested.Spec.Context = "services/api"
		Expect(r.fetchContainer(nested).Args).To(ContainElement("--dockerfile=services/api/deploy/Dockerfile.prod"))
		Expect(r.buildkitContainer(nested).Args).To(ContainElements(
			"--local=dockerfile=/workspace/services/api/deploy",
			"--local=context=/workspace/services/api",
		))
		Expect(buildkit.Env).To(ContainElement(corev1.EnvVar{Name: "BUILDKITD_FLAGS", Value: buildkitFlags}))
		Expect(buildkit.SecurityContext.RunAsUser).To(HaveValue(Equal(buildUser)))
		Expect(buildkit.SecurityContext.RunAsNonRoot).To(HaveValue(BeTrue()))
		Expect(buildkit.SecurityContext.AllowPrivilegeEscalation).To(BeNil())
		Expect(buildkit.SecurityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeUnconfined))
		Expect(buildkit.SecurityContext.AppArmorProfile.Type).To(Equal(corev1.AppArmorProfileTypeUnconfined))
		for _, helper := range []corev1.Container{fetch, push} {
			Expect(helper.SecurityContext.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
			Expect(helper.SecurityContext.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()))
			Expect(helper.SecurityContext.Capabilities.Drop).To(ContainElement(corev1.Capability("ALL")))
		}

		Expect(push.Args).To(ContainElements(
			"--image-ref="+testBuildRepository+":build-shape",
			"--cache-ref="+testBuildRepository+":buildcache-shape",
			fmt.Sprintf("--max-image-bytes=%d", int64(1<<30)),
		))
		Expect(fetch.Args).To(ContainElement("--cache-ref=" + testBuildRepository + "@" + testCacheDigest))
		Expect(fetch.Env).To(ContainElement(corev1.EnvVar{Name: "SOURCE_URL", Value: build.Spec.SourceURL}))
		downloadTimeout := r.Config.DownloadTimeout.Duration.String()
		Expect(fetch.Env).To(ContainElement(corev1.EnvVar{Name: "DOWNLOAD_TIMEOUT", Value: downloadTimeout}))

		for _, volume := range spec.Volumes {
			if volume.EmptyDir != nil {
				Expect(volume.EmptyDir.SizeLimit).NotTo(BeNil(), volume.Name)
			}
		}

		copied := &corev1.Secret{}
		pushKey := client.ObjectKey{Namespace: testBuildNamespace, Name: buildPushSecret}
		Expect(k8sClient.Get(ctx, pushKey, copied)).To(Succeed())
		Expect(copied.Data).To(Equal(pushSecret.Data))
		pullKey := client.ObjectKey{Namespace: testBuildNamespace, Name: buildPullSecret}
		Expect(k8sClient.Get(ctx, pullKey, copied)).To(Succeed())
		Expect(copied.Data).To(Equal(pullSecret.Data))

		policies := &networkingv1.NetworkPolicyList{}
		Expect(k8sClient.List(ctx, policies, client.InNamespace(testBuildNamespace))).To(Succeed())
		names := make([]string, 0, len(policies.Items))
		for _, policy := range policies.Items {
			names = append(names, policy.Name)
			Expect(policy.Spec.Ingress).To(BeEmpty(), policy.Name)
		}
		wantPolicies := []string{
			isolation.PolicyDefaultDeny,
			isolation.PolicyDNSEgress,
			isolation.PolicyInternetEgress,
			policyPrivateEgress,
		}
		Expect(names).To(ConsistOf(wantPolicies))
		internet := getPolicy(isolation.PolicyInternetEgress)
		ipv4 := internet.Spec.Egress[0].To[0].IPBlock
		Expect(ipv4.CIDR).To(Equal("0.0.0.0/0"))
		Expect(ipv4.Except).To(ContainElements("10.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"))

		private := getPolicy(policyPrivateEgress)
		Expect(private.Spec.Egress).To(HaveLen(2))
		for i, entry := range r.Config.PrivateEgress {
			rule := private.Spec.Egress[i]
			Expect(rule.To).To(HaveLen(1))
			Expect(rule.To[0].IPBlock.CIDR).To(Equal(entry.CIDR))
			Expect(rule.Ports).To(HaveLen(1))
			Expect(*rule.Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
			Expect(rule.Ports[0].Port.IntValue()).To(BeEquivalentTo(entry.Port))
		}

		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhasePending))
	})

	It("builds without a Dockerfile through a Railpack prepare step that holds no registry credentials", func() {
		r := testReconciler()
		build := testBuild("railpack-shape")
		build.Spec.DockerfilePath = ""
		build.Spec.Context = "services/api"
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)

		spec := buildJobFor(build).Spec.Template.Spec
		names := make([]string, 0, len(spec.InitContainers))
		for _, c := range spec.InitContainers {
			names = append(names, c.Name)
		}
		Expect(names).To(Equal([]string{buildContainerFetch, buildContainerPrepare, buildContainerBuild}))
		fetch := findContainer(spec.InitContainers, buildContainerFetch)
		prepare := findContainer(spec.InitContainers, buildContainerPrepare)
		buildkit := findContainer(spec.InitContainers, buildContainerBuild)
		Expect(fetch.Args).NotTo(ContainElement(HavePrefix("--dockerfile")))

		railpack := r.Config.RailpackImage.Reference()
		Expect(railpack).To(ContainSubstring("@sha256:"))
		Expect(prepare.Image).To(Equal(railpack))
		Expect(append(prepare.Command, prepare.Args...)).To(Equal([]string{
			"/railpack", "prepare", "/workspace/services/api",
			"--plan-out=/plan/railpack-plan.json", "--info-out=/plan/railpack-info.json",
		}))
		Expect(prepare.Env).To(ConsistOf(corev1.EnvVar{Name: "HOME", Value: "/tmp"}))
		Expect(prepare.VolumeMounts).To(ConsistOf(
			corev1.VolumeMount{Name: buildVolumeWorkspace, MountPath: "/workspace", ReadOnly: true},
			corev1.VolumeMount{Name: buildVolumePlan, MountPath: "/plan"},
			corev1.VolumeMount{Name: buildVolumeHome, MountPath: "/tmp"},
		))
		Expect(prepare.SecurityContext.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()))
		Expect(prepare.SecurityContext.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
		Expect(prepare.SecurityContext.RunAsUser).To(HaveValue(Equal(buildUser)))
		Expect(prepare.TerminationMessagePolicy).To(Equal(corev1.TerminationMessageFallbackToLogsOnError))

		Expect(buildkit.Args).To(ContainElements(
			"--frontend=gateway.v0",
			"--opt=source="+railpack,
			"--local=context=/workspace/services/api",
			"--local=dockerfile=/plan",
			"--opt=build-arg:cache-key=res-1",
			"--opt=platform=linux/amd64",
			"--output=type=oci,tar=false,dest=/out/image",
			"--export-cache=type=local,mode=max,dest=/out/cache",
			"--import-cache=type=local,src=/cache",
		))
		Expect(buildkit.Args).NotTo(ContainElement(HavePrefix("--opt=filename=")))
		Expect(buildkit.VolumeMounts).To(ContainElement(
			corev1.VolumeMount{Name: buildVolumePlan, MountPath: "/plan", ReadOnly: true},
		))
		for _, volume := range spec.Volumes {
			if volume.EmptyDir != nil {
				Expect(volume.EmptyDir.SizeLimit).NotTo(BeNil(), volume.Name)
			}
		}
	})

	It("fails a Railpack build with the prepare step's own message", func() {
		r := testReconciler()
		railpackMessage := "✖ Railpack could not determine how to build the app."
		for exitCode, name := range map[int32]string{1: "prepare-failure", 75: "prepare-transient"} {
			build := testBuild(name)
			build.Spec.DockerfilePath = ""
			Expect(k8sClient.Create(ctx, build)).To(Succeed())
			reconcileBuild(r, build)
			job := buildJobFor(build)
			createBuildPod(job, corev1.PodStatus{
				Phase: corev1.PodFailed,
				InitContainerStatuses: []corev1.ContainerStatus{
					terminated(buildContainerFetch, 0, ""),
					terminated(buildContainerPrepare, exitCode, railpackMessage),
				},
			})
			observeBuildJob(r, build, withCondition(job, batchv1.JobFailed, "BackoffLimitExceeded"))
			Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseFailed))
			Expect(build.Status.Stage).To(Equal(locov1alpha1.BuildStagePrepare))
			Expect(build.Status.Message).To(Equal(
				fmt.Sprintf("prepare step failed with exit code %d: %s", exitCode, railpackMessage)))
		}
	})

	It("reports Prepare between Fetch and Build and cancels a build whose job is deleted during it", func() {
		r := testReconciler()
		build := testBuild("prepare-canceled")
		build.Spec.DockerfilePath = ""
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)
		running := corev1.ContainerStatus{
			Name:  buildContainerPrepare,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
		}
		createBuildPod(job, corev1.PodStatus{
			Phase:                 corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{terminated(buildContainerFetch, 0, ""), running},
		})
		reconcileBuild(r, build)
		Expect(build.Status.Stage).To(Equal(locov1alpha1.BuildStagePrepare))

		background := client.PropagationPolicy(metav1.DeletePropagationBackground)
		Expect(k8sClient.Delete(ctx, job, background)).To(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(job), &batchv1.Job{}))
		}).Should(BeTrue())
		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseCanceled))
		Expect(build.Status.Message).To(Equal(buildMessageJobDeleted))
		Expect(build.Status.Stage).To(Equal(locov1alpha1.BuildStagePrepare))
	})

	It("revokes private egress entries that are removed from the configuration", func() {
		r := testReconciler()
		Expect(r.ensureBuildNetworkPolicies(ctx)).To(Succeed())
		Expect(getPolicy(policyPrivateEgress).Spec.Egress).To(HaveLen(2))

		r.Config.PrivateEgress = r.Config.PrivateEgress[:1]
		Expect(r.ensureBuildNetworkPolicies(ctx)).To(Succeed())
		Expect(getPolicy(policyPrivateEgress).Spec.Egress).To(HaveLen(1))

		r.Config.PrivateEgress = nil
		Expect(r.ensureBuildNetworkPolicies(ctx)).To(Succeed())
		Expect(getPolicy(policyPrivateEgress).Spec.Egress).To(BeEmpty())
	})

	It("moves through Running to Succeeded with the pushed digests", func() {
		r := testReconciler()
		build := testBuild("success")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)

		startTime := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
		running := corev1.PodStatus{
			Phase:     corev1.PodPending,
			StartTime: &startTime,
			InitContainerStatuses: []corev1.ContainerStatus{
				terminated(buildContainerFetch, 0, ""),
				{Name: buildContainerBuild, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			},
		}
		pod := createBuildPod(job, running)
		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseRunning))
		Expect(build.Status.StartedAt).NotTo(BeNil())
		Expect(build.Status.StartedAt.Time).To(BeTemporally("~", startTime.Time, time.Second))

		result := fmt.Sprintf(`{"imageDigest":%q,"cacheDigest":%q}`, testImageDigest, testCacheDigest)
		pod.Status.Phase = corev1.PodSucceeded
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{terminated(buildContainerPush, 0, result)}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())

		original := build.DeepCopy()
		complete := withCondition(job, batchv1.JobComplete, "")
		observeBuildJob(r, build, complete)
		Expect(r.patchBuildStatus(ctx, build, original)).To(Succeed())
		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseSucceeded))
		Expect(build.Status.Stage).To(Equal(locov1alpha1.BuildStagePush))
		Expect(build.Status.ImageDigest).To(Equal(testImageDigest))
		Expect(build.Status.CacheDigest).To(Equal(testCacheDigest))
		Expect(build.Status.FinishedAt).NotTo(BeNil())

		Expect(k8sClient.Delete(ctx, job)).To(Succeed())
		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseSucceeded))
	})

	DescribeTable(
		"records the folders the image declares with VOLUME",
		func(name, volumes string, want *locov1alpha1.ImageVolumes) {
			r := testReconciler()
			build := testBuild(name)
			Expect(k8sClient.Create(ctx, build)).To(Succeed())
			reconcileBuild(r, build)
			job := buildJobFor(build)
			createBuildPod(job, corev1.PodStatus{
				Phase: corev1.PodSucceeded,
				ContainerStatuses: []corev1.ContainerStatus{
					terminated(buildContainerPush, 0, fmt.Sprintf(`{"imageDigest":%q%s}`, testImageDigest, volumes)),
				},
			})

			original := build.DeepCopy()
			observeBuildJob(r, build, withCondition(job, batchv1.JobComplete, ""))
			Expect(r.patchBuildStatus(ctx, build, original)).To(Succeed())
			reconcileBuild(r, build)
			Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseSucceeded))
			Expect(build.Status.ImageVolumes).To(Equal(want))
		},
		Entry(
			"declared",
			"volumes-declared",
			`,"volumes":["/data"]`,
			&locov1alpha1.ImageVolumes{Paths: []string{"/data"}},
		),
		Entry("none declared", "volumes-none", `,"volumes":[]`, &locov1alpha1.ImageVolumes{}),
		Entry("too long to report", "volumes-long", `,"volumes":null`, nil),
		Entry("an older builder", "volumes-unreported", "", nil),
		Entry("a path Postgres cannot store", "volumes-nul", `,"volumes":["/a\u0000"]`, nil),
	)

	DescribeTable("records the start command of a Railpack build",
		func(name, dockerfile, cmd string, want *string) {
			r := testReconciler()
			build := testBuild(name)
			build.Spec.DockerfilePath = dockerfile
			Expect(k8sClient.Create(ctx, build)).To(Succeed())
			reconcileBuild(r, build)
			job := buildJobFor(build)
			result := fmt.Sprintf(`{"imageDigest":%q%s}`, testImageDigest, cmd)
			createBuildPod(job, corev1.PodStatus{
				Phase:             corev1.PodSucceeded,
				ContainerStatuses: []corev1.ContainerStatus{terminated(buildContainerPush, 0, result)},
			})

			original := build.DeepCopy()
			observeBuildJob(r, build, withCondition(job, batchv1.JobComplete, ""))
			Expect(r.patchBuildStatus(ctx, build, original)).To(Succeed())
			reconcileBuild(r, build)
			Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseSucceeded))
			Expect(build.Status.StartCommand).To(Equal(want))
		},
		Entry("detected", "start-detected", "", `,"cmd":["npm start"]`, new("npm start")),
		Entry("none detected", "start-none", "", `,"cmd":["/bin/bash"]`, new("")),
		Entry("not reported", "start-unreported", "", "", nil),
		Entry("with a NUL byte", "start-nul", "", `,"cmd":["npm\u0000start"]`, nil),
		Entry("of a Dockerfile build", "start-dockerfile", "Dockerfile", `,"cmd":["serve"]`, nil),
	)

	It("reads the finished pod from the API server when the cache is behind", func() {
		r := testReconciler()
		build := testBuild("stale-pod-cache")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)

		pod := createBuildPod(job, runningPushStatus())
		r.Client = stalePodClient{Client: k8sClient, pods: []corev1.Pod{*pod.DeepCopy()}}
		pushed := fmt.Sprintf(`{"imageDigest":%q}`, testImageDigest)
		pod.Status.Phase = corev1.PodSucceeded
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{terminated(buildContainerPush, 0, pushed)}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())

		complete := withCondition(job, batchv1.JobComplete, "")
		observeBuildJob(r, build, complete)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseSucceeded))
		Expect(build.Status.Stage).To(Equal(locov1alpha1.BuildStagePush))
		Expect(build.Status.ImageDigest).To(Equal(testImageDigest))
	})

	It("waits for the push result when the job completes first", func() {
		r := testReconciler()
		build := testBuild("push-result-pending")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)
		createBuildPod(job, runningPushStatus())

		complete := withCondition(job, batchv1.JobComplete, "")
		result := observeBuildJob(r, build, complete)
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(build.Finished()).To(BeFalse())
	})

	It("fails when the push result cannot be trusted", func() {
		r := testReconciler()
		build := testBuild("bad-result")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)
		status := corev1.PodStatus{
			Phase:             corev1.PodSucceeded,
			ContainerStatuses: []corev1.ContainerStatus{terminated(buildContainerPush, 0, `{"imageDigest":"latest"}`)},
		}
		createBuildPod(job, status)

		complete := withCondition(job, batchv1.JobComplete, "")
		observeBuildJob(r, build, complete)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseFailed))
		Expect(build.Status.Message).To(ContainSubstring("invalid image digest"))
		Expect(build.Status.ImageDigest).To(BeEmpty())
	})

	It("reports the failing step and the deadline", func() {
		r := testReconciler()
		build := testBuild("step-failure")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)
		status := corev1.PodStatus{
			Phase: corev1.PodFailed,
			InitContainerStatuses: []corev1.ContainerStatus{
				terminated(buildContainerFetch, 0, ""),
				terminated(buildContainerBuild, 1, "ERROR: process \"/bin/sh -c make\" did not complete successfully"),
			},
		}
		createBuildPod(job, status)

		failed := withCondition(job, batchv1.JobFailed, "BackoffLimitExceeded")
		observeBuildJob(r, build, failed)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseFailed))
		Expect(build.Status.Stage).To(Equal(locov1alpha1.BuildStageBuild))
		Expect(build.Status.Message).To(HavePrefix("build step failed with exit code 1: ERROR"))

		deadline := testBuild("deadline")
		Expect(k8sClient.Create(ctx, deadline)).To(Succeed())
		reconcileBuild(r, deadline)
		deadlineJob := buildJobFor(deadline)
		timedOut := withCondition(deadlineJob, batchv1.JobFailed, jobReasonDeadline)
		observeBuildJob(r, deadline, timedOut)
		Expect(deadline.Status.Phase).To(Equal(locov1alpha1.BuildPhaseFailed))
		Expect(deadline.Status.Message).To(Equal("build did not finish within 30m0s"))

		createBuildPod(deadlineJob, corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				terminated(buildContainerFetch, 0, ""),
				waiting(buildContainerBuild, "CreateContainerConfigError"),
			},
		})
		observeBuildJob(r, deadline, timedOut)
		Expect(deadline.Status.Message).To(Equal("build did not finish within 30m0s: " +
			"build step could not start: CreateContainerConfigError: details"))
	})

	It("keeps the job while kubelet retries container configuration", func() {
		r := testReconciler()
		build := testBuild("config-cache")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)
		createBuildPod(job, corev1.PodStatus{
			Phase:                 corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{waiting(buildContainerBuild, "CreateContainerConfigError")},
		})
		reconcileBuild(r, build)
		Expect(build.Finished()).To(BeFalse())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(job), job)).To(Succeed())
		Expect(job.DeletionTimestamp).To(BeNil())
	})

	It("fails promptly and removes the job when a step cannot start", func() {
		r := testReconciler()
		build := testBuild("stuck")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)
		status := corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				terminated(buildContainerFetch, 0, ""),
				waiting(buildContainerBuild, "ImagePullBackOff"),
			},
		}
		createBuildPod(job, status)

		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseFailed))
		Expect(
			build.Status.Message,
		).To(Equal("build step could not start: ImagePullBackOff: details"))
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(job), &batchv1.Job{})
		if err == nil {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(job), job)).To(Succeed())
			Expect(job.DeletionTimestamp).NotTo(BeNil())
		} else {
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		}
	})

	It("reports each stage with a stable container start time", func() {
		r := testReconciler()
		build := testBuild("stages")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		Expect(build.Status.Stage).To(BeEmpty())
		Expect(build.Status.StageSince).To(BeNil())
		job := buildJobFor(build)
		pod := createBuildPod(job, corev1.PodStatus{})
		start := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
		for _, step := range []struct {
			name  string
			stage locov1alpha1.BuildStage
		}{
			{buildContainerFetch, locov1alpha1.BuildStageFetch},
			{buildContainerBuild, locov1alpha1.BuildStageBuild},
			{buildContainerPush, locov1alpha1.BuildStagePush},
		} {
			status := corev1.ContainerStatus{
				Name:  step.name,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
			}
			pod.Status.InitContainerStatuses = nil
			pod.Status.ContainerStatuses = nil
			if step.name == buildContainerPush {
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{status}
			} else {
				pod.Status.InitContainerStatuses = []corev1.ContainerStatus{status}
			}
			if step.name != buildContainerFetch {
				pod.Status.InitContainerStatuses = append(
					[]corev1.ContainerStatus{terminated(buildContainerFetch, 0, "")},
					pod.Status.InitContainerStatuses...)
			}
			if step.name == buildContainerPush {
				pod.Status.InitContainerStatuses = append(
					pod.Status.InitContainerStatuses,
					terminated(buildContainerBuild, 0, ""),
				)
			}
			Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
			reconcileBuild(r, build)
			Expect(build.Status.Stage).To(Equal(step.stage))
			Expect(build.Status.StageSince).To(BeNil())
			status.State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: start}}
			if step.name == buildContainerPush {
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{status}
			} else {
				pod.Status.InitContainerStatuses = []corev1.ContainerStatus{status}
			}
			Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
			reconcileBuild(r, build)
			Expect(build.Status.StageSince).To(Equal(&start))
			status.State.Running.StartedAt = metav1.NewTime(start.Add(time.Second))
			if step.name == buildContainerPush {
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{status}
			} else {
				pod.Status.InitContainerStatuses = []corev1.ContainerStatus{status}
			}
			Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
			reconcileBuild(r, build)
			Expect(build.Status.StageSince).To(Equal(&start))
			if step.name != buildContainerPush {
				pod.Status.InitContainerStatuses = []corev1.ContainerStatus{terminated(buildContainerFetch, 0, "")}
				next := locov1alpha1.BuildStageBuild
				if step.name == buildContainerBuild {
					pod.Status.InitContainerStatuses = append(
						pod.Status.InitContainerStatuses,
						terminated(buildContainerBuild, 0, ""),
					)
					next = locov1alpha1.BuildStagePush
				}
				Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
				reconcileBuild(r, build)
				Expect(build.Status.Stage).To(Equal(next))
				Expect(build.Status.StageSince).To(BeNil())
			}
		}
	})

	It("retains the failed container's stage and start time", func() {
		r := testReconciler()
		start := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
		for _, step := range []struct {
			name  string
			stage locov1alpha1.BuildStage
		}{
			{buildContainerFetch, locov1alpha1.BuildStageFetch},
			{buildContainerBuild, locov1alpha1.BuildStageBuild},
			{buildContainerPush, locov1alpha1.BuildStagePush},
		} {
			build := testBuild("failed-stage-" + step.name)
			Expect(k8sClient.Create(ctx, build)).To(Succeed())
			reconcileBuild(r, build)
			job := buildJobFor(build)
			failed := terminated(step.name, 1, "step error")
			failed.State.Terminated.StartedAt = start
			status := corev1.PodStatus{Phase: corev1.PodFailed}
			if step.name == buildContainerPush {
				status.ContainerStatuses = []corev1.ContainerStatus{failed}
			} else {
				status.InitContainerStatuses = []corev1.ContainerStatus{failed}
			}
			createBuildPod(job, status)
			observeBuildJob(r, build, withCondition(job, batchv1.JobFailed, "BackoffLimitExceeded"))
			Expect(build.Status.Stage).To(Equal(step.stage))
			Expect(build.Status.StageSince).To(Equal(&start))
			Expect(
				build.Status.Message,
			).To(Equal(step.name + " step failed with exit code 1: step error"))
		}
	})

	It("marks a build canceled when its job is deleted while it runs", func() {
		r := testReconciler()
		build := testBuild("deleted-job")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		job := buildJobFor(build)
		background := client.PropagationPolicy(metav1.DeletePropagationBackground)
		Expect(k8sClient.Delete(ctx, job, background)).To(Succeed())
		Eventually(func() bool {
			err := k8sClient.Get(ctx, client.ObjectKeyFromObject(job), &batchv1.Job{})
			return apierrors.IsNotFound(err)
		}).Should(BeTrue())

		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseCanceled))
	})

	It("mounts the agent's build registry Secret in fetch and push in token mode", func() {
		r := testReconciler()
		r.RegistryTokenMode = true
		r.Config.PushSecretName = ""
		r.PullSecretName = ""
		build := testBuild("token-mode")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhasePending))

		spec := buildJobFor(build).Spec.Template.Spec
		var secretNames []string
		for _, volume := range spec.Volumes {
			if volume.Secret != nil {
				secretNames = append(secretNames, volume.Secret.SecretName)
			}
		}
		Expect(secretNames).NotTo(BeEmpty())
		registrySecret := locov1alpha1.BuildRegistrySecretName(build.Spec.BuildID)
		for _, name := range secretNames {
			Expect(name).To(Equal(registrySecret))
		}
		fetch := findContainer(spec.InitContainers, buildContainerFetch)
		buildkit := findContainer(spec.InitContainers, buildContainerBuild)
		push := findContainer(spec.Containers, buildContainerPush)
		Expect(mountNames(fetch)).To(ContainElement(buildVolumePullCreds))
		Expect(fetch.Env).To(ContainElement(corev1.EnvVar{Name: "DOCKER_CONFIG", Value: buildPullCredsDir}))
		Expect(mountNames(push)).To(ContainElement(buildVolumePushCreds))
		Expect(push.Env).To(ContainElement(corev1.EnvVar{Name: "DOCKER_CONFIG", Value: buildPushCredsDir}))
		Expect(mountNames(buildkit)).NotTo(ContainElement(buildVolumePushCreds))
		Expect(mountNames(buildkit)).NotTo(ContainElement(buildVolumePullCreds))
	})

	It("starts BuildKit with the configured buildkitd.toml", func() {
		r := testReconciler()
		r.Config.BuildkitdConfig = "[registry.\"docker.io\"]\n  mirrors = [\"mirror.example.com\"]\n"
		build := testBuild("buildkitd-config")
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)

		template := buildJobFor(build).Spec.Template
		buildkit := findContainer(template.Spec.InitContainers, buildContainerBuild)
		var flags string
		for _, env := range buildkit.Env {
			if env.Name == "BUILDKITD_FLAGS" {
				flags = env.Value
			}
		}
		_, configPath, found := strings.Cut(flags, "--config=")
		Expect(found).To(BeTrue(), flags)
		var mount corev1.VolumeMount
		for _, m := range buildkit.VolumeMounts {
			if strings.HasPrefix(configPath, m.MountPath+"/") {
				mount = m
			}
		}
		Expect(mount.Name).NotTo(BeEmpty(), "no mount holds %s", configPath)
		var file *corev1.DownwardAPIVolumeFile
		for _, volume := range template.Spec.Volumes {
			if volume.Name == mount.Name && volume.DownwardAPI != nil {
				for _, item := range volume.DownwardAPI.Items {
					if path.Join(mount.MountPath, item.Path) == configPath {
						file = &item
					}
				}
			}
		}
		Expect(file).NotTo(BeNil(), "no file at %s", configPath)
		key := strings.TrimSuffix(strings.TrimPrefix(file.FieldRef.FieldPath, "metadata.annotations['"), "']")
		Expect(template.Annotations).To(HaveKeyWithValue(key, r.Config.BuildkitdConfig))
	})

	It("leaves a foreign job alone", func() {
		r := testReconciler()
		build := testBuild("foreign")
		foreign := &batchv1.Job{
			Name: build.Name, Namespace: testBuildNamespace,
			Spec: batchv1.JobSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						RestartPolicy: corev1.RestartPolicyNever,
						Containers:    []corev1.Container{{Name: "x", Image: "busybox"}},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(r, build)
		Expect(build.Status.Phase).To(Equal(locov1alpha1.BuildPhaseFailed))
		Expect(strings.Contains(build.Status.Message, "does not belong")).To(BeTrue())
	})

	It("records each reconcile as a span carrying the build, linked to the request that created it", func() {
		recorder := tracetest.NewSpanRecorder()
		previous := otel.GetTracerProvider()
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
		DeferCleanup(func() { otel.SetTracerProvider(previous) })

		build := testBuild("traced")
		build.Annotations = map[string]string{
			locov1alpha1.KeyTraceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		}
		Expect(k8sClient.Create(ctx, build)).To(Succeed())
		reconcileBuild(testReconciler(), build)

		Expect(recorder.Ended()).To(ContainElement(Satisfy(func(span sdktrace.ReadOnlySpan) bool {
			links := span.Links()
			return span.Name() == reconcileSpan &&
				!span.Parent().IsValid() &&
				slices.Contains(span.Attributes(), attribute.String(buildIDAttr, "traced")) &&
				len(links) == 1 &&
				links[0].SpanContext.TraceID().String() == "4bf92f3577b34da6a3ce929d0e0e4736" &&
				links[0].SpanContext.SpanID().String() == "00f067aa0ba902b7"
		})))
	})
})

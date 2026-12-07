package builds

import (
	"fmt"
	"maps"
	"path"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/team-loco/loco/controller/internal/managed"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	componentBuild        = "build"
	buildContainerFetch   = "fetch"
	buildContainerPrepare = "prepare"
	buildContainerBuild   = "build"
	buildContainerPush    = "push"
	buildVolumeWorkspace  = "workspace"
	buildVolumeCache      = "cache"
	buildVolumeOut        = "out"
	buildVolumeBuildkit   = "buildkit"
	buildVolumePushCreds  = "push-credentials"
	buildVolumePullCreds  = "pull-credentials"
	buildVolumeBuildkitd  = "buildkitd-config"
	buildVolumePlan       = "plan"
	buildVolumeHome       = "home"
	buildPushSecret       = "registry-push"
	buildPullSecret       = "registry-pull"
	buildWorkspaceDir     = "/workspace"
	buildCacheDir         = "/cache"
	buildOutDir           = "/out"
	buildImageDir         = "/out/image"
	buildCacheOutDir      = "/out/cache"
	buildkitStateDir      = "/home/user/.local/share/buildkit"
	buildPlanDir          = "/plan"
	// Railpack installs mise under /tmp/railpack, so the writable home doubles as /tmp.
	buildHomeDir          = "/tmp"
	railpackBinary        = "/railpack"
	railpackPlanFile      = "railpack-plan.json"
	railpackInfoFile      = "railpack-info.json"
	buildPushCredsDir     = "/credentials/push"
	buildPullCredsDir     = "/credentials/pull"
	buildDockerConfigFile = "config.json"
	buildUser             = int64(1000)
	buildkitFlags         = "--oci-worker-no-process-sandbox"
	buildTerminationLog   = "/dev/termination-log"
	buildkitdConfigDir    = "/etc/buildkit"
	buildkitdConfigFile   = "buildkitd.toml"
	annotationBuildkitd   = "loco.io/buildkitd-config"

	// The daemonless launcher sleeps for a total of 29.5s over 50 retries.
	// The Job deadline also bounds probe execution and the rest of the build.
	buildkitConnectRetries = "49"

	builderEnvSourceURL       = "SOURCE_URL"
	builderEnvDownloadTimeout = "DOWNLOAD_TIMEOUT"
	builderEnvNodeIP          = "NODE_IP"
)

// buildPlanSize bounds the Railpack plan volume, which holds two small JSON files.
var buildPlanSize = resource.MustParse("16Mi")

func railpackBuild(build *locov1alpha1.Build) bool {
	return build.Spec.DockerfilePath == ""
}

func buildLabels(build *locov1alpha1.Build) map[string]string {
	return map[string]string{
		locolabels.LabelManagedBy:      locolabels.ControllerManagedBy,
		managed.LabelComponent:         componentBuild,
		locolabels.LabelOrganizationID: build.Spec.OrganizationID,
		locolabels.LabelWorkspaceID:    build.Spec.WorkspaceID,
		locolabels.LabelResourceID:     build.Spec.ResourceID,
		locolabels.LabelBuildID:        build.Spec.BuildID,
	}
}

func buildImageRef(build *locov1alpha1.Build) string {
	return build.Spec.ImageRepository + ":" + locov1alpha1.BuildImageTagPrefix + build.Spec.BuildID
}

func buildCacheRef(build *locov1alpha1.Build) string {
	return build.Spec.ImageRepository + ":" + locov1alpha1.BuildCacheTagPrefix + build.Spec.BuildID
}

func emptyDirVolume(name string, size resource.Quantity) corev1.Volume {
	limit := size
	return corev1.Volume{
		Name:     name,
		EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &limit},
	}
}

func dockerConfigVolume(name, secretName string) corev1.Volume {
	items := []corev1.KeyToPath{{Key: corev1.DockerConfigJsonKey, Path: buildDockerConfigFile}}
	return corev1.Volume{
		Name: name,
		Secret: &corev1.SecretVolumeSource{
			SecretName:  secretName,
			Items:       items,
			DefaultMode: new(int32(0o440)),
		},
	}
}

func (r *Reconciler) mountsPullCredentials() bool {
	return r.RegistryTokenMode || r.PullSecretName != ""
}

func (r *Reconciler) pushSecretName(build *locov1alpha1.Build) string {
	if r.RegistryTokenMode {
		return locov1alpha1.BuildRegistrySecretName(build.Spec.BuildID)
	}
	return buildPushSecret
}

func (r *Reconciler) pullSecretName(build *locov1alpha1.Build) string {
	if r.RegistryTokenMode {
		return locov1alpha1.BuildRegistrySecretName(build.Spec.BuildID)
	}
	return buildPullSecret
}

func helperSecurityContext() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: new(false),
		ReadOnlyRootFilesystem:   new(true),
		RunAsNonRoot:             new(true),
		RunAsUser:                new(buildUser),
		RunAsGroup:               new(buildUser),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

func buildkitSecurityContext(cfg *Config) *corev1.SecurityContext {
	seccomp := &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined}
	if cfg.SeccompLocalhostProfile != "" {
		seccomp = &corev1.SeccompProfile{
			Type:             corev1.SeccompProfileTypeLocalhost,
			LocalhostProfile: new(cfg.SeccompLocalhostProfile),
		}
	}
	return &corev1.SecurityContext{
		RunAsNonRoot:    new(true),
		RunAsUser:       new(buildUser),
		RunAsGroup:      new(buildUser),
		SeccompProfile:  seccomp,
		AppArmorProfile: &corev1.AppArmorProfile{Type: corev1.AppArmorProfileTypeUnconfined},
	}
}

func byteFlag(name string, value int64) string {
	return "--" + name + "=" + strconv.FormatInt(value, 10)
}

func (r *Reconciler) fetchContainer(build *locov1alpha1.Build) corev1.Container {
	cfg := &r.Config
	args := []string{
		"fetch",
		"--workspace=" + buildWorkspaceDir,
		byteFlag("max-source-bytes", cfg.MaxSourceSize.Value()),
		byteFlag("max-context-bytes", cfg.MaxContextSize.Value()),
		"--max-entries=" + strconv.Itoa(cfg.MaxContextFiles),
	}
	if !railpackBuild(build) {
		args = append(args, "--dockerfile="+path.Join(build.Spec.Context, build.Spec.DockerfilePath))
	}
	mounts := []corev1.VolumeMount{
		{Name: buildVolumeWorkspace, MountPath: buildWorkspaceDir},
		{Name: buildVolumeCache, MountPath: buildCacheDir},
	}
	env := []corev1.EnvVar{
		{Name: builderEnvSourceURL, Value: build.Spec.SourceURL},
		{Name: builderEnvDownloadTimeout, Value: cfg.DownloadTimeout.Duration.String()},
		{
			Name:      builderEnvNodeIP,
			ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.hostIP"}},
		},
	}
	if build.Spec.CacheRef != "" {
		args = append(args,
			"--cache-dir="+buildCacheDir,
			"--cache-ref="+build.Spec.CacheRef,
			byteFlag("max-cache-bytes", cfg.Storage.Cache.Value()),
		)
	}
	if r.mountsPullCredentials() {
		mounts = append(mounts, corev1.VolumeMount{
			Name:      buildVolumePullCreds,
			MountPath: buildPullCredsDir,
			ReadOnly:  true,
		})
		env = append(env, corev1.EnvVar{Name: "DOCKER_CONFIG", Value: buildPullCredsDir})
	}
	if cfg.InsecureRegistry {
		args = append(args, "--insecure")
	}
	return corev1.Container{
		Name:                     buildContainerFetch,
		Image:                    cfg.BuilderImage.Reference(),
		ImagePullPolicy:          cfg.BuilderImage.PullPolicy,
		Args:                     args,
		Env:                      env,
		VolumeMounts:             mounts,
		Resources:                cfg.Resources.Fetch,
		SecurityContext:          helperSecurityContext(),
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
}

// prepareContainer writes the Railpack build plan of the context. It reads the source and holds
// no registry credentials; it needs the network to download mise.
func (r *Reconciler) prepareContainer(build *locov1alpha1.Build) corev1.Container {
	cfg := &r.Config
	return corev1.Container{
		Name:            buildContainerPrepare,
		Image:           cfg.RailpackImage.Reference(),
		ImagePullPolicy: cfg.RailpackImage.PullPolicy,
		Command:         []string{railpackBinary},
		Args: []string{
			"prepare",
			path.Join(buildWorkspaceDir, build.Spec.Context),
			"--plan-out=" + path.Join(buildPlanDir, railpackPlanFile),
			"--info-out=" + path.Join(buildPlanDir, railpackInfoFile),
		},
		Env: []corev1.EnvVar{{Name: "HOME", Value: buildHomeDir}},
		VolumeMounts: []corev1.VolumeMount{
			{Name: buildVolumeWorkspace, MountPath: buildWorkspaceDir, ReadOnly: true},
			{Name: buildVolumePlan, MountPath: buildPlanDir},
			{Name: buildVolumeHome, MountPath: buildHomeDir},
		},
		Resources:                cfg.Resources.Prepare,
		SecurityContext:          helperSecurityContext(),
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
}

func (r *Reconciler) frontendArgs(build *locov1alpha1.Build, contextDir string) []string {
	if railpackBuild(build) {
		return []string{
			"--frontend=gateway.v0",
			"--opt=source=" + r.Config.RailpackImage.Reference(),
			"--local=context=" + contextDir,
			"--local=dockerfile=" + buildPlanDir,
			"--opt=build-arg:cache-key=" + build.Spec.ResourceID,
		}
	}
	return []string{
		"--frontend=dockerfile.v0",
		"--local=context=" + contextDir,
		"--local=dockerfile=" + path.Join(contextDir, path.Dir(build.Spec.DockerfilePath)),
		"--opt=filename=" + path.Base(build.Spec.DockerfilePath),
	}
}

func (r *Reconciler) buildkitContainer(build *locov1alpha1.Build) corev1.Container {
	cfg := &r.Config
	contextDir := path.Join(buildWorkspaceDir, build.Spec.Context)
	args := append([]string{"build", "--progress=plain"}, r.frontendArgs(build, contextDir)...)
	args = append(args,
		"--opt=platform="+build.Spec.Platform,
		"--output=type=oci,tar=false,dest="+buildImageDir,
		"--export-cache=type=local,mode=max,dest="+buildCacheOutDir,
		"--import-cache=type=local,src="+buildCacheDir,
	)
	flags := buildkitFlags
	mounts := []corev1.VolumeMount{
		{Name: buildVolumeWorkspace, MountPath: buildWorkspaceDir, ReadOnly: true},
		{Name: buildVolumeCache, MountPath: buildCacheDir, ReadOnly: true},
		{Name: buildVolumeOut, MountPath: buildOutDir},
		{Name: buildVolumeBuildkit, MountPath: buildkitStateDir},
	}
	if railpackBuild(build) {
		mounts = append(mounts, corev1.VolumeMount{Name: buildVolumePlan, MountPath: buildPlanDir, ReadOnly: true})
	}
	if cfg.BuildkitdConfig != "" {
		flags += " --config=" + path.Join(buildkitdConfigDir, buildkitdConfigFile)
		mounts = append(mounts, corev1.VolumeMount{
			Name:      buildVolumeBuildkitd,
			MountPath: buildkitdConfigDir,
			ReadOnly:  true,
		})
	}
	return corev1.Container{
		Name:            buildContainerBuild,
		Image:           cfg.BuildkitImage.Reference(),
		ImagePullPolicy: cfg.BuildkitImage.PullPolicy,
		Command:         []string{"buildctl-daemonless.sh"},
		Args:            args,
		Env: []corev1.EnvVar{
			{Name: "BUILDKITD_FLAGS", Value: flags},
			{Name: "BUILDCTL_CONNECT_RETRIES_MAX", Value: buildkitConnectRetries},
		},
		VolumeMounts:             mounts,
		Resources:                cfg.Resources.Build,
		SecurityContext:          buildkitSecurityContext(cfg),
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
}

func (r *Reconciler) pushContainer(build *locov1alpha1.Build) corev1.Container {
	cfg := &r.Config
	args := []string{
		"push",
		"--image-dir=" + buildImageDir,
		"--platform=" + build.Spec.Platform,
		"--cache-dir=" + buildCacheOutDir,
		"--image-ref=" + buildImageRef(build),
		"--cache-ref=" + buildCacheRef(build),
		byteFlag("max-image-bytes", cfg.MaxImageSize.Value()),
		byteFlag("max-cache-bytes", cfg.Storage.Cache.Value()),
		"--termination-log=" + buildTerminationLog,
	}
	if cfg.InsecureRegistry {
		args = append(args, "--insecure")
	}
	return corev1.Container{
		Name:            buildContainerPush,
		Image:           cfg.BuilderImage.Reference(),
		ImagePullPolicy: cfg.BuilderImage.PullPolicy,
		Args:            args,
		Env:             []corev1.EnvVar{{Name: "DOCKER_CONFIG", Value: buildPushCredsDir}},
		VolumeMounts: []corev1.VolumeMount{
			{Name: buildVolumeOut, MountPath: buildOutDir, ReadOnly: true},
			{Name: buildVolumePushCreds, MountPath: buildPushCredsDir, ReadOnly: true},
		},
		Resources:                cfg.Resources.Push,
		SecurityContext:          helperSecurityContext(),
		TerminationMessagePath:   buildTerminationLog,
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
}

func (r *Reconciler) buildJob(build *locov1alpha1.Build) (*batchv1.Job, error) {
	cfg := &r.Config
	labels := buildLabels(build)
	volumes := []corev1.Volume{
		emptyDirVolume(buildVolumeWorkspace, cfg.Storage.Workspace),
		emptyDirVolume(buildVolumeCache, cfg.Storage.Cache),
		emptyDirVolume(buildVolumeOut, cfg.Storage.Out),
		emptyDirVolume(buildVolumeBuildkit, cfg.Storage.Buildkit),
		dockerConfigVolume(buildVolumePushCreds, r.pushSecretName(build)),
	}
	if r.mountsPullCredentials() {
		pullVolume := dockerConfigVolume(buildVolumePullCreds, r.pullSecretName(build))
		volumes = append(volumes, pullVolume)
	}
	var annotations map[string]string
	if cfg.BuildkitdConfig != "" {
		annotations = map[string]string{annotationBuildkitd: cfg.BuildkitdConfig}
		file := corev1.DownwardAPIVolumeFile{
			Path:     buildkitdConfigFile,
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.annotations['" + annotationBuildkitd + "']"},
		}
		volumes = append(volumes, corev1.Volume{
			Name:        buildVolumeBuildkitd,
			DownwardAPI: &corev1.DownwardAPIVolumeSource{Items: []corev1.DownwardAPIVolumeFile{file}},
		})
	}
	var runtimeClassName *string
	if cfg.RuntimeClassName != "" {
		runtimeClassName = new(cfg.RuntimeClassName)
	}
	timeout := int64(cfg.Timeout.Seconds())
	ttl := int32(cfg.TTLAfterFinished.Seconds())

	initContainers := []corev1.Container{r.fetchContainer(build)}
	if railpackBuild(build) {
		volumes = append(volumes,
			emptyDirVolume(buildVolumePlan, buildPlanSize),
			emptyDirVolume(buildVolumeHome, cfg.Storage.Prepare),
		)
		initContainers = append(initContainers, r.prepareContainer(build))
	}
	initContainers = append(initContainers, r.buildkitContainer(build))
	push := r.pushContainer(build)
	podSecurity := &corev1.PodSecurityContext{
		RunAsNonRoot:   new(true),
		RunAsUser:      new(buildUser),
		RunAsGroup:     new(buildUser),
		FSGroup:        new(buildUser),
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}

	nodeSelector := maps.Clone(cfg.NodeSelector)
	if nodeSelector == nil {
		nodeSelector = map[string]string{}
	}
	nodeSelector[corev1.LabelOSStable] = "linux"
	nodeSelector[corev1.LabelArchStable] = strings.TrimPrefix(build.Spec.Platform, "linux/")
	job := &batchv1.Job{
		Name:      build.Name,
		Namespace: build.Namespace,
		Labels:    labels,
		Spec: batchv1.JobSpec{
			BackoffLimit:            new(int32(0)),
			ActiveDeadlineSeconds:   new(timeout),
			TTLSecondsAfterFinished: new(ttl),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels, Annotations: annotations},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: new(false),
					EnableServiceLinks:           new(false),
					SecurityContext:              podSecurity,
					InitContainers:               initContainers,
					Containers:                   []corev1.Container{push},
					Volumes:                      volumes,
					NodeSelector:                 nodeSelector,
					Tolerations:                  cfg.Tolerations,
					RuntimeClassName:             runtimeClassName,
				},
			},
		},
	}
	if err := controllerutil.SetControllerReference(build, job, r.Scheme); err != nil {
		return nil, fmt.Errorf("set owner of job %s: %w", build.Name, err)
	}
	return job, nil
}

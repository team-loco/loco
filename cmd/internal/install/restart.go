package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fluxcd/cli-utils/pkg/kstatus/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	// restartedAt is the Pod template annotation kubectl rollout restart sets.
	restartedAt = "kubectl.kubernetes.io/restartedAt"
	// clickHouseOperatorSecret holds the login the ClickHouse operator reads once, when it starts.
	clickHouseOperatorSecret = "loco-clickhouse-operator"
	rolloutInterval          = time.Second
)

var errRollout = errors.New("the new Pods did not become ready")

var clickHouseResource = schema.GroupVersionResource{
	Group: "clickhouse.altinity.com", Version: "v1", Resource: "clickhouseinstallations",
}

// workload is a Deployment, StatefulSet or DaemonSet.
type workload struct {
	resource schema.GroupVersionResource
	podOwner
}

// podOwner holds the fields every kind of workload shares.
type podOwner struct {
	metav1.ObjectMeta `json:"metadata"`
	Spec              struct {
		Selector *metav1.LabelSelector  `json:"selector"`
		Template corev1.PodTemplateSpec `json:"template"`
	} `json:"spec"`
}

// CheckReplaceable refuses changed Secrets, named as namespace/name, that hold passwords of Loco's own ClickHouse.
// Its operator does not follow a changed Secret.
func (c *Cluster) CheckReplaceable(ctx context.Context, changed []string) error {
	passwords, err := c.clickHousePasswords(ctx)
	if err != nil {
		return err
	}
	var refused []string
	for _, name := range changed {
		if passwords[name] {
			refused = append(refused, name)
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("%s: the passwords of Loco's own ClickHouse cannot be changed after installation; "+
			"put the old value back in the file that holds the Secret", strings.Join(refused, ", "))
	}
	return nil
}

// clickHousePasswords names the Secrets, as namespace/name, that the ClickHouse installations on the cluster read.
func (c *Cluster) clickHousePasswords(ctx context.Context) (map[string]bool, error) {
	listed, err := c.dynamic.Resource(clickHouseResource).Namespace(platformrelease.Namespace).
		List(ctx, metav1.ListOptions{})
	names := map[string]bool{}
	if apierrors.IsNotFound(err) {
		return names, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list ClickHouse installations: %w", err)
	}
	for _, item := range listed.Items {
		names[item.GetNamespace()+"/"+clickHouseOperatorSecret] = true
		users, _, usersErr := unstructured.NestedMap(item.Object, "spec", "configuration", "users")
		if usersErr != nil {
			return nil, fmt.Errorf("read ClickHouse installation %s: %w", item.GetName(), usersErr)
		}
		for _, setting := range users {
			source, ok := setting.(map[string]any)
			if !ok {
				continue
			}
			name, _, nameErr := unstructured.NestedString(source, "valueFrom", "secretKeyRef", "name")
			if nameErr != nil {
				return nil, fmt.Errorf("read ClickHouse installation %s: %w", item.GetName(), nameErr)
			}
			names[item.GetNamespace()+"/"+name] = true
		}
	}
	return names, nil
}

// RestartReaders restarts the workloads whose Pods are older than the last change of a Secret among objects that
// they read, and waits for them. Kubernetes does not restart a Pod whose Secret changed. Comparing times also
// finds the Pods a killed run left behind. Secrets CheckReplaceable refuses restart nothing.
func (c *Cluster) RestartReaders(ctx context.Context, objects []*unstructured.Unstructured) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, chartTimeout)
	defer cancel()
	passwords, err := c.clickHousePasswords(ctx)
	if err != nil {
		return nil, err
	}
	changed := map[string]map[string]time.Time{}
	for _, object := range objects {
		if object.GetKind() != kindSecret || passwords[object.GetNamespace()+"/"+object.GetName()] {
			continue
		}
		secret, getErr := c.client.CoreV1().
			Secrets(object.GetNamespace()).
			Get(ctx, object.GetName(), metav1.GetOptions{})
		if getErr != nil {
			return nil, fmt.Errorf("read Secret %s/%s: %w", object.GetNamespace(), object.GetName(), getErr)
		}
		if changed[secret.Namespace] == nil {
			changed[secret.Namespace] = map[string]time.Time{}
		}
		changed[secret.Namespace][secret.Name] = lastWrite(secret)
	}
	var stale []workload
	for namespace, secrets := range changed {
		found, listErr := c.staleReaders(ctx, namespace, secrets)
		if listErr != nil {
			return nil, listErr
		}
		stale = append(stale, found...)
	}
	if len(stale) == 0 {
		return nil, nil
	}
	// Times have whole seconds, and a Pod created in the second of the write counts as older than it.
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
	}
	names := make([]string, 0, len(stale))
	for _, item := range stale {
		if err = c.restart(ctx, item); err != nil {
			return nil, err
		}
		names = append(names, item.Namespace+"/"+item.Name)
	}
	for _, item := range stale {
		if err = c.awaitRollout(ctx, item); err != nil {
			return nil, err
		}
	}
	slices.Sort(names)
	return names, nil
}

func (c *Cluster) staleReaders(
	ctx context.Context, namespace string, secrets map[string]time.Time,
) ([]workload, error) {
	var stale []workload
	for _, resource := range []string{"deployments", "statefulsets", "daemonsets"} {
		kind := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: resource}
		listed, err := c.dynamic.Resource(kind).Namespace(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("list %s in %s: %w", resource, namespace, err)
		}
		for _, item := range listed.Items {
			reader := workload{resource: kind}
			if err = fromUnstructured(item.Object, &reader.podOwner); err != nil {
				return nil, fmt.Errorf("read %s %s/%s: %w", resource, namespace, item.GetName(), err)
			}
			var written time.Time
			for _, name := range secretsRead(reader.Spec.Template.Spec) {
				if secrets[name].After(written) {
					written = secrets[name]
				}
			}
			if written.IsZero() {
				continue
			}
			old, podsErr := c.podsUpTo(ctx, reader, written)
			if podsErr != nil {
				return nil, podsErr
			}
			if old {
				stale = append(stale, reader)
			}
		}
	}
	return stale, nil
}

// podsUpTo reports whether a Pod of the workload was created at or before the given time.
func (c *Cluster) podsUpTo(ctx context.Context, reader workload, limit time.Time) (bool, error) {
	pods, err := c.client.CoreV1().Pods(reader.Namespace).
		List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(reader.Spec.Selector)})
	if err != nil {
		return false, fmt.Errorf("list the Pods of %s/%s: %w", reader.Namespace, reader.Name, err)
	}
	return slices.ContainsFunc(pods.Items, func(pod corev1.Pod) bool {
		finished := pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
		return !finished && pod.DeletionTimestamp == nil && !pod.CreationTimestamp.After(limit)
	}), nil
}

func (c *Cluster) restart(ctx context.Context, item workload) error {
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"annotations": map[string]string{restartedAt: time.Now().Format(time.RFC3339)}},
	}}})
	if err != nil {
		return err
	}
	if _, err = c.dynamic.Resource(item.resource).Namespace(item.Namespace).
		Patch(ctx, item.Name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: fieldManager}); err != nil {
		return fmt.Errorf("restart %s/%s: %w", item.Namespace, item.Name, err)
	}
	return nil
}

func (c *Cluster) awaitRollout(ctx context.Context, item workload) error {
	var message string
	err := wait.PollUntilContextCancel(ctx, rolloutInterval, true, func(ctx context.Context) (bool, error) {
		current, err := c.dynamic.Resource(item.resource).Namespace(item.Namespace).
			Get(ctx, item.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		result, err := status.Compute(current)
		if err != nil {
			return false, err
		}
		message = result.Message
		if result.Status == status.FailedStatus {
			return false, errRollout
		}
		return result.Status == status.CurrentStatus, nil
	})
	if err != nil {
		return fmt.Errorf("wait for %s/%s to restart (%s): %w", item.Namespace, item.Name, message, err)
	}
	return nil
}

func lastWrite(secret *corev1.Secret) time.Time {
	last := secret.CreationTimestamp.Time
	for _, entry := range secret.ManagedFields {
		if entry.Time != nil && entry.Time.After(last) {
			last = entry.Time.Time
		}
	}
	return last
}

// secretsRead returns the names of the Secrets a Pod reads through environment variables and volumes.
func secretsRead(pod corev1.PodSpec) []string {
	var names []string
	for _, container := range slices.Concat(pod.InitContainers, pod.Containers) {
		for _, source := range container.EnvFrom {
			if source.SecretRef != nil {
				names = append(names, source.SecretRef.Name)
			}
		}
		for _, variable := range container.Env {
			if variable.ValueFrom != nil && variable.ValueFrom.SecretKeyRef != nil {
				names = append(names, variable.ValueFrom.SecretKeyRef.Name)
			}
		}
	}
	for _, volume := range pod.Volumes {
		if volume.Secret != nil {
			names = append(names, volume.Secret.SecretName)
		}
	}
	return names
}

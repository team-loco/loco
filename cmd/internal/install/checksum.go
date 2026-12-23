package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/kustomize/kyaml/kio"
	kyaml "sigs.k8s.io/kustomize/kyaml/yaml"
)

const (
	// operatorLabel marks the Secrets locoadm applied from an installation directory.
	operatorLabel = "platform.loco.io/operator-supplied"
	// checksumAnnotation on a Pod template covers the operator's Secrets its Pods read.
	checksumAnnotation = "platform.loco.io/secrets-checksum"
)

// secretSet holds the operator's Secrets of one namespace by name.
type secretSet map[string]corev1.Secret

// checksums is a Helm post-renderer that stamps a chart's Pod templates, which makes Helm roll out the Pods that
// read a changed Secret.
type checksums struct {
	//nolint:containedctx // Helm's post-renderer interface passes no context.
	ctx       context.Context
	cluster   *Cluster
	namespace string
}

func (s checksums) Run(manifest *bytes.Buffer) (*bytes.Buffer, error) {
	stamped, _, err := s.cluster.stampChecksums(s.ctx, s.namespace, manifest.String())
	return bytes.NewBufferString(stamped), err
}

// stampChecksums sets the checksum on every Pod template in a manifest of a release in namespace, and reports
// whether any differed.
func (c *Cluster) stampChecksums(ctx context.Context, namespace, manifest string) (string, bool, error) {
	nodes, err := kio.ParseAll(manifest)
	if err != nil {
		return "", false, fmt.Errorf("read the chart's objects: %w", err)
	}
	changed, sets := false, map[string]secretSet{}
	for _, node := range nodes {
		if !slices.Contains([]string{"Deployment", "StatefulSet", "DaemonSet"}, node.GetKind()) {
			continue
		}
		data, readErr := node.MarshalJSON()
		if readErr != nil {
			return "", false, fmt.Errorf("read %s %s: %w", node.GetKind(), node.GetName(), readErr)
		}
		var workload struct {
			Metadata metav1.ObjectMeta `json:"metadata"`
			Spec     struct {
				Template corev1.PodTemplateSpec `json:"template"`
			} `json:"spec"`
		}
		if err = json.Unmarshal(data, &workload); err != nil {
			return "", false, fmt.Errorf("read %s %s: %w", node.GetKind(), node.GetName(), err)
		}
		space := workload.Metadata.Namespace
		if space == "" {
			space = namespace
		}
		if sets[space] == nil {
			if sets[space], err = c.operatorSecrets(ctx, space); err != nil {
				return "", false, err
			}
		}
		sum, sumErr := sets[space].checksum(workload.Spec.Template.Spec)
		if sumErr != nil {
			return "", false, sumErr
		}
		if workload.Spec.Template.Annotations[checksumAnnotation] == sum {
			continue
		}
		changed = true
		if err = node.PipeE(
			kyaml.LookupCreate(kyaml.MappingNode, "spec", "template"), kyaml.SetAnnotation(checksumAnnotation, sum),
		); err != nil {
			return "", false, fmt.Errorf("annotate %s %s: %w", node.GetKind(), node.GetName(), err)
		}
	}
	stamped, err := kio.StringAll(nodes)
	return stamped, changed, err
}

func (c *Cluster) operatorSecrets(ctx context.Context, namespace string) (secretSet, error) {
	listed, err := c.client.CoreV1().Secrets(namespace).
		List(ctx, metav1.ListOptions{LabelSelector: operatorLabel + "=true"})
	if err != nil {
		return nil, fmt.Errorf("list the Secrets in %s: %w", namespace, err)
	}
	secrets := secretSet{}
	for _, secret := range listed.Items {
		secrets[secret.Name] = secret
	}
	return secrets, nil
}

// checksum covers the identity and data of the Secrets in the set that a Pod reads. It is empty when there are none.
func (s secretSet) checksum(pod corev1.PodSpec) (string, error) {
	type content struct {
		UID  types.UID         `json:"uid"`
		Data map[string][]byte `json:"data"`
	}
	read := map[string]content{}
	for _, name := range secretsRead(pod) {
		if secret, ok := s[name]; ok {
			read[name] = content{secret.UID, secret.Data}
		}
	}
	if len(read) == 0 {
		return "", nil
	}
	// JSON orders map keys.
	data, err := json.Marshal(read)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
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
		if volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if source.Secret != nil {
				names = append(names, source.Secret.Name)
			}
		}
	}
	return names
}

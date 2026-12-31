package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/team-loco/loco/internal/platformrelease"
	"github.com/team-loco/loco/manifests/namespaces"
)

const (
	// sealSecret holds the key OpenBao encrypts its storage with.
	sealSecret = "openbao-seal"

	// systemFieldManager owns the labels Loco sets on loco-system.
	systemFieldManager = "locoadm-system"

	establishTimeout  = time.Minute
	establishInterval = 500 * time.Millisecond
)

var (
	namespaceResource = corev1.SchemeGroupVersion.WithResource("namespaces")
	crdResource       = apiextensionsv1.SchemeGroupVersion.WithResource("customresourcedefinitions")
)

// ApplyObjects creates the namespace of every chart the directory installs and applies the directory's Namespaces,
// then creates the Secrets and updates those that differ. It never replaces the seal key.
func (c *Cluster) ApplyObjects(ctx context.Context, directory Directory) error {
	for _, step := range Steps() {
		if !step.Enabled(directory) {
			continue
		}
		namespace := &corev1.Namespace{Name: step.Namespace}
		_, err := c.client.CoreV1().Namespaces().Create(ctx, namespace, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create Namespace %s: %w", step.Namespace, err)
		}
	}
	for _, object := range directory.Objects {
		if object.GetKind() != kindNamespace {
			continue
		}
		if err := c.applyNamespace(ctx, object, fieldManager); err != nil {
			return err
		}
	}
	system, err := decodeObjects(namespaces.LocoSystem)
	if err != nil {
		return err
	}
	// Loco's labels win over the directory's, and its own field manager leaves the directory's other labels alone.
	for _, object := range system {
		if err = c.applyNamespace(ctx, object, systemFieldManager); err != nil {
			return err
		}
	}
	for _, object := range directory.Objects {
		if object.GetKind() != kindSecret {
			continue
		}
		if err = c.applySecret(ctx, object); err != nil {
			return err
		}
	}
	return nil
}

func (c *Cluster) applyNamespace(ctx context.Context, namespace *unstructured.Unstructured, manager string) error {
	if _, err := c.dynamic.Resource(namespaceResource).Apply(
		ctx,
		namespace.GetName(),
		namespace,
		metav1.ApplyOptions{FieldManager: manager, Force: true},
	); err != nil {
		return fmt.Errorf("apply Namespace %s: %w", namespace.GetName(), err)
	}
	return nil
}

func (c *Cluster) applySecret(ctx context.Context, object *unstructured.Unstructured) error {
	secret, current, err := c.compareSecret(ctx, object)
	if err != nil {
		return err
	}
	metav1.SetMetaDataLabel(&secret.ObjectMeta, operatorLabel, "true")
	client := c.client.CoreV1().Secrets(secret.Namespace)
	if current == nil {
		if _, err = client.Create(ctx, secret, metav1.CreateOptions{FieldManager: fieldManager}); err != nil {
			return secretError("create", secret, err)
		}
		return nil
	}
	if sameSecret(current, secret) && current.Labels[operatorLabel] == "true" {
		return nil
	}
	metav1.SetMetaDataLabel(&current.ObjectMeta, operatorLabel, "true")
	current.Type, current.Data = secret.Type, secret.Data
	if _, err = client.Update(ctx, current, metav1.UpdateOptions{FieldManager: fieldManager}); err != nil {
		return secretError("update", secret, err)
	}
	return nil
}

// ChangedSecrets names the Secrets on the cluster that differ from the directory's, which ApplyObjects would
// update. A different seal key is an error.
func (c *Cluster) ChangedSecrets(ctx context.Context, directory Directory) ([]string, error) {
	var changed []string
	for _, object := range directory.Objects {
		if object.GetKind() != kindSecret {
			continue
		}
		secret, current, err := c.compareSecret(ctx, object)
		if err != nil {
			return nil, err
		}
		if current != nil && !sameSecret(current, secret) {
			changed = append(changed, secret.Namespace+"/"+secret.Name)
		}
	}
	return changed, nil
}

// compareSecret returns the Secret in a manifest and the cluster's, which is nil when it has none. It refuses
// another seal key, which would make every secret Loco stores unreadable.
func (c *Cluster) compareSecret(
	ctx context.Context,
	object *unstructured.Unstructured,
) (secret, current *corev1.Secret, err error) {
	if secret, err = secretOf(object); err != nil {
		return nil, nil, err
	}
	current, err = c.client.CoreV1().Secrets(secret.Namespace).Get(ctx, secret.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return secret, nil, nil
	}
	if err != nil {
		return nil, nil, secretError("read", secret, err)
	}
	isSealKey := secret.Namespace == platformrelease.Namespace && secret.Name == sealSecret
	if isSealKey && !sameSecret(current, secret) {
		return nil, nil, fmt.Errorf(
			"the cluster's Secret %s/%s holds another seal key; the secrets Loco stores are unreadable without it, "+
				"so put the cluster's key in the file",
			secret.Namespace,
			secret.Name,
		)
	}
	return secret, current, nil
}

func sameSecret(a, b *corev1.Secret) bool {
	return a.Type == b.Type && maps.EqualFunc(a.Data, b.Data, bytes.Equal)
}

// secretError reports only the reason of an API error, whose message can quote the Secret.
func secretError(verb string, secret *corev1.Secret, err error) error {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return fmt.Errorf("%s Secret %s/%s: %s", verb, secret.Namespace, secret.Name, apierrors.ReasonForError(err))
	}
	return fmt.Errorf("%s Secret %s/%s: %w", verb, secret.Namespace, secret.Name, err)
}

// ApplyCRDs applies the release's Gateway API and Envoy Gateway CRDs.
func (c *Cluster) ApplyCRDs(ctx context.Context, release Release) error {
	crds, err := c.gatewayCRDs(ctx, release)
	if err != nil {
		return err
	}
	return c.applyCRDs(ctx, crds)
}

// gatewayCRDs returns the release's Gateway API and Envoy Gateway CRDs.
func (c *Cluster) gatewayCRDs(ctx context.Context, release Release) ([]*unstructured.Unstructured, error) {
	data, err := c.artifact(ctx, release, platformrelease.GatewayCRDs)
	if err != nil {
		return nil, err
	}
	files, err := archiveFiles(data)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", platformrelease.GatewayCRDs, err)
	}
	var crds []*unstructured.Unstructured
	for file, content := range files {
		objects, decodeErr := decodeObjects(content)
		if decodeErr != nil {
			return nil, fmt.Errorf("read %s of %s: %w", file, platformrelease.GatewayCRDs, decodeErr)
		}
		crds = append(crds, objects...)
	}
	return crds, nil
}

// applyCRDs applies CRDs and waits until the API server serves them.
func (c *Cluster) applyCRDs(ctx context.Context, crds []*unstructured.Unstructured) error {
	client := c.dynamic.Resource(crdResource)
	for _, crd := range crds {
		if _, err := client.Apply(
			ctx,
			crd.GetName(),
			crd,
			metav1.ApplyOptions{FieldManager: fieldManager, Force: true},
		); err != nil {
			return fmt.Errorf("apply CRD %s: %w", crd.GetName(), err)
		}
	}
	for _, crd := range crds {
		err := wait.PollUntilContextTimeout(
			ctx, establishInterval, establishTimeout, true,
			func(ctx context.Context) (bool, error) {
				current, getErr := client.Get(ctx, crd.GetName(), metav1.GetOptions{})
				if getErr != nil {
					return false, getErr
				}
				return established(current)
			},
		)
		if err != nil {
			return fmt.Errorf("wait for CRD %s: %w", crd.GetName(), err)
		}
	}
	return nil
}

func established(crd *unstructured.Unstructured) (bool, error) {
	return conditionTrue(crd, string(apiextensionsv1.Established))
}

// conditionTrue reports whether an object's status holds a condition that is true.
func conditionTrue(object *unstructured.Unstructured, condition string) (bool, error) {
	var current struct {
		Status struct {
			Conditions []metav1.Condition `json:"conditions"`
		} `json:"status"`
	}
	if err := fromUnstructured(object.Object, &current); err != nil {
		return false, err
	}
	return meta.IsStatusConditionTrue(current.Status.Conditions, condition), nil
}

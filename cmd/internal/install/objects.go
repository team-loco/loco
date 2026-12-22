package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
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
	establishTimeout  = time.Minute
	establishInterval = 500 * time.Millisecond
)

var (
	namespaceResource = corev1.SchemeGroupVersion.WithResource("namespaces")
	crdResource       = apiextensionsv1.SchemeGroupVersion.WithResource("customresourcedefinitions")
)

// ApplyObjects applies the Namespaces, those of Loco and cert-manager included, then creates the Secrets. It
// never changes a Secret that exists: one with other data is an error.
func (c *Cluster) ApplyObjects(ctx context.Context, objects []*unstructured.Unstructured) error {
	system, err := decodeObjects(namespaces.LocoSystem)
	if err != nil {
		return err
	}
	certManager := &unstructured.Unstructured{}
	certManager.SetAPIVersion("v1")
	certManager.SetKind(kindNamespace)
	certManager.SetName(platformrelease.CertManager)
	for _, object := range slices.Concat(system, []*unstructured.Unstructured{certManager}, objects) {
		if object.GetKind() != kindNamespace {
			continue
		}
		if _, err = c.dynamic.Resource(namespaceResource).
			Apply(ctx, object.GetName(), object, metav1.ApplyOptions{FieldManager: fieldManager, Force: true}); err != nil {
			return fmt.Errorf("apply Namespace %s: %w", object.GetName(), err)
		}
	}
	for _, object := range objects {
		if object.GetKind() != kindSecret {
			continue
		}
		secret, secretErr := secretOf(object)
		if secretErr != nil {
			return secretErr
		}
		_, err = c.client.CoreV1().Secrets(secret.Namespace).
			Create(ctx, secret, metav1.CreateOptions{FieldManager: fieldManager})
		if apierrors.IsAlreadyExists(err) {
			err = c.checkSecret(ctx, secret)
		} else if err != nil {
			err = secretError("create", secret, err)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkSecret fails when the cluster holds the Secret with other data. A missing Secret passes.
func (c *Cluster) checkSecret(ctx context.Context, secret *corev1.Secret) error {
	current, err := c.client.CoreV1().Secrets(secret.Namespace).Get(ctx, secret.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return secretError("read", secret, err)
	}
	if current.Type != secret.Type || !maps.EqualFunc(current.Data, secret.Data, bytes.Equal) {
		return fmt.Errorf(
			"the cluster's Secret %s/%s differs from the directory's; make the file match the cluster",
			secret.Namespace,
			secret.Name,
		)
	}
	return nil
}

// secretError reports only the reason of an API error, whose message can quote the Secret.
func secretError(verb string, secret *corev1.Secret, err error) error {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return fmt.Errorf("%s Secret %s/%s: %s", verb, secret.Namespace, secret.Name, apierrors.ReasonForError(err))
	}
	return fmt.Errorf("%s Secret %s/%s: %w", verb, secret.Namespace, secret.Name, err)
}

// ApplyCRDs applies the release's Loco and Gateway API CRDs.
func (c *Cluster) ApplyCRDs(ctx context.Context, release Release) error {
	for _, name := range platformrelease.CRDs {
		data, err := c.artifact(ctx, release, name)
		if err != nil {
			return err
		}
		files, err := archiveFiles(data)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		for file, content := range files {
			if path.Base(file) == "kustomization.yaml" {
				continue
			}
			if err = c.applyCRDs(ctx, content); err != nil {
				return err
			}
		}
	}
	return nil
}

// applyCRDs applies the CRDs in a manifest and waits until the API server serves them.
func (c *Cluster) applyCRDs(ctx context.Context, manifest []byte) error {
	crds, err := decodeObjects(manifest)
	if err != nil {
		return fmt.Errorf("read CRDs: %w", err)
	}
	client := c.dynamic.Resource(crdResource)
	for _, crd := range crds {
		if _, err = client.Apply(
			ctx,
			crd.GetName(),
			crd,
			metav1.ApplyOptions{FieldManager: fieldManager, Force: true},
		); err != nil {
			return fmt.Errorf("apply CRD %s: %w", crd.GetName(), err)
		}
	}
	for _, crd := range crds {
		err = wait.PollUntilContextTimeout(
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

func established(object *unstructured.Unstructured) (bool, error) {
	var crd struct {
		Status struct {
			Conditions []metav1.Condition `json:"conditions"`
		} `json:"status"`
	}
	if err := fromUnstructured(object.Object, &crd); err != nil {
		return false, err
	}
	return meta.IsStatusConditionTrue(crd.Status.Conditions, string(apiextensionsv1.Established)), nil
}

// Package enroll registers a worker cluster with Loco's API and delivers its join token.
package enroll

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	applycorev1 "k8s.io/client-go/applyconfigurations/core/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

const (
	// Namespace is where the worker chart is installed.
	Namespace = "loco-system"
	// TokenSecret is the join-token Secret the worker values name in agent.joinToken.existingSecret.
	TokenSecret = "loco-agent-join-token" //nolint:gosec // a Secret name
	// TokenKey is the key of the token in TokenSecret.
	TokenKey = "join-token"

	// The agent writes its key here; agent/pkg/identity and the loco-worker chart own these names.
	agentKeySecret  = "loco-worker-agent-key" //nolint:gosec // a Secret name
	agentPrivateKey = "private-key"
)

// SecretKey is where a worker's agent reads its join token.
type SecretKey struct {
	Namespace, Name, Key string
}

// Worker is the Kubernetes side of an enrollment.
type Worker struct {
	client  *coreclient.CoreV1Client
	context string
	token   SecretKey
}

// NewWorker reaches the cluster of kubeContext, whose agent reads its join token from token.
func NewWorker(config *rest.Config, kubeContext string, token SecretKey) (*Worker, error) {
	client, err := coreclient.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("initialize worker client: %w", err)
	}
	return &Worker{client: client, context: kubeContext, token: token}, nil
}

// CheckNamespace fails when the namespace of the join-token Secret is missing.
func (w *Worker) CheckNamespace(ctx context.Context) error {
	_, err := w.client.Namespaces().Get(ctx, w.token.Namespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf(
			"namespace %s is missing in context %s; run locoadm install, or bootstrap Flux when Flux installs this worker",
			w.token.Namespace,
			w.context,
		)
	}
	if err != nil {
		return kubernetesError("read worker namespace", err)
	}
	return nil
}

// Deliver writes token to the join-token Secret of cluster id.
func (w *Worker) Deliver(ctx context.Context, id string, token *clusterv1.JoinToken) error {
	if expiry := token.GetExpiresAt(); expiry != nil && !expiry.AsTime().After(time.Now()) {
		return fmt.Errorf(
			"join token has expired; re-run locoadm cluster join-token %s --kube-context %s", id, w.context,
		)
	}
	secret := applycorev1.Secret(w.token.Name, w.token.Namespace).
		WithType(corev1.SecretTypeOpaque).
		WithData(map[string][]byte{w.token.Key: []byte(token.GetToken())})
	_, err := w.client.Secrets(w.token.Namespace).
		Apply(ctx, secret, metav1.ApplyOptions{FieldManager: "locoadm", Force: true})
	if err != nil {
		return kubernetesError("apply worker join-token Secret", err)
	}
	return nil
}

// clusterKey is the kube-system UID, which the agent registers as the cluster's key.
func (w *Worker) clusterKey(ctx context.Context) (string, error) {
	namespace, err := w.client.Namespaces().Get(ctx, metav1.NamespaceSystem, metav1.GetOptions{})
	if err != nil {
		return "", kubernetesError("read cluster identity", err)
	}
	return string(namespace.UID), nil
}

// keyFingerprint is the fingerprint the API reports for the agent key stored in the cluster, or ""
// when the cluster stores none.
func (w *Worker) keyFingerprint(ctx context.Context) (string, error) {
	secret, err := w.client.Secrets(w.token.Namespace).Get(ctx, agentKeySecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", kubernetesError("read agent key Secret", err)
	}
	key := secret.Data[agentPrivateKey]
	if len(key) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("agent key Secret %s/%s holds no valid key", w.token.Namespace, agentKeySecret)
	}
	public := sha256.Sum256(key[ed25519.PrivateKeySize-ed25519.PublicKeySize:])
	return hex.EncodeToString(public[:]), nil
}

// kubernetesError drops the server's message, which can echo submitted Secret data.
func kubernetesError(operation string, err error) error {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return fmt.Errorf("%s: Kubernetes HTTP %d", operation, status.Status().Code)
	}
	return fmt.Errorf("%s: Kubernetes request failed", operation)
}

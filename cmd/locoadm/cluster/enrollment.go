package cluster

import (
	"context"
	"fmt"

	"k8s.io/client-go/tools/clientcmd"

	"github.com/team-loco/loco/cmd/internal/enroll"
)

// workerFor reaches kubeContext and checks that it has the namespace of the join-token Secret.
func workerFor(ctx context.Context, kubeContext, namespace, name string) (*enroll.Worker, error) {
	loading := clientcmd.NewDefaultClientConfigLoadingRules()
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading,
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load worker context: %w", err)
	}
	worker, err := enroll.NewWorker(
		config, kubeContext, enroll.SecretKey{Namespace: namespace, Name: name, Key: enroll.TokenKey},
	)
	if err != nil {
		return nil, err
	}
	if err = worker.CheckNamespace(ctx); err != nil {
		return nil, err
	}
	return worker, nil
}

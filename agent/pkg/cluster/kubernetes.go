package cluster

import (
	"fmt"

	"k8s.io/apimachinery/pkg/util/version"

	"github.com/team-loco/loco/internal/platformrelease"
)

func (i *Inspector) CheckKubernetesVersion() error {
	server, err := i.client.Discovery().ServerVersion()
	if err != nil {
		return fmt.Errorf("discover Kubernetes server version: %w", err)
	}
	actual, err := version.ParseSemantic(server.GitVersion)
	if err != nil {
		return fmt.Errorf("parse Kubernetes server version %q: %w", server.GitVersion, err)
	}
	minimum := version.MustParseSemantic(platformrelease.OldestKubernetes)
	if actual.LessThan(minimum) {
		return fmt.Errorf(
			"kubernetes %s is unsupported: upgrade the API server to %s or newer; see "+
				"https://docs.loco.build/operations/self-hosting/#supported-kubernetes-versions",
			server.GitVersion,
			minimum,
		)
	}
	return nil
}

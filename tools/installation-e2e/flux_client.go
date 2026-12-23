package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

var (
	errWorkloadsNotReady = errors.New("platform workloads are not ready after the upgrade")
	errWorkerNotEnrolled = errors.New("the worker is not enrolled and heartbeating")
	errClusterChanged    = errors.New("the upgrade replaced the worker's registration")
	errNotCheckout       = errors.New("the upgrade did not reach the checkout's images")
)

const (
	platformReadyTimeout = 5 * time.Minute
	platformPoll         = 5 * time.Second
)

// fluxFlow installs the published release through Flux, enrolls its worker and upgrades to the checkout's bundle.
func fluxFlow(ctx context.Context, audit *leakAudit) error {
	operatorPhase(phaseControlPlane)
	if err := reconcilePlatform(ctx, "./control-plane"); err != nil {
		return err
	}
	if err := provisionIssuer(ctx); err != nil {
		return err
	}
	if err := configureGatewayDNS(ctx, false); err != nil {
		return err
	}
	operatorPhase(phaseLogin)
	if err := signIn(ctx, approveDeviceCode); err != nil {
		return err
	}
	operatorPhase(phaseWorkers)
	if _, err := locoadm(ctx, "cluster", clusterCreateCommand, "--name", installationName, "--region", fixtureRegion,
		"--kube-context", "fixture"); err != nil {
		return err
	}
	if err := switchRepository(ctx, "/installation/previous"); err != nil {
		return err
	}
	if err := configureGatewayDNS(ctx, true); err != nil {
		return err
	}
	enrolled, err := waitWorkerHeartbeat(ctx, time.Time{})
	if err != nil {
		return err
	}
	if err = audit.inspect(ctx, "workers attached"); err != nil {
		return err
	}
	operatorPhase(phaseUpgrade)
	if err = upgradeKeepingState(ctx, upgradeToCheckout); err != nil {
		return err
	}
	reenrolled, err := waitWorkerHeartbeat(ctx, time.Now())
	if err != nil {
		return err
	}
	if enrolled != reenrolled {
		return errClusterChanged
	}
	if err = signInAgain(ctx); err != nil {
		return err
	}
	if _, err = deployFixture(ctx); err != nil {
		return err
	}
	fmt.Println("Flux installation passed: published release upgraded, state preserved, source build served.")
	return nil
}

// upgradeToCheckout upgrades through Flux and requires every workload ready, with the checkout's API and agent
// reporting the release.
func upgradeToCheckout(ctx context.Context) error {
	if err := upgradeToCurrent(ctx); err != nil {
		return err
	}
	operatorPhase(phaseReady)
	if err := waitPlatformReady(ctx); err != nil {
		return err
	}
	for component, deployment := range map[string]string{
		"api": "loco-control-plane-api", "agent": "loco-worker-agent",
	} {
		want, err := os.ReadFile("/installation/" + component + "-image")
		if err != nil {
			return err
		}
		running, err := kubectl(ctx, "-n", controlNamespace, kubectlGet, "deployment", deployment,
			"-o", "jsonpath={.spec.template.spec.containers[*].image}")
		if err != nil {
			return err
		}
		if string(running) != string(want) {
			return fmt.Errorf("%w: %s runs %s, want %s", errNotCheckout, deployment, running, want)
		}
	}
	release, err := kubectl(ctx, "-n", "flux-system", kubectlGet, "helmrelease", controlPlaneRelease,
		"-o", `jsonpath={.metadata.labels.platform\.loco\.io/release}`)
	if err != nil {
		return err
	}
	return waitVersions(ctx, string(release))
}

// workerRegistration is what an enrolled worker must keep across an upgrade.
type workerRegistration struct{ id, fingerprint string }

// waitWorkerHeartbeat asks the API for the worker until it is enrolled and has sent a heartbeat after since.
func waitWorkerHeartbeat(ctx context.Context, since time.Time) (workerRegistration, error) {
	ctx, cancel := context.WithTimeout(ctx, platformReadyTimeout)
	defer cancel()
	for {
		registration, err := enrolledWorker(ctx, since)
		if err == nil {
			return registration, nil
		}
		select {
		case <-ctx.Done():
			return workerRegistration{}, errors.Join(err, ctx.Err())
		case <-time.After(platformPoll):
		}
	}
}

func enrolledWorker(ctx context.Context, since time.Time) (workerRegistration, error) {
	output, err := locoadm(ctx, "status", "--host", fixtureAPIURL)
	if err != nil {
		return workerRegistration{}, err
	}
	var status struct {
		Clusters []struct {
			Enrollment string `json:"enrollment"`
			Cluster    struct {
				ID                  string    `json:"id"`
				Name                string    `json:"name"`
				AgentKeyFingerprint string    `json:"agentKeyFingerprint"`
				LastHeartbeat       time.Time `json:"lastHeartbeat"`
			} `json:"cluster"`
		} `json:"clusters"`
	}
	if err = json.Unmarshal(output, &status); err != nil {
		return workerRegistration{}, err
	}
	for _, item := range status.Clusters {
		if item.Cluster.Name != installationName {
			continue
		}
		if item.Enrollment == "enrolled" && item.Cluster.LastHeartbeat.After(since) {
			return workerRegistration{item.Cluster.ID, item.Cluster.AgentKeyFingerprint}, nil
		}
	}
	return workerRegistration{}, errWorkerNotEnrolled
}

// waitPlatformReady waits until every platform workload runs its current revision with every replica ready.
func waitPlatformReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, platformReadyTimeout)
	defer cancel()
	for {
		pending, err := pendingWorkloads(ctx)
		if err == nil && len(pending) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(fmt.Errorf("%w: %s", errWorkloadsNotReady, strings.Join(pending, ", ")), err)
		case <-time.After(platformPoll):
		}
	}
}

func pendingWorkloads(ctx context.Context) ([]string, error) {
	output, err := kubectl(ctx, kubectlGet, "deployments,statefulsets,daemonsets", "--all-namespaces", "-o", "json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name       string `json:"name"`
				Namespace  string `json:"namespace"`
				Generation int64  `json:"generation"`
			} `json:"metadata"`
			Spec struct {
				Replicas int `json:"replicas"`
			} `json:"spec"`
			Status struct {
				ObservedGeneration     int64 `json:"observedGeneration"`
				ReadyReplicas          int   `json:"readyReplicas"`
				UpdatedReplicas        int   `json:"updatedReplicas"`
				DesiredNumberScheduled int   `json:"desiredNumberScheduled"`
				NumberReady            int   `json:"numberReady"`
				UpdatedNumberScheduled int   `json:"updatedNumberScheduled"`
			} `json:"status"`
		} `json:"items"`
	}
	if err = json.Unmarshal(output, &list); err != nil {
		return nil, err
	}
	var pending []string
	for _, item := range list.Items {
		// The bundle runs everything in cert-manager and in namespaces named loco-*.
		if item.Metadata.Namespace != "cert-manager" && !strings.HasPrefix(item.Metadata.Namespace, "loco-") {
			continue
		}
		status := item.Status
		want, ready, updated := item.Spec.Replicas, status.ReadyReplicas, status.UpdatedReplicas
		if item.Kind == "DaemonSet" {
			want, ready, updated = status.DesiredNumberScheduled, status.NumberReady, status.UpdatedNumberScheduled
		}
		observed := status.ObservedGeneration == item.Metadata.Generation
		if !observed || min(ready, updated) < want {
			pending = append(pending, fmt.Sprintf("%s/%s/%s %d of %d ready",
				item.Metadata.Namespace, item.Kind, item.Metadata.Name, ready, want))
		}
	}
	return pending, nil
}

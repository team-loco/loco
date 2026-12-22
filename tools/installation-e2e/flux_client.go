package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	errWorkloadsNotReady = errors.New("platform workloads are not ready after the upgrade")
	errWorkerNotEnrolled = errors.New("the worker is not enrolled and heartbeating")
	errClusterChanged    = errors.New("the upgrade replaced the worker's registration")
)

const (
	fluxWorker           = "staging"
	platformReadyTimeout = 5 * time.Minute
	platformPoll         = 5 * time.Second
)

// fluxAcceptance installs the published release through Flux, enrolls its worker, upgrades to the
// checkout's bundle and checks that the platform is healthy and kept its identities and credentials.
func fluxAcceptance(ctx context.Context) (result error) {
	operatorPhase(phasePreflight)
	// The image's kubectl wrapper reports its arguments to this socket.
	stopAudit, err := newLeakAudit().listen(auditSocket)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, stopAudit()) }()
	ctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	operatorPhase(phaseControlPlane)
	if err = reconcilePlatform(ctx, "./control-plane"); err != nil {
		return err
	}
	if err = provisionIssuer(ctx); err != nil {
		return err
	}
	if err = configureGatewayDNS(ctx, false); err != nil {
		return err
	}
	operatorPhase(phaseLogin)
	if err = signIn(ctx, approveDeviceCode); err != nil {
		return err
	}
	operatorPhase(phaseWorkers)
	if _, err = locoadm(ctx, "cluster", clusterCreateCommand, "--name", fluxWorker, "--region", fixtureRegion,
		"--kube-context", "fixture"); err != nil {
		return err
	}
	if err = switchRepository(ctx, "/installation/previous"); err != nil {
		return err
	}
	enrolled, err := waitWorkerHeartbeat(ctx, time.Time{})
	if err != nil {
		return err
	}
	before, err := identitySnapshot(ctx)
	if err != nil {
		return err
	}
	operatorPhase(phaseUpgrade)
	if err = upgradeToCurrent(ctx); err != nil {
		return err
	}
	upgraded := time.Now()
	operatorPhase(phaseReady)
	if err = waitPlatformReady(ctx); err != nil {
		return err
	}
	after, err := identitySnapshot(ctx)
	if err != nil {
		return err
	}
	if before != after {
		return errReapplyIdentityChanged
	}
	reenrolled, err := waitWorkerHeartbeat(ctx, upgraded)
	if err != nil {
		return err
	}
	if enrolled != reenrolled {
		return errClusterChanged
	}
	fmt.Println("Flux installation passed: published release upgraded, platform ready, identities preserved.")
	return nil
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
		if item.Cluster.Name == fluxWorker && item.Enrollment == "enrolled" &&
			item.Cluster.LastHeartbeat.After(since) {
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
		if status.ObservedGeneration != item.Metadata.Generation || ready < want || updated < want {
			pending = append(pending, fmt.Sprintf("%s/%s/%s %d of %d ready",
				item.Metadata.Namespace, item.Kind, item.Metadata.Name, ready, want))
		}
	}
	return pending, nil
}

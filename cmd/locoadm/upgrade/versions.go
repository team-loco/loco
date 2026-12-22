package upgrade

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/cmd/internal/auth"
	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/install"
	"github.com/team-loco/loco/cmd/internal/keychain"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const apiTimeout = 30 * time.Second

// checkVersions applies the version rules. It asks the API only for what this cluster's Helm records do not say.
func checkVersions(ctx context.Context, rules install.Versions, installed install.Installation) error {
	for release, version := range installed.Versions {
		if err := rules.CheckInstalled(release, version); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	if version, ok := installed.Versions[install.ControlPlane]; ok {
		if !rules.NeedsWorkers(version) {
			return nil
		}
		workers, err := registeredWorkers(ctx, installed.Values[install.ControlPlane])
		if err != nil {
			return fmt.Errorf("check the versions of the registered workers: %w", err)
		}
		return rules.CheckWorkers(workers)
	}
	if installed.Versions[install.Worker] == rules.Target {
		return nil
	}
	api, err := controlPlaneVersion(ctx, installed.Values[install.Worker])
	if err != nil {
		return fmt.Errorf("check the control plane's version: %w", err)
	}
	return rules.CheckControlPlane(api)
}

// registeredWorkers lists the workers that have reported a version to the control plane values configure.
func registeredWorkers(ctx context.Context, values map[string]any) ([]install.RegisteredWorker, error) {
	hostname, _, err := unstructured.NestedString(values, "controlPlaneHostname")
	if err != nil {
		return nil, err
	}
	clients, err := session(ctx, hostname)
	if err != nil {
		return nil, err
	}
	listed, err := clients.ClusterAdmin.ListClusters(ctx, &clusterv1.ListClustersRequest{})
	if err != nil {
		return nil, fmt.Errorf("list the workers of %s: %w", hostname, err)
	}
	var workers []install.RegisteredWorker
	for _, cluster := range listed.GetClusters() {
		if cluster.GetRemovedAt() == nil && cluster.GetAgentVersion() != "" {
			workers = append(workers, install.RegisteredWorker{
				ID: cluster.GetId(), Name: cluster.GetName(), Version: cluster.GetAgentVersion(),
			})
		}
	}
	return workers, nil
}

// session returns clients for the stored login when it is a login to the API at hostname.
func session(ctx context.Context, hostname string) (*rpc.Clients, error) {
	store, err := keychain.ForCurrentUser()
	if err != nil {
		return nil, err
	}
	stored, err := store.Get()
	if err != nil && !errors.Is(err, keychain.ErrNotFound) {
		return nil, fmt.Errorf("read the stored session: %w", err)
	}
	if err == nil {
		if address, parseErr := url.Parse(stored.Host); parseErr == nil && address.Hostname() == hostname {
			token, tokenErr := auth.FreshToken(ctx, stored.Host, store)
			if tokenErr != nil {
				return nil, tokenErr
			}
			return rpc.ForHost(stored.Host, token.Token), nil
		}
	}
	return nil, fmt.Errorf("no session for %s; sign in with locoadm login --api https://%s", hostname, hostname)
}

func controlPlaneVersion(ctx context.Context, values map[string]any) (string, error) {
	const setting = "CONTROL_PLANE_URL"
	address, _, err := unstructured.NestedString(values, "env", setting)
	if err != nil {
		return "", err
	}
	if _, err = host.ParseURL("env."+setting+" in loco-worker.yaml", address); err != nil {
		return "", err
	}
	config, err := rpc.ForHost(address, "").Config.GetConfig(ctx, &configv1.GetConfigRequest{})
	if err != nil {
		return "", fmt.Errorf("read the version of %s: %w", address, err)
	}
	return config.GetApiVersion(), nil
}

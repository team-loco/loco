package upgrade

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/cmd/internal/auth"
	"github.com/team-loco/loco/cmd/internal/install"
	"github.com/team-loco/loco/cmd/internal/keychain"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const apiTimeout = 30 * time.Second

// checkVersions applies the version rules to an upgrade with the given values. It asks the API only
// for what this cluster's Helm records do not say.
func checkVersions(
	ctx context.Context,
	rules install.Versions,
	installed install.Installation,
	values map[string]map[string]any,
) error {
	for release, version := range installed.Versions {
		if err := rules.CheckInstalled(release, version, installed.Undo[release]); err != nil {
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
		return rules.CheckWorkers(version, workers)
	}
	address, err := install.ControlPlaneURL(values[install.Worker])
	if err != nil {
		return err
	}
	recorded, err := install.ControlPlaneURL(installed.Values[install.Worker])
	if err != nil {
		return err
	}
	if installed.Versions[install.Worker] == rules.Target && address == recorded {
		return nil
	}
	api, err := controlPlaneVersion(ctx, address)
	if err != nil {
		return fmt.Errorf("check the control plane's version: %w", err)
	}
	return rules.CheckControlPlane(api, installed.Versions[install.Worker])
}

// registeredWorkers lists the workers of the control plane that runs with values.
func registeredWorkers(ctx context.Context, values map[string]any) ([]*clusterv1.Cluster, error) {
	hostname, _, err := unstructured.NestedString(values, "controlPlaneHostname")
	if err != nil {
		return nil, err
	}
	web, _, err := unstructured.NestedString(values, "api", "env", "WEB_URL")
	if err != nil {
		return nil, err
	}
	clients, err := session(ctx, hostname, web)
	if err != nil {
		return nil, err
	}
	listed, err := clients.ClusterAdmin.ListClusters(ctx, &clusterv1.ListClustersRequest{})
	if err != nil {
		return nil, fmt.Errorf("list the workers of %s: %w", hostname, err)
	}
	return listed.GetClusters(), nil
}

// session returns clients for the stored login when it is a login to the API at hostname. web is the dashboard's
// address.
func session(ctx context.Context, hostname, web string) (*rpc.Clients, error) {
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
	api := "https://" + hostname
	// A dashboard on the API's own hostname leaves the API its /api path.
	if address, parseErr := url.Parse(web); parseErr == nil && address.Hostname() == hostname {
		api += "/api"
	}
	return nil, fmt.Errorf("no session for %s; run\nlocoadm login --api %s --web %s\nand then this command again",
		hostname, api, cmp.Or(web, "DASHBOARD_URL"))
}

func controlPlaneVersion(ctx context.Context, address string) (string, error) {
	config, err := rpc.ForHost(address, "").Config.GetConfig(ctx, &configv1.GetConfigRequest{})
	if err != nil {
		return "", fmt.Errorf("read the version of %s: %w", address, err)
	}
	return config.GetApiVersion(), nil
}

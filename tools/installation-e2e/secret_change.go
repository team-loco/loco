package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"sigs.k8s.io/yaml"

	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	"github.com/team-loco/loco/internal/rpc"
)

var (
	errAPIEnvironment       = errors.New("the API environment Secret has no variables")
	errAPIEnvironmentUnread = errors.New("the running API does not use the changed environment")
	errChartRevisions       = errors.New("upgrade made unexpected Helm revisions")
)

const (
	// removedVariable is set in the fixture's api-env.yaml.
	removedVariable    = "ORG_LINKS"
	addedVariable      = "LOCO_API_TOKEN_MAX_LIFETIME"
	addedTokenLifetime = 1000 * time.Hour
	apiRestartTimeout  = time.Minute
)

// changeAPIEnvironment adds a variable to the API environment, removes another and upgrades with no other change.
// The running API must then use the new variable and the removed one's default. Only the control-plane chart gets a new
// Helm revision, and repeating the upgrade adds none.
func changeAPIEnvironment(ctx context.Context) error {
	client := rpc.ForHost(fixtureAPIURL, "").Config
	config, err := client.GetConfig(ctx, &configv1.GetConfigRequest{})
	if err != nil {
		return err
	}
	if len(config.GetOrgLinks()) == 0 {
		return errAPIEnvironment
	}
	if err = editAPIEnvironment(); err != nil {
		return err
	}
	want, err := chartRevisions(ctx)
	if err != nil {
		return err
	}
	revision, err := strconv.Atoi(want[controlPlaneRelease])
	if err != nil {
		return err
	}
	want[controlPlaneRelease] = strconv.Itoa(revision + 1)
	for range 2 {
		if err = upgradePlatform(ctx, installationDirectory()); err != nil {
			return err
		}
		got, listErr := chartRevisions(ctx)
		if listErr != nil {
			return listErr
		}
		if !maps.Equal(got, want) {
			return fmt.Errorf("%w: want %v, got %v", errChartRevisions, want, got)
		}
	}
	return waitAPIEnvironment(ctx, client)
}

// editAPIEnvironment adds a variable to the API environment's Secret file and removes another.
func editAPIEnvironment() error {
	path := filepath.Join(installationDirectory(), "secrets", "api-env.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var secret map[string]any
	if err = yaml.Unmarshal(data, &secret); err != nil {
		return err
	}
	variables, ok := secret["stringData"].(map[string]any)
	if !ok {
		return errAPIEnvironment
	}
	delete(variables, removedVariable)
	variables[addedVariable] = addedTokenLifetime.String()
	if data, err = yaml.Marshal(secret); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

// waitAPIEnvironment waits until the API reports the added variable and the removed one's default.
func waitAPIEnvironment(ctx context.Context, client configv1connect.ConfigServiceClient) error {
	ctx, cancel := context.WithTimeout(ctx, apiRestartTimeout)
	defer cancel()
	for {
		config, err := client.GetConfig(ctx, &configv1.GetConfigRequest{})
		added := config.GetApiTokenMaxLifetimeSeconds() == int64(addedTokenLifetime.Seconds())
		removed := len(config.GetOrgLinks()) == 0
		if added && removed {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(errAPIEnvironmentUnread, err)
		case <-time.After(time.Second):
		}
	}
}

// chartRevisions returns the newest Helm revision of every release on the cluster.
func chartRevisions(ctx context.Context) (map[string]string, error) {
	output, err := command(ctx, "", nil, helmExecutable, "list", "--all-namespaces", "-o", "json")
	if err != nil {
		return nil, err
	}
	var releases []struct {
		Name     string `json:"name"`
		Revision string `json:"revision"`
	}
	if err = json.Unmarshal(output, &releases); err != nil {
		return nil, err
	}
	revisions := map[string]string{}
	for _, release := range releases {
		revisions[release.Name] = release.Revision
	}
	return revisions, nil
}

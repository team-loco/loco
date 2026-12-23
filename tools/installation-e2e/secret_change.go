package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"sigs.k8s.io/yaml"

	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/rpc"
)

var (
	errAPIEnvironment       = errors.New("the API environment Secret has no variables")
	errAPIEnvironmentUnread = errors.New("the running API does not use the changed environment")
)

const (
	// removedVariable is set in the fixture's api.env.
	removedVariable    = "ORG_LINKS"
	addedVariable      = "LOCO_API_TOKEN_MAX_LIFETIME"
	addedTokenLifetime = 1000 * time.Hour
	apiRestartTimeout  = time.Minute
)

// changeAPIEnvironment adds a variable to the API environment, removes another and upgrades with no other change.
// The running API must then use the new variable and the removed one's default.
func changeAPIEnvironment(ctx context.Context) error {
	client := rpc.ForHost(fixtureAPIURL, "").Config
	config, err := client.GetConfig(ctx, &configv1.GetConfigRequest{})
	if err != nil {
		return err
	}
	if len(config.GetOrgLinks()) == 0 {
		return errAPIEnvironment
	}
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
	if err = os.WriteFile(path, data, 0600); err != nil {
		return err
	}
	if err = upgradePlatform(ctx, installationDirectory()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, apiRestartTimeout)
	defer cancel()
	for {
		config, err = client.GetConfig(ctx, &configv1.GetConfigRequest{})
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

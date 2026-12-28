package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/team-loco/loco/internal/platformrelease"
	"github.com/team-loco/loco/internal/workloadplatform"
	"github.com/team-loco/loco/tools/internal/chartvalues"
	"github.com/team-loco/loco/tools/internal/devicelogin"
)

// localIdentity names the worker and the directory its cluster is installed from.
const localIdentity = "local"

func (cfg config) install(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(cfg.kubeconfig()), 0700); err != nil {
		return err
	}
	if err := cfg.cluster(ctx); err != nil {
		return err
	}
	if err := cfg.registryConfig(); err != nil {
		return err
	}
	if err := cfg.compose(ctx, "up", "--detach", "--wait"); err != nil {
		return err
	}
	for _, setup := range []func(context.Context) error{cfg.registryHosts, cfg.gatewayDNS, cfg.gatewayServices} {
		if err := setup(ctx); err != nil {
			return err
		}
	}
	return cfg.deploy(ctx)
}

// deploy publishes the checkout to the local registry and installs it with locoadm, or upgrades an installed platform
// to it. An upgrade changes only the charts whose content, values or Secrets differ.
func (cfg config) deploy(ctx context.Context) error {
	if _, err := command(
		ctx, nil, nil, "go", "-C", "cmd", "build", "-o", "../bin/", "./loco", "./locoadm",
	); err != nil {
		return err
	}
	release, err := command(
		ctx,
		nil,
		nil,
		"mise",
		"run",
		"--quiet",
		"release:local", "--cache", filepath.Join(cfg.State, "images.json"),
		"--repository",
		"team-loco/loco",
		"--push",
		"localhost:"+cfg.RegistryPort,
		"--address",
		"registry."+cfg.Domain+":"+cfg.RegistryPort,
		"--username",
		"builder",
		"--password",
		"loco-dev-builder",
	)
	if err != nil {
		return err
	}
	releaseFile := filepath.Join(cfg.State, "release.json")
	if err = os.WriteFile(releaseFile, release, 0600); err != nil {
		return err
	}
	directory, err := cfg.settings(ctx)
	if err != nil {
		return err
	}
	installed, err := cfg.kubectl(ctx, "-n", "loco-system", "get", "secrets", "-o", "name",
		"-l", "owner=helm,status=deployed,name="+platformrelease.Worker)
	if err != nil {
		return err
	}
	operation, option := "install", "--device"
	if len(installed) > 0 {
		operation, option = "upgrade", "--allow-unknown-version"
	}
	apply := exec.CommandContext(ctx, "bin/locoadm", operation, directory,
		"--release", releaseFile, "--kube-context", "kind-"+cfg.Cluster, option)
	apply.Env = append(os.Environ(), cfg.cliEnv()...)
	apply.Stderr = os.Stderr
	if err = devicelogin.Run(ctx, apply, os.Stderr, cfg.approve); err != nil {
		return err
	}
	return cfg.waitRunning(ctx)
}

// approve signs in to the development identity provider and approves a device code with that identity.
func (cfg config) approve(ctx context.Context, code string) error {
	identity := devicelogin.Identity{
		Issuer:   "http://dex." + cfg.Domain + ":" + cfg.DexPort + "/dex",
		ClientID: "loco",
		Email:    "dev@loco.test",
		Password: "loco-dev",
	}
	token, err := identity.Token(ctx)
	if err != nil {
		return err
	}
	return devicelogin.Approve(ctx, cfg.apiURL(), token, code)
}

// settings returns the directory locoadm installs from. locoadm init writes it once, so its generated credentials
// persist; the files and values under dev/values overwrite theirs on every call.
func (cfg config) settings(ctx context.Context) (string, error) {
	cfg, err := cfg.inspected(ctx)
	if err != nil {
		return "", err
	}
	output := filepath.Join(cfg.State, "config")
	if _, err = os.Stat(output); os.IsNotExist(err) {
		if _, err = cfg.locoadm(
			ctx, "init", "--single-cluster", "--name", localIdentity, "--output", output,
		); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	directory := filepath.Join(output, localIdentity)
	for _, file := range []string{"api-env.yaml", "registry.yaml"} {
		if err := cfg.render("dev/values/"+file, filepath.Join(directory, "secrets", file)); err != nil {
			return "", err
		}
	}
	for _, release := range []string{platformrelease.ControlPlane, platformrelease.Worker} {
		overrides := filepath.Join(cfg.State, release+"-overrides.yaml")
		if err := cfg.render("dev/values/"+release+".yaml", overrides); err != nil {
			return "", err
		}
		data, err := os.ReadFile(overrides)
		if err != nil {
			return "", err
		}
		if err = chartvalues.Merge(filepath.Join(directory, release+".yaml"), data); err != nil {
			return "", err
		}
	}
	return directory, nil
}

// inspected returns cfg with the fields that the templates under dev/values read from the running stack.
func (cfg config) inspected(ctx context.Context) (config, error) {
	registry := "registry." + cfg.Domain + ":" + cfg.RegistryPort
	egress, err := command(
		ctx,
		nil,
		[]string{
			"LOCO_REGISTRY_HOST=" + registry,
			"LOCO_SOURCE_BUCKET_ENDPOINT=http://s3." + cfg.Domain + ":" + cfg.S3Port,
		},
		"mise",
		"run",
		"cluster:build-egress",
	)
	if err != nil {
		return config{}, err
	}
	cfg.PrivateEgress = strings.TrimSpace(string(egress))
	auth := func(user, password string) (string, error) {
		data, marshalErr := json.Marshal(map[string]any{"auths": map[string]any{
			registry: map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(user + ":" + password))},
		}})
		return string(data), marshalErr
	}
	if cfg.PushAuth, err = auth("builder", "loco-dev-builder"); err != nil {
		return config{}, err
	}
	if cfg.PullAuth, err = auth("nodes", "loco-dev-nodes"); err != nil {
		return config{}, err
	}
	nodeInfo, err := cfg.kubectl(ctx, "get", "node", cfg.Cluster+"-control-plane", "-o",
		`jsonpath={.status.nodeInfo.operatingSystem}/{.status.nodeInfo.architecture}`)
	if err != nil {
		return config{}, err
	}
	cfg.Platform, err = workloadplatform.Parse(strings.TrimSpace(string(nodeInfo)))
	return cfg, err
}

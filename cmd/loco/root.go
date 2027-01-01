package main

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/groupcmd"
	"github.com/team-loco/loco/cmd/internal/keychain"
	"github.com/team-loco/loco/cmd/internal/session"
	"github.com/team-loco/loco/cmd/internal/update"
	"github.com/team-loco/loco/cmd/loco/audit"
	"github.com/team-loco/loco/cmd/loco/bucket"
	"github.com/team-loco/loco/cmd/loco/config"
	"github.com/team-loco/loco/cmd/loco/environment"
	"github.com/team-loco/loco/cmd/loco/event"
	"github.com/team-loco/loco/cmd/loco/infra"
	"github.com/team-loco/loco/cmd/loco/metrics"
	"github.com/team-loco/loco/cmd/loco/org"
	"github.com/team-loco/loco/cmd/loco/resource"
	"github.com/team-loco/loco/cmd/loco/secret"
	"github.com/team-loco/loco/cmd/loco/token"
	"github.com/team-loco/loco/cmd/loco/trace"
	"github.com/team-loco/loco/cmd/loco/volume"
	"github.com/team-loco/loco/cmd/loco/webhook"
	"github.com/team-loco/loco/cmd/loco/workspace"
	"gopkg.in/natefinch/lumberjack.v2"
)

type Env struct {
	Tokens func() (keychain.TokenStore, error)

	versionCheck *versionCheck
}

func NewEnv() Env {
	return Env{Tokens: keychain.ForCurrentUser, versionCheck: &versionCheck{}}
}

func NewRootCmd(env Env) *cobra.Command {
	var startTime time.Time
	root := &cobra.Command{
		Use:   "loco",
		Short: "The CLI for managing loco deployments",
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			startTime = time.Now()
			if err := initLogger(cmd); err != nil {
				return fmt.Errorf("failed to initialize logger: %w", err)
			}
			env.versionCheck.start(cmd)
			return nil
		},
		PersistentPostRun: func(cmd *cobra.Command, _ []string) {
			slog.Info(
				"command finished",
				"command", cmd.Name(),
				"duration", time.Since(startTime),
			)
		},
	}

	updateCmd := update.Command("loco")
	updateCmd.Annotations = map[string]string{skipVersionCheckKey: "true"}
	root.AddCommand(newLoginCmd(env),
		newLogoutCmd(env),
		newUseCmd(),
		newWhoAmICmd(env),
		newWebCmd(),
		newVersionCmd(),
		updateCmd,
		config.BuildConfigCmd(),
	)

	root.AddCommand(infra.BuildDeployCmd())
	root.AddCommand(resource.BuildResourceCmd())
	root.AddCommand(bucket.BuildBucketCmd())
	root.AddCommand(volume.BuildVolumeCmd())
	root.AddCommand(resource.BuildBuildCmd())
	root.AddCommand(resource.BuildDeploymentCmd())
	root.AddCommand(environment.BuildEnvironmentCmd())
	root.AddCommand(infra.BuildPreviewCmd())
	root.AddCommand(resource.BuildLogsCmd())
	root.AddCommand(metrics.BuildMetricsCmd())
	root.AddCommand(trace.BuildTraceCmd())
	root.AddCommand(event.BuildEventCmd())
	root.AddCommand(secret.BuildSecretCmd())
	root.AddCommand(audit.BuildAuditCmd())
	root.AddCommand(org.BuildOrgCmd())
	root.AddCommand(workspace.BuildWorkspaceCmd())
	root.AddCommand(token.BuildTokenCmd())
	root.AddCommand(webhook.BuildWebhookCmd())
	root.AddCommand(infra.BuildInfraCmd(), infra.BuildRegionCmd())
	groupcmd.RejectUnknown(root)
	return root
}

func initLogger(cmd *cobra.Command) error {
	logsDir, err := session.Dir()
	if err != nil {
		return err
	}
	logsPath := filepath.Join(logsDir, "loco.log")

	output := &lumberjack.Logger{
		Filename:   logsPath,
		MaxSize:    2, // megabytes
		MaxBackups: 0,
		MaxAge:     30, // days
		Compress:   false,
	}

	logger := slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))
	slog.SetDefault(logger)
	slog.Info(
		"new run",
		"version", cmd.Root().Version,
		"command", cmd.CommandPath(),
	)
	return nil
}

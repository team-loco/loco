package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/login"
	"github.com/team-loco/loco/cmd/internal/session"
)

func newWebCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "web",
		Short: "Open the dashboard in your browser",
		Long:  "Print the current workspace's dashboard URL and open it in your browser.",
		Args:  cobra.NoArgs,
		RunE:  webCmdFunc,
	}
	cmd.Flags().String("web-host", "", "Web UI URL")
	return cmd
}

func webCmdFunc(cmd *cobra.Command, _ []string) error {
	webHost, err := host.GetWebHost(cmd)
	if err != nil {
		return err
	}
	cfg, err := session.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	url := webHost + dashboardPath(cfg.Organization.ID, cfg.Workspace.ID)
	fmt.Fprintln(cmd.OutOrStdout(), url)
	return login.OpenBrowser(cmd.Context(), url)
}

func dashboardPath(orgID, workspaceID string) string {
	if orgID == "" || workspaceID == "" {
		return "/dashboard"
	}
	return fmt.Sprintf("/org/%s/wks/%s/dashboard", orgID, workspaceID)
}

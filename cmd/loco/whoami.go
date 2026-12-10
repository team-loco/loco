package main

import (
	"fmt"

	"github.com/team-loco/loco/cmd/internal/auth"
	"github.com/team-loco/loco/cmd/internal/host"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/session"
	"github.com/team-loco/loco/cmd/internal/ui"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	"github.com/team-loco/loco/internal/rpc"
)

func newWhoAmICmd(env Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "whoami",
		Short: "displays information on the logged in user",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			asJSON, err := cmdutil.JSONOutput(cmd)
			if err != nil {
				return err
			}

			host, err := host.GetHost(cmd)
			if err != nil {
				return err
			}

			cfg, err := session.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			store, err := env.Tokens()
			if err != nil {
				return err
			}

			t, err := auth.FreshToken(ctx, host, store)
			if err != nil {
				return err
			}

			resp, err := rpc.ForHost(host, t.Token).User.WhoAmI(ctx, &userv1.WhoAmIRequest{})
			if err != nil {
				return fmt.Errorf("failed to get user info: %w", err)
			}

			if asJSON {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			card := renderCardString(resp.GetUser(), cfg.Organization.Name, cfg.Workspace.Name)
			out := cmd.OutOrStdout()
			_, err = lipgloss.Fprintln(out, card)
			return err
		},
	}
	cmd.Flags().String("host", "", "Set the host URL")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func renderCardString(usr *userv1.User, currentOrg, currentWorkspace string) string {
	borderColor := ui.Accent
	labelColor := ui.Fg3
	valueColor := ui.Fg

	greeting := lipgloss.NewStyle().
		Bold(true).
		Foreground(borderColor).
		Align(lipgloss.Center).
		Render(fmt.Sprintf("👋  Hi, %s!", usr.GetName()))

	labelStyle := lipgloss.NewStyle().
		Foreground(labelColor).
		Bold(true)

	valueStyle := lipgloss.NewStyle().
		Foreground(valueColor)

	row := func(label, value string) string {
		return lipgloss.JoinHorizontal(
			lipgloss.Top,
			labelStyle.Render(label+": "),
			valueStyle.Render(value),
		)
	}

	rows := []string{
		row("Email", usr.GetEmail()),
		row("Context", fmt.Sprintf("%s/%s", currentOrg, currentWorkspace)),
	}

	body := lipgloss.JoinVertical(lipgloss.Left, rows...)

	content := lipgloss.JoinVertical(
		lipgloss.Left,
		greeting,
		"",
		body,
	)

	cardStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(1, 5).
		MaxWidth(200).
		Align(lipgloss.Left)

	return cardStyle.Render(content)
}

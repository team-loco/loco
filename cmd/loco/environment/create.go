package environment

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

func newCreateCmd() *cobra.Command {
	var slug, description string
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an environment",
		Long: `Create an environment in the workspace. The name is the label the dashboard shows, 1 to 63
characters and unique in the workspace. The slug, a DNS label that never changes, is what --env and
LOCO_ENV take; it is derived from the name unless --slug is given.`,
		Example: `  loco environment create staging
  loco env create "QA" --slug qa --description "Release candidates"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			req := &environmentv1.CreateEnvironmentRequest{WorkspaceId: t.WorkspaceID, Name: args[0]}
			if description != "" {
				req.Description = &description
			}
			if slug != "" {
				req.Slug = &slug
			}
			resp, err := t.Clients.Environment.CreateEnvironment(ctx, req)
			if err != nil {
				return fmt.Errorf("create environment %q: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(
				cmd.OutOrStdout(), "Environment %q created (ID: %s)\n", args[0], resp.GetEnvironmentId(),
			)
			return err
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmd.Flags().StringVar(&slug, "slug", "", "The environment's key, a DNS label (default: derived from the name)")
	cmd.Flags().StringVar(&description, "description", "", "Environment description")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

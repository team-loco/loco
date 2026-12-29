package resource

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/login"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newOpenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "open <name>",
		Short: "Open a service's public URL in your browser",
		Long: `Print a service's public URL in one environment and open it in your browser.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.

Examples:
  loco resource open web
  loco r open web --env staging`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			target, err = target.WithEnvironment(ctx, cmd, false)
			if err != nil {
				return err
			}
			resource, err := target.Service(ctx, args[0])
			if err != nil {
				return err
			}
			url := publicURL(resource, target.Environment.GetId())
			if url == "" {
				return fmt.Errorf("%s has no public URL in %s", args[0], target.Environment.GetSlug())
			}
			fmt.Fprintln(cmd.OutOrStdout(), url)
			return login.OpenBrowser(ctx, url)
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	return cmd
}

// publicURL returns the address of the resource's first domain in the environment, or "" when it has none.
func publicURL(resource *resourcev1.Resource, environmentID string) string {
	for _, domain := range resource.GetDomains() {
		if domain.GetEnvironmentId() == environmentID {
			if address := domain.GetBucketAddress(); address != nil {
				return address.GetUrl()
			}
			return "https://" + domain.GetDomain()
		}
	}
	return ""
}

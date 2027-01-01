package infra

import (
	"errors"
	"fmt"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/gitsource"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	previewv1 "github.com/team-loco/loco/gen/go/loco/preview/v1"
)

var (
	errNoRef            = errors.New("the directory is not on a branch; pass --ref")
	errRefNotCheckedOut = errors.New("check out the ref before deploying its preview")
)

// BuildPreviewCmd creates the "preview" parent command.
func BuildPreviewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "preview",
		Short: "Manage preview environments",
		Long: `Manage preview environments: copies of the environment loco.yaml's previews block
names as base, each deployed from one branch and deleted when it expires.

Docs: https://docs.loco.build/deployment/previews/`,
	}
	cmd.AddCommand(newPreviewDeployCmd(), newPreviewListCmd(), newPreviewExtendCmd(), newPreviewDeleteCmd())
	return cmd
}

func newPreviewDeployCmd() *cobra.Command {
	cmd := BuildDeployCmd()
	cmd.Use = "deploy [service...]"
	cmd.Short = "Deploy the current branch to its preview environment"
	cmd.Long = `Deploy the current branch to its preview environment, creating it on first use.

The preview copies the secrets loco.yaml's previews block lists from its base
environment, again on every deploy, and expires ttlHours after the deploy. Its
services resolve the preview override of loco.yaml's environments, and each
domain becomes the preview's: storefront.example.com becomes
storefront-ref-<hash>.example.com. The flags are loco deploy's.

Examples:
  loco preview deploy
  loco preview deploy --ref feature/checkout --yes`
	cmd.Flags().String("ref", "",
		"Branch or tag the preview deploys, for a checkout on no branch (default: the current branch)")
	if err := cmd.Flags().MarkHidden("env"); err != nil {
		panic(err)
	}
	cmd.RunE = func(cmd *cobra.Command, names []string) error {
		ctx := cmd.Context()
		filePath, err := cmd.Flags().GetString("file")
		if err != nil {
			return fmt.Errorf("error reading file flag: %w", err)
		}
		ref, err := cmd.Flags().GetString("ref")
		if err != nil {
			return fmt.Errorf("error reading ref flag: %w", err)
		}
		commit, err := gitsource.Read(ctx, filepath.Dir(filePath))
		if err != nil {
			return err
		}
		// The deploy builds the checkout, so a preview named for another branch would run this one's code.
		switch {
		case ref == "":
			if ref = commit.Branch; ref == "" {
				return errNoRef
			}
		case commit.Branch != "" && ref != commit.Branch:
			return fmt.Errorf("%w: --ref is %s, the checkout is on %s", errRefNotCheckedOut, ref, commit.Branch)
		}
		_, data, err := loadLocoFile(filePath)
		if err != nil {
			return err
		}
		t, err := cmdutil.ResolveTarget(ctx, cmd)
		if err != nil {
			return err
		}
		created, err := t.Clients.Preview.CreatePreview(ctx, &previewv1.CreatePreviewRequest{
			WorkspaceId: t.WorkspaceID, File: data, Ref: ref,
		})
		if err != nil {
			return fmt.Errorf("create the preview of %s: %w", ref, err)
		}
		preview := created.GetPreview()
		fmt.Fprintf(cmd.OutOrStdout(), "Preview %s of %s expires %s.\n",
			preview.GetSlug(), ref, preview.GetExpiresAt().AsTime().Local().Format(time.DateTime))
		if err = cmd.Flags().Set("env", preview.GetEnvironmentId()); err != nil {
			return fmt.Errorf("select the preview: %w", err)
		}
		return runDeploy(cmd, names)
	}
	return cmd
}

func newPreviewListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the workspace's preview environments",
		Example: `  loco preview list
  loco preview list -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resp, err := t.Clients.Preview.ListPreviews(ctx, &previewv1.ListPreviewsRequest{WorkspaceId: t.WorkspaceID})
			if err != nil {
				return fmt.Errorf("list previews: %w", err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			if len(resp.GetPreviews()) == 0 {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "The workspace has no previews.")
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tREF\tBASE\tEXPIRES")
			for _, preview := range resp.GetPreviews() {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", preview.GetSlug(), preview.GetRef(), preview.GetBaseSlug(),
					preview.GetExpiresAt().AsTime().Local().Format(time.DateTime))
			}
			return w.Flush()
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func newPreviewExtendCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "extend <name>",
		Short: "Keep a preview environment longer",
		Long: `Move a preview's expiry to --hours from now, unless it is already later.

Examples:
  loco preview extend ref-1a2b3c --hours 48`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			hours, err := cmd.Flags().GetInt32("hours")
			if err != nil {
				return fmt.Errorf("error reading hours flag: %w", err)
			}
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			env, err := findPreview(cmd, t, args[0])
			if err != nil {
				return err
			}
			resp, err := t.Clients.Preview.ExtendPreview(ctx, &previewv1.ExtendPreviewRequest{
				EnvironmentId: env.GetId(), Hours: hours,
			})
			if err != nil {
				return fmt.Errorf("extend preview %s: %w", env.GetSlug(), err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Preview %s expires %s.\n", env.GetSlug(),
				resp.GetPreview().GetExpiresAt().AsTime().Local().Format(time.DateTime))
			return err
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmd.Flags().Int32("hours", 0, "Hours from now the preview expires, from 1 to 720")
	if err := cmd.MarkFlagRequired("hours"); err != nil {
		panic(err)
	}
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func newPreviewDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a preview environment now",
		Long: `Delete a preview environment with everything it runs: its deployments, domains,
secrets, volumes and the objects of its buckets. This cannot be undone.

Examples:
  loco preview delete ref-1a2b3c --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			env, err := findPreview(cmd, t, args[0])
			if err != nil {
				return err
			}
			confirmed, err := cmdutil.Confirm(cmd, fmt.Sprintf(
				"Delete preview %s with its deployments, secrets, volumes and bucket objects? It cannot be undone.",
				env.GetSlug(),
			))
			if err != nil || !confirmed {
				return err
			}
			resp, err := t.Clients.Environment.DeleteEnvironment(ctx, &environmentv1.DeleteEnvironmentRequest{
				EnvironmentId: env.GetId(),
			})
			if err != nil {
				return fmt.Errorf("delete preview %s: %w", env.GetSlug(), err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Preview %s deleted.\n", env.GetSlug())
			return err
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

// findPreview returns the workspace's preview environment whose slug or ID is ref.
func findPreview(cmd *cobra.Command, t cmdutil.Target, ref string) (*environmentv1.Environment, error) {
	list, err := t.Clients.Environment.ListEnvironments(cmd.Context(), &environmentv1.ListEnvironmentsRequest{
		WorkspaceId: t.WorkspaceID, IncludePreviews: true,
	})
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	for _, env := range list.GetEnvironments() {
		isPreview := env.GetKind() == environmentv1.EnvironmentKind_ENVIRONMENT_KIND_PREVIEW
		named := env.GetSlug() == ref || env.GetId() == ref
		if isPreview && named {
			return env, nil
		}
	}
	return nil, fmt.Errorf("preview %q not found; loco preview list shows the workspace's previews", ref)
}

package volume

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newDeleteCmd() *cobra.Command {
	var immediately bool
	cmd := &cobra.Command{
		Use:   "delete <volume>",
		Short: "Delete a volume",
		Long: `Delete a volume in one environment. Loco refuses while a service or job uses it.

Loco keeps the files of a deleted volume for a while, and loco volume restore brings them back until
then. The command says how long before it asks for confirmation. In a preview environment the files are
deleted at once.

--now deletes the files of a volume that is already being deleted; they cannot be recovered.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco volume delete pgdata
  loco volume delete pgdata --now --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			t, err := resolveVolume(cmd, name)
			if err != nil {
				return err
			}
			environment := t.Environment.GetSlug()
			question, err := deleteQuestion(cmd, t, name, immediately)
			if err != nil {
				return err
			}
			confirmed, err := cmdutil.Confirm(cmd, question)
			if err != nil || !confirmed {
				return err
			}
			resp, err := t.Clients.Resource.DeleteVolume(cmd.Context(), &resourcev1.DeleteVolumeRequest{
				ResourceId: t.id, EnvironmentId: t.Environment.GetId(), ConfirmSlug: name, SkipRetention: immediately,
			})
			if err != nil {
				return fmt.Errorf("delete volume %s: %w", name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			if resp.GetDeleteAfter() == nil {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "Deleted volume %s and its files in %s.\n", name, environment)
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(),
				"Deleted volume %s in %s. Loco keeps its files until %s; loco volume restore %s brings them back.\n",
				name, environment, resp.GetDeleteAfter().AsTime().UTC().Format(time.RFC3339), name)
			return err
		},
	}
	addTargetFlags(cmd)
	cmd.Flags().BoolVar(&immediately, "now", false, "Delete the files of a volume that is already being deleted")
	cmd.Flags().BoolP("yes", "y", false, "Delete without asking for confirmation")
	return cmd
}

// deleteQuestion asks to confirm the delete and says what happens to the files.
func deleteQuestion(cmd *cobra.Command, t volumeTarget, name string, immediately bool) (string, error) {
	environment := t.Environment.GetSlug()
	if immediately || t.Environment.GetKind() == environmentv1.EnvironmentKind_ENVIRONMENT_KIND_PREVIEW {
		return fmt.Sprintf(
			"Delete every file on volume %s in %s now? They cannot be recovered.", name, environment,
		), nil
	}
	config, err := t.Clients.Config.GetConfig(cmd.Context(), &configv1.GetConfigRequest{})
	if err != nil {
		return "", fmt.Errorf("read how long Loco keeps a deleted volume: %w", err)
	}
	return fmt.Sprintf(
		"Delete volume %s in %s? Loco keeps its files for %d hours, and loco volume restore %s brings them back until then.",
		name,
		environment,
		int(config.GetVolumeRetention().AsDuration().Hours()),
		name,
	), nil
}

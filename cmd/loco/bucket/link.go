package bucket

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
)

func newLinkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "link <bucket> <object>",
		Short: "Print a link that downloads an object",
		Long: `Print a link that downloads one object until it expires. Anyone with the link can download the
object without keys or a Loco account.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco bucket link uploads photos/cat.png
  loco bucket link uploads photos/cat.png -o json`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, key := args[0], args[1]
			t, err := resolveBucket(cmd, name)
			if err != nil {
				return err
			}
			link, err := t.objectURL(cmd, key)
			if err != nil {
				return fmt.Errorf("link to %s in %s: %w", printable(key), name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), link)
			}
			if _, err = fmt.Fprintln(cmd.OutOrStdout(), link.GetUrl()); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.ErrOrStderr(),
				"The link works until %s.\n", link.GetExpiresAt().AsTime().UTC().Format(time.RFC3339))
			return err
		},
	}
	addTargetFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

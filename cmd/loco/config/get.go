package config

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/session"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
)

func buildGetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "get <key>",
		Short:   "Get a configuration value",
		Args:    cobra.ExactArgs(1),
		Example: `  loco config get locoHost`,
		RunE: func(cmd *cobra.Command, args []string) error {
			key := args[0]

			cfg, err := session.Load()
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			k, err := lookupKey(key)
			if err != nil {
				return err
			}
			if cmdutil.JSONOutput(cmd) {
				return writeJSON(cmd, map[string]any{key: k.effective(cfg)})
			}
			if v := *k.field(cfg); v != "" {
				fmt.Println(v)
			} else {
				fmt.Println("(not set, default: " + k.def + ")")
			}

			return nil
		},
	}
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

package config

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/session"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
)

func buildSetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "set <key> <value>",
		Short:   "Set a configuration value",
		Args:    cobra.ExactArgs(2),
		Example: `  loco config set locoHost https://loco.example.com`,
		RunE: func(cmd *cobra.Command, args []string) error {
			asJSON, err := cmdutil.JSONOutput(cmd)
			if err != nil {
				return err
			}
			key, value := args[0], args[1]

			cfg, err := session.Load()
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			k, err := lookupKey(key)
			if err != nil {
				return err
			}
			if _, err := host.ParseURL(key, value); err != nil {
				return err
			}
			*k.field(cfg) = value

			if err := cfg.Save(); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}

			if asJSON {
				return writeJSON(cmd, map[string]any{key: value})
			}
			fmt.Printf("%s = %s\n", key, value)
			return nil
		},
	}
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

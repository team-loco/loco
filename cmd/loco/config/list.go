package config

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/session"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
)

func buildListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List all configuration values",
		Args:    cobra.NoArgs,
		Example: `  loco config list`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := session.Load()
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			if cmdutil.JSONOutput(cmd) {
				values := make(map[string]any, len(configKeys))
				for _, k := range configKeys {
					values[k.name] = k.effective(cfg)
				}
				return writeJSON(cmd, values)
			}
			for _, k := range configKeys {
				v := *k.field(cfg)
				if v == "" {
					v = k.def + " (default)"
				}
				fmt.Printf("%-8s = %s\n", k.name, v)
			}

			return nil
		},
	}
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

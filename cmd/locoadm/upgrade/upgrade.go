// Package upgrade moves an installed Loco to another version or to changed settings.
package upgrade

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/install"
)

func Command() *cobra.Command {
	var kubeContext, releaseFile string
	var allowUnknown bool
	command := &cobra.Command{
		Use:   "upgrade [<dir>]",
		Short: "Upgrade Loco on a cluster to this locoadm's version",
		Long: "Upgrade Loco on a cluster to this locoadm's version, with the settings it was installed with.\n" +
			"With a directory, its settings replace the installed ones, also at the version already installed.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cluster, err := install.Connect(kubeContext)
			if err != nil {
				return err
			}
			// The Lease also covers reading what is installed, which another run could change until then.
			return cluster.Hold(cmd.Context(), cmd.OutOrStdout(), func(ctx context.Context) error {
				cmd.SetContext(ctx)
				installed, err := cluster.Installation(cmd.Context())
				if err != nil {
					return err
				}
				directory := install.Directory{Values: installed.Values}
				var missing []string
				if len(args) == 1 {
					if directory, missing, err = installed.With(args[0]); err != nil {
						return err
					}
				}
				release, err := install.LoadRelease(cmd.Context(), cmd.Root().Version, releaseFile)
				if err != nil {
					return err
				}
				rules := install.Versions{Target: release.Version, AllowUnknown: allowUnknown}
				if err = checkVersions(cmd.Context(), rules, installed, directory.Values); err != nil {
					return err
				}
				if err = run(cmd, cluster, directory, release); err != nil {
					return err
				}
				for _, chart := range missing {
					fmt.Fprintf(cmd.OutOrStdout(), "%s is not installed; to add it, run\n"+
						"locoadm install %s --kube-context %s\n", chart, args[0], kubeContext)
				}
				return nil
			})
		},
	}
	command.Flags().StringVar(&kubeContext, "kube-context", "", "Kubernetes context of the cluster to upgrade")
	command.Flags().StringVar(&releaseFile, "release", "", "Local release.json to upgrade to")
	command.Flags().BoolVar(&allowUnknown, install.AllowUnknownVersionFlag, false,
		"Upgrade even when a version is not X.Y.Z and cannot be compared")
	if err := command.MarkFlagRequired("kube-context"); err != nil {
		panic(err)
	}
	return command
}

func run(
	cmd *cobra.Command, cluster *install.Cluster, directory install.Directory, release install.Release,
) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	if err := cluster.Check(ctx, directory, release); err != nil {
		return err
	}
	changed, err := cluster.ChangedSecrets(ctx, directory)
	if err != nil {
		return err
	}
	if err = cluster.CheckReplaceable(ctx, changed); err != nil {
		return err
	}
	if len(changed) > 0 {
		fmt.Fprintln(out, "Updating Secrets:", strings.Join(changed, ", "))
	}
	if err = cluster.ApplyObjects(ctx, directory); err != nil {
		return err
	}
	if err = cluster.ApplyCRDs(ctx, release); err != nil {
		return err
	}
	var upgraded []string
	for _, step := range install.Steps() {
		if !step.Enabled(directory) {
			continue
		}
		before := upgraded
		if err = cluster.Apply(ctx, step, directory.Values[step.Release], release, func() {
			fmt.Fprintln(out, "Upgrading", step.Release)
			upgraded = append(upgraded, step.Release)
		}); err != nil {
			return stopped(before, release, err)
		}
	}
	_, err = fmt.Fprintf(out, "Loco %s is installed\n", release.Version)
	return err
}

// stopped says where a failed upgrade leaves the cluster; cause names the chart and its state.
func stopped(upgraded []string, release install.Release, cause error) error {
	kept := ""
	if len(upgraded) > 0 {
		kept = fmt.Sprintf(
			"Upgraded before it and left on Loco %s: %s\n",
			release.Version,
			strings.Join(upgraded, ", "),
		)
	}
	return fmt.Errorf("%w\n%sFix the cause, then run the same command again", cause, kept)
}

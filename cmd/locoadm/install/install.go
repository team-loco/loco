package install

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/install"
	"github.com/team-loco/loco/cmd/internal/login"
)

func Command() *cobra.Command {
	var kubeContext, name, releaseFile string
	command := &cobra.Command{
		Use:   "install <dir>",
		Short: "Install Loco on a cluster from a directory locoadm init wrote",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			directory, err := install.ReadDirectory(args[0])
			if err != nil {
				return err
			}
			release, err := install.LoadRelease(cmd.Context(), cmd.Root().Version, releaseFile)
			if err != nil {
				return err
			}
			cluster, err := install.Connect(kubeContext)
			if err != nil {
				return err
			}
			return cluster.Hold(cmd.Context(), cmd.OutOrStdout(), func(ctx context.Context) error {
				cmd.SetContext(ctx)
				return run(cmd, cluster, directory, release, cmp.Or(name, directory.Name))
			})
		},
	}
	command.Flags().StringVar(&kubeContext, "kube-context", "", "Kubernetes context of the cluster to install on")
	command.Flags().StringVar(&name, "name", "", "Worker cluster name; defaults to the directory's name")
	command.Flags().StringVar(&releaseFile, "release", "", "Local release.json to install")
	login.AddFlags(command)
	if err := command.MarkFlagRequired("kube-context"); err != nil {
		panic(err)
	}
	return command
}

func run(
	cmd *cobra.Command,
	cluster *install.Cluster,
	directory install.Directory,
	release install.Release,
	name string,
) error {
	ctx := cmd.Context()
	if err := cluster.CheckVersion(release); err != nil {
		return err
	}
	if err := cluster.Check(ctx, directory, release); err != nil {
		return err
	}
	changed, err := cluster.CheckSecrets(ctx, directory)
	if err != nil {
		return err
	}
	if len(changed) > 0 {
		if _, err = fmt.Fprintln(cmd.OutOrStdout(), "Updating Secrets:", strings.Join(changed, ", ")); err != nil {
			return err
		}
	}
	if err = checkWorker(cmd, cluster, directory, name); err != nil {
		return err
	}
	if err = cluster.CheckNodes(ctx, directory, func(message string) {
		fmt.Fprintln(cmd.OutOrStdout(), message)
	}); err != nil {
		return err
	}
	if err = cluster.ApplyObjects(ctx, directory); err != nil {
		return err
	}
	if err = cluster.ApplyCRDs(ctx, release); err != nil {
		return err
	}
	for _, step := range install.Steps() {
		if !step.Enabled(directory) {
			continue
		}
		if step.Release == install.Worker {
			if err = prepareWorker(cmd, cluster, directory, name); err != nil {
				return err
			}
		}
		if err = cluster.Apply(ctx, step, directory.Values[step.Release], release, func() {
			fmt.Fprintln(cmd.OutOrStdout(), "Installing", step.Release)
		}); err != nil {
			return err
		}
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Loco %s is installed\n", release.Version)
	return showRecords(cmd, cluster, directory, recordsTimeout)
}

func prepareWorker(cmd *cobra.Command, cluster *install.Cluster, directory install.Directory, name string) error {
	if _, singleCluster := directory.Values[install.ControlPlane]; singleCluster {
		if err := awaitControlPlane(cmd, cluster, directory); err != nil {
			return err
		}
	}
	return registerWorker(cmd, cluster, directory, name)
}

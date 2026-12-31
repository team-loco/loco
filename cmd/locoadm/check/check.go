// Package check runs the checks of locoadm install on a directory without installing anything.
package check

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/install"
)

func Command() *cobra.Command {
	var kubeContext, releaseFile string
	command := &cobra.Command{
		Use:   "check <dir>",
		Short: "Check an installation's settings the way install does, without installing",
		Long: "Check every directory under <dir> that holds loco-control-plane.yaml or loco-worker.yaml, such as the\n" +
			"directory locoadm init writes or a Flux or Argo CD repository, and change nothing. It compares the\n" +
			"settings each worker shares with its control plane.\n" +
			"With --kube-context, <dir> must hold the settings of that one cluster: it also runs the checks of\n" +
			"install that read the cluster, except those that do not apply when Flux or Argo CD installs Loco.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			directories, err := install.FindDirectories(args[0])
			if err != nil {
				return err
			}
			paths := slices.Sorted(maps.Keys(directories))
			if kubeContext != "" && len(paths) > 1 {
				return fmt.Errorf("%s holds the settings of more than one cluster: %s; with --kube-context, "+
					"check the directory of that cluster", args[0], strings.Join(paths, ", "))
			}
			release, err := install.LoadRelease(cmd.Context(), cmd.Root().Version, releaseFile)
			if err != nil {
				return err
			}
			if kubeContext == "" {
				err = checkOffline(cmd, directories, release)
			} else {
				err = checkCluster(cmd, kubeContext, paths[0], directories[paths[0]], release)
			}
			if err != nil {
				return err
			}
			if paths[0] == "." {
				paths[0] = args[0]
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "No problems found in %s for Loco %s\n",
				strings.Join(paths, ", "), release.Version)
			return err
		},
	}
	command.Flags().StringVar(&kubeContext, "kube-context", "",
		"Kubernetes context of the cluster to check the directory against")
	command.Flags().StringVar(&releaseFile, "release", "", "Local release.json to check against")
	return command
}

// checkOffline checks the settings of every directory, and renders their charts for the oldest Kubernetes version
// Loco supports.
func checkOffline(cmd *cobra.Command, directories map[string]install.Directory, release install.Release) error {
	charts := install.NewCharts()
	if err := charts.CheckDirectories(cmd.Context(), directories, release); err != nil {
		return err
	}
	return charts.CheckRender(cmd.Context(), directories, release)
}

// checkCluster checks the settings of a cluster's directory at path, then the cluster, which renders its charts.
func checkCluster(
	cmd *cobra.Command, kubeContext, path string, directory install.Directory, release install.Release,
) error {
	cluster, err := install.Connect(kubeContext)
	if err != nil {
		return err
	}
	if err = cluster.CheckDirectories(
		cmd.Context(),
		map[string]install.Directory{path: directory},
		release,
	); err != nil {
		return err
	}
	return cluster.CheckManaged(cmd.Context(), directory, release)
}

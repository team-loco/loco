package initialize

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/gitops"
)

func Command() *cobra.Command {
	var options gitops.InitOptions
	command := &cobra.Command{
		Use:   "init",
		Short: "Write the Helm values and plaintext Secrets of a new installation",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := gitops.Init(options); err != nil {
				return err
			}
			written := "Installation files"
			if options.Flux {
				written = "GitOps repository"
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s written to %s\n", written, options.Output)
			return err
		},
	}
	command.Flags().BoolVar(&options.Flux, "flux", false, "Write a GitOps repository that installs Loco through Flux")
	command.Flags().StringVar(
		&options.Bundle, "bundle", "", "Platform OCI reference pinned by SHA-256 digest, required with --flux")
	command.Flags().
		BoolVar(&options.SingleCluster, "single-cluster", false, "Run the control plane and worker on one cluster")
	command.Flags().StringVar(&options.Name, "name", "local", "Cluster directory name for --single-cluster")
	command.Flags().StringVar(
		&options.Registry,
		"registry",
		"",
		"Hostname of a registry the control-plane chart runs, such as registry.example.com",
	)
	command.Flags().BoolVar(
		&options.Postgres,
		"postgres",
		false,
		"Run the API database on a CloudNativePG cluster the installation runs, in place of DATABASE_URL",
	)
	command.Flags().BoolVar(
		&options.Homelab,
		"homelab",
		false,
		"Size the installation for a small cluster: one replica of each service, "+
			"observability within 2 CPUs and 4 GiB of requests, 7 days of metrics, "+
			"and 7 days of every signal for the system tenant",
	)
	flags := []struct {
		name  string
		value *string
		help  string
	}{
		{"output", &options.Output, "New directory for the files"},
		{"api", &options.API, "Public API URL"},
		{"web", &options.Web, "Public dashboard URL"},
		{"domain", &options.Domain, "Worker application domain"},
		{
			"ingest",
			&options.Ingest,
			"Public hostname of the control plane that workers send logs, metrics and traces to, such as ingest.example.com",
		},
		{
			"region",
			&options.Region,
			"Region code of the worker and the control plane, such as us-ca-1; locoadm cluster create prints it",
		},
		{"admin", &options.Admin, "First system administrator's verified email"},
		{"api-env-file", &options.APIEnvFile, "Environment file for the plaintext API Secret"},
	}
	for _, flag := range flags {
		command.Flags().StringVar(flag.value, flag.name, "", flag.help)
		if err := command.MarkFlagRequired(flag.name); err != nil {
			panic(err)
		}
	}
	return command
}

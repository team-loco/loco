// Package elevate starts, shows and ends a break-glass elevation of the caller's installation role.
package elevate

import (
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/team-loco/loco/cmd/internal/auth"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
)

func Command() *cobra.Command {
	var duration time.Duration
	var reason string
	command := &cobra.Command{
		Use:   "elevate --reason <text> [--for <duration>]",
		Short: "Let your installation role reach organizations' data for a while (break glass)",
		Long: "Your system read or admin role reaches an organization's logs, traces, metrics, deployments and " +
			"settings only while you are elevated. The first time an elevation opens an organization's data, " +
			"that organization's audit log records it with your reason. Installation commands such as cluster " +
			"and admin need no elevation.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			login, err := auth.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			req := &adminv1.StartSystemElevationRequest{Reason: reason}
			if cmd.Flags().Changed("for") {
				req.Duration = durationpb.New(duration)
			}
			started, err := login.Clients.SystemRole.StartSystemElevation(cmd.Context(), req)
			if err != nil {
				return fmt.Errorf("unable to elevate: %w", err)
			}
			return printElevation(cmd.OutOrStdout(), started.GetElevation())
		},
	}
	command.Flags().String("host", "", "API host URL")
	command.Flags().
		StringVar(&reason, "reason", "", "Why you need organizations' data; each organization's audit log records it")
	command.Flags().DurationVar(&duration, "for", 0, "How long the elevation lasts, from 1m to 8h (default 1h)")
	if err := command.MarkFlagRequired("reason"); err != nil {
		panic(err)
	}
	command.AddCommand(statusCommand(), endCommand())
	return command
}

func statusCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "status",
		Short: "Show your active elevation",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			login, err := auth.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			got, err := login.Clients.SystemRole.GetSystemElevation(cmd.Context(), &adminv1.GetSystemElevationRequest{})
			if err != nil {
				return fmt.Errorf("unable to read your elevation: %w", err)
			}
			if got.GetElevation() == nil {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "Not elevated")
				return err
			}
			return printElevation(cmd.OutOrStdout(), got.GetElevation())
		},
	}
	command.Flags().String("host", "", "API host URL")
	return command
}

func endCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "end",
		Short: "End your elevation now",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			login, err := auth.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			if _, err = login.Clients.SystemRole.EndSystemElevation(
				cmd.Context(),
				&adminv1.EndSystemElevationRequest{},
			); err != nil {
				return fmt.Errorf("unable to end your elevation: %w", err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Elevation ended")
			return err
		},
	}
	command.Flags().String("host", "", "API host URL")
	return command
}

func printElevation(out io.Writer, elevation *adminv1.SystemElevation) error {
	ends := elevation.GetEndsAt().AsTime().Local()
	_, err := fmt.Fprintf(out, "Elevated until %s (%s left)\nReason: %s\n",
		ends.Format(time.Kitchen), time.Until(ends).Round(time.Minute), elevation.GetReason())
	return err
}

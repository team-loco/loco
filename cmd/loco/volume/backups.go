package volume

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/cmd/internal/sourcebuild"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// shownBackupID is how many characters of a backup's ID the list prints.
const shownBackupID = 12

// neverBackedUp is about a volume in a region with backup storage; a volume without files has no disk to back up.
const neverBackedUp = "No backups yet. " +
	"Loco makes the first one within a day after the volume gets its first files."

var errBackupName = errors.New("must be a volume and one of its backups, such as pgdata/3f9a1c2b7d40")

func newBackupsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backups <volume>",
		Short: "List the backups of a volume",
		Long: `List the backups of a volume, newest first. In a region with backup storage, Loco backs up a volume once
a day after it gets its first files, and keeps one backup for each of the last 7 days. loco volume backup makes
a manual one, and Loco keeps the last 7 of those too.

loco volume create <volume> --from-backup makes a new volume from one of them.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco volume backups pgdata
  loco volume create pgdata-restored --from-backup pgdata/3f9a1c2b7d40`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveVolume(cmd, args[0])
			if err != nil {
				return err
			}
			resp, err := t.backups(cmd.Context())
			if err != nil {
				return fmt.Errorf("list the backups of volume %s: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			return writeBackups(cmd.OutOrStdout(), args[0], t.settings.GetSpec().GetVolume().GetRegion(), resp)
		},
	}
	addTargetFlags(cmd)
	return cmd
}

func (t volumeTarget) backups(ctx context.Context) (*resourcev1.ListVolumeBackupsResponse, error) {
	return t.Clients.Resource.ListVolumeBackups(ctx, &resourcev1.ListVolumeBackupsRequest{
		ResourceId: t.id, EnvironmentId: t.Environment.GetId(),
	})
}

func writeBackups(w io.Writer, name, region string, resp *resourcev1.ListVolumeBackupsResponse) error {
	backups := resp.GetBackups().GetBackups()
	if len(backups) > 0 {
		table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(table, "BACKUP\tKIND\tCREATED\tSIZE")
		for _, backup := range slices.Backward(backups) {
			fmt.Fprintf(
				table,
				"%s/%s\t%s\t%s\t%s\n",
				name,
				backup.GetId()[:shownBackupID],
				backupKind(backup.GetManual()),
				timeLabel(backup.GetCreatedAt()),
				sourcebuild.FormatBytes(backup.GetSizeBytes()),
			)
		}
		if err := table.Flush(); err != nil {
			return err
		}
	}
	for _, note := range backupNotes(region, resp) {
		if _, err := fmt.Fprintln(w, note); err != nil {
			return err
		}
	}
	return nil
}

func backupKind(manual bool) string {
	if manual {
		return "manual"
	}
	return "daily"
}

// backupNotes says what the list of backups doesn't: why it is empty, and what happens to the next one.
func backupNotes(region string, resp *resourcev1.ListVolumeBackupsResponse) []string {
	state := resp.GetBackups()
	empty := len(state.GetBackups()) == 0
	// A region that never made a backup reports in without a list.
	known := state != nil || (!resp.GetEnabled() && resp.GetRegionReportedAt() != nil)
	waits := resp.GetEnabled() && resp.GetRequestedAt() != nil && !state.GetRunningManual()
	neverMade := empty && state.GetFailure() == nil && !waits
	var notes []string
	switch {
	case !known:
		notes = append(notes, fmt.Sprintf("Region %s has not reported the backups of this volume yet.", region))
	case !resp.GetEnabled() && empty:
		notes = append(notes, fmt.Sprintf("Region %s makes no backups of volumes.", region))
	case !resp.GetEnabled():
		notes = append(notes, fmt.Sprintf("Region %s makes no new backups and cannot restore these.", region))
	case state.GetRunningSince() != nil:
		notes = append(notes, fmt.Sprintf("A %s backup is being made since %s.",
			backupKind(state.GetRunningManual()), timeLabel(state.GetRunningSince())))
	case neverMade:
		notes = append(notes, neverBackedUp)
	}
	if waits {
		notes = append(notes, fmt.Sprintf(
			"The manual backup asked for at %s waits for its turn.", timeLabel(resp.GetRequestedAt()),
		))
	}
	if failure := state.GetFailure(); failure != nil {
		notes = append(notes, fmt.Sprintf(
			"The last backup failed at %s: %s", timeLabel(failure.GetFailedAt()), failure.GetReason(),
		))
	}
	if reported := resp.GetRegionReportedAt(); known && reported != nil {
		notes = append(notes, fmt.Sprintf("Region %s last reported at %s.", region, timeLabel(reported)))
	}
	return notes
}

func timeLabel(at *timestamppb.Timestamp) string {
	return at.AsTime().UTC().Format(time.RFC3339)
}

// restoreInto makes spec start with the backup that chosen names as <volume>/<start of the backup's ID>, in the
// region and with the size of that volume unless spec names its own.
func restoreInto(ctx context.Context, env cmdutil.Target, spec *deploymentv1.VolumeSpec, chosen string) error {
	name, id, _ := strings.Cut(chosen, "/")
	if name == "" || id == "" {
		return fmt.Errorf("invalid --from-backup %q: %w", chosen, errBackupName)
	}
	t, err := findVolume(ctx, env, name)
	if err != nil {
		return err
	}
	resp, err := t.backups(ctx)
	if err != nil {
		return fmt.Errorf("list the backups of volume %s: %w", name, err)
	}
	matches := slices.DeleteFunc(resp.GetBackups().GetBackups(), func(backup *deploymentv1.VolumeBackup) bool {
		return !strings.HasPrefix(backup.GetId(), id)
	})
	if len(matches) != 1 {
		return fmt.Errorf("--from-backup %s matches %d backups; loco volume backups %s lists them",
			chosen, len(matches), name)
	}
	source := t.settings.GetSpec().GetVolume()
	spec.Region = cmp.Or(spec.GetRegion(), source.GetRegion())
	spec.SizeGib = cmp.Or(spec.GetSizeGib(), source.GetSizeGib())
	spec.RestoreFrom = &deploymentv1.VolumeRestoreSource{VolumeId: t.id, BackupId: matches[0].GetId()}
	return nil
}

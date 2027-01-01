package resource

import (
	"context"
	"io"
	"time"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// renderVolumeStatus prints a volume's state, region, size, used space and user in each environment.
func renderVolumeStatus(
	ctx context.Context, t cmdutil.Target, stdout, stderr io.Writer, volume *resourcev1.Resource,
) error {
	if err := renderStatusHeader(stdout, "Volume", volume.GetSlug()); err != nil {
		return err
	}
	now := time.Now()
	for _, status := range volume.GetEnvironmentStatuses() {
		environment := cmdutil.EnvironmentVolume(volume, status.GetEnvironmentId())
		usage, usageErr := t.VolumeUsage(ctx, status.GetEnvironmentId(), []string{volume.GetId()})
		if err := renderEnvironmentHeading(stdout, status, now); err != nil {
			return err
		}
		used := usage[volume.GetId()]
		lines := []string{
			"Region:      " + environment.GetSpec().GetVolume().GetRegion(),
			"Size:        " + cmdutil.VolumeSizeLabel(environment.GetSpec().GetVolume()),
			"Used:        " + cmdutil.VolumeUsedLabel(used, usageErr),
		}
		if used != nil {
			lines = append(lines, "Measured:    "+rfc3339(used.GetMeasuredAt()))
		}
		lines = append(lines, "Used by:     "+cmdutil.VolumeUserLabel(environment.GetVolume().GetUsedBy()))
		if deleteAfter := environment.GetVolume().GetDeleteAfter(); deleteAfter != nil {
			lines = append(lines, "Deleted on:  "+rfc3339(deleteAfter))
		}
		for _, region := range status.GetRegions() {
			if message := region.GetMessage(); message != "" {
				lines = append(lines, "Message:     "+message)
			}
			if detail := region.GetDetail(); detail != "" {
				lines = append(lines, "Detail:      "+detail)
			}
		}
		if err := printLines(stdout, lines); err != nil {
			return err
		}
		if err := cmdutil.WarnVolumeUsage(stderr, usageErr); err != nil {
			return err
		}
	}
	return nil
}

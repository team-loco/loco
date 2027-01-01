package cmdutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"charm.land/lipgloss/v2"
	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/cmd/internal/sourcebuild"
	"github.com/team-loco/loco/cmd/internal/ui"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// volumeUsagePage is the most volumes one ListVolumeUsage request reads.
const volumeUsagePage = 200

var errNotVolume = errors.New("is not a volume")

// Volume returns the workspace's volume called name.
func (t Target) Volume(ctx context.Context, name string) (*resourcev1.Resource, error) {
	resource, err := t.resource(ctx, "volume", name)
	if err != nil {
		return nil, err
	}
	if !IsVolume(resource) {
		return nil, fmt.Errorf("%s %w", name, errNotVolume)
	}
	return resource, nil
}

// IsVolume reports whether resource is a volume.
func IsVolume(resource *resourcev1.Resource) bool {
	return resource.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME
}

// EnvironmentVolume is the volume as one environment holds it, nil when it holds none.
func EnvironmentVolume(resource *resourcev1.Resource, environmentID string) *resourcev1.ResourceEnvironment {
	for _, environment := range resource.GetEnvironments() {
		if environment.GetEnvironmentId() == environmentID && environment.GetSpec().GetVolume() != nil {
			return environment
		}
	}
	return nil
}

// VolumeUsage returns the used space of the volumes in one environment by resource ID, without those
// nobody has measured.
func (t Target) VolumeUsage(
	ctx context.Context, environmentID string, ids []string,
) (map[string]*resourcev1.VolumeUsage, error) {
	usage := make(map[string]*resourcev1.VolumeUsage, len(ids))
	for page := range slices.Chunk(ids, volumeUsagePage) {
		resp, err := t.Clients.Resource.ListVolumeUsage(ctx, &resourcev1.ListVolumeUsageRequest{
			EnvironmentId: environmentID, ResourceIds: page,
		})
		if err != nil {
			return nil, fmt.Errorf("read the used space of volumes: %w", err)
		}
		for _, volume := range resp.GetVolumes() {
			usage[volume.GetResourceId()] = volume
		}
	}
	return usage, nil
}

// VolumeSizeLabel is a volume's size, such as 10 GiB.
func VolumeSizeLabel(volume *deploymentv1.VolumeSpec) string {
	return fmt.Sprintf("%d GiB", volume.GetSizeGib())
}

// VolumeUsedLabel is the used space of a volume: "unavailable" when readErr stopped the read, and
// "unknown" for a volume nobody has measured.
func VolumeUsedLabel(usage *resourcev1.VolumeUsage, readErr error) string {
	switch {
	case readErr != nil:
		return "unavailable"
	case usage == nil:
		return "unknown"
	default:
		return sourcebuild.FormatBytes(usage.GetUsedBytes())
	}
}

// WarnVolumeUsage tells the user why the used space is unavailable, and prints nothing for a nil readErr.
func WarnVolumeUsage(w io.Writer, readErr error) error {
	if readErr == nil {
		return nil
	}
	reason := readErr.Error()
	if connectErr, ok := errors.AsType[*connect.Error](readErr); ok {
		reason = connectErr.Message()
	}
	text := fmt.Sprintf("Warning: the used space of volumes is unavailable: %s.", reason)
	_, err := lipgloss.Fprintln(w, lipgloss.NewStyle().Foreground(ui.Warn).Render(text))
	return err
}

// VolumeUserLabel is the service or job a volume is attached to, or whose older version still runs with it.
func VolumeUserLabel(user *resourcev1.VolumeUser) string {
	switch {
	case user == nil:
		return "none"
	case user.GetDetached():
		return user.GetResourceSlug() + " (an older version)"
	default:
		return user.GetResourceSlug()
	}
}

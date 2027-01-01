package service

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

// volumePathField is the field of a refused mount.
const volumePathField = "volume.path"

// checkImageVolumes refuses a mount whose folder holds another one that the image declares with VOLUME.
// The image of an unfinished build is checked when the build finishes.
func checkImageVolumes(
	ctx context.Context, q genDb.Querier, build *deploymentv1.BuildSource, mount *deploymentv1.VolumeMount,
) error {
	refusal, err := imageVolumesRefusal(ctx, q, build, mount)
	if err != nil {
		return err
	}
	if refusal != "" {
		return fieldError(volumePathField, refusal, "")
	}
	return nil
}

// imageVolumesRefusal is why the image cannot run with the mount, empty when it can. A folder the image
// declares with VOLUME gets a disk of its own that goes with the replica, so files in it would be lost.
func imageVolumesRefusal(
	ctx context.Context, q genDb.Querier, build *deploymentv1.BuildSource, mount *deploymentv1.VolumeMount,
) (string, error) {
	if build == nil || mount == nil {
		return "", nil
	}
	declared, recorded := build.GetVolumes().GetPaths(), build.GetVolumes() != nil
	if build.GetBuildId() != "" {
		buildID, err := uuid.Parse(build.GetBuildId())
		if err != nil {
			return "", fmt.Errorf("parse build id: %w", err)
		}
		row, err := q.GetBuildByID(ctx, buildID)
		if err != nil {
			return "", fmt.Errorf("get build %s: %w", buildID, err)
		}
		if !buildStatusFinished(row.Status) {
			return "", nil
		}
		declared, recorded = row.ImageVolumes, row.ImageVolumes != nil
	}
	if !recorded {
		return "Loco has no record of the folders this image keeps on disks of its own, so files on the volume " +
			"could be lost. Build the source again, or deploy the public image again.", nil
	}
	for _, folder := range declared {
		if folder = cleanFolder(folder); holdsFolder(cleanFolder(mount.GetPath()), folder) {
			return fmt.Sprintf(
				"This image keeps files in %q on a disk that is deleted with the replica, even with the volume at %q. "+
					"Mount the volume at %q, or at a folder that does not contain it.",
				folder, mount.GetPath(), folder,
			), nil
		}
	}
	return "", nil
}

// cleanFolder is folder as the container sees it: from the root, without "..", "." or a closing slash.
func cleanFolder(folder string) string {
	return path.Clean("/" + folder)
}

// holdsFolder reports whether folder is below parent. Both are clean.
func holdsFolder(parent, folder string) bool {
	return folder != parent && strings.HasPrefix(folder, strings.TrimSuffix(parent, "/")+"/")
}

package service

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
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
	volumes, finished, err := imageFolders(ctx, q, build)
	if err != nil || !finished {
		return "", err
	}
	if volumes == nil {
		return "Loco has no record of the folders this image keeps on disks of its own, so files on the volume " +
			"could be lost. Build the source again, or deploy the public image again.", nil
	}
	for _, folder := range volumes.GetPaths() {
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

// imageFolders are the folders the image declares with VOLUME, nil without a record of them. finished is
// false while its build runs.
func imageFolders(
	ctx context.Context, q genDb.Querier, build *deploymentv1.BuildSource,
) (volumes *deploymentv1.ImageVolumes, finished bool, err error) {
	if build.GetBuildId() == "" {
		return build.GetVolumes(), true, nil
	}
	buildID, err := uuid.Parse(build.GetBuildId())
	if err != nil {
		return nil, false, fmt.Errorf("parse build id: %w", err)
	}
	row, err := q.GetBuildByID(ctx, buildID)
	if err != nil {
		return nil, false, fmt.Errorf("get build %s: %w", buildID, err)
	}
	if row.ImageVolumes != nil {
		volumes = &deploymentv1.ImageVolumes{Paths: row.ImageVolumes}
	}
	return volumes, buildStatusFinished(row.Status), nil
}

// saveWarnings are the folder warnings of a save that changed the image or the mount.
func saveWarnings(
	ctx context.Context, q genDb.Querier, changes map[string]audit.Change,
	image *deploymentv1.BuildSource, mount *deploymentv1.VolumeMount,
) ([]string, error) {
	changed := slices.ContainsFunc(slices.Collect(maps.Keys(changes)), func(field string) bool {
		return configplan.ChangesImageOrMount(field) && changes[field].Before != changes[field].After
	})
	if image == nil || mount == nil || !changed {
		return nil, nil
	}
	volumes, _, err := imageFolders(ctx, q, image)
	if err != nil {
		return nil, err
	}
	return folderWarnings(mount.GetPath(), volumes.GetPaths()), nil
}

// folderWarnings names each folder the image declares with VOLUME whose files the volume at mount does not
// keep. A volume at one of the folders is where the image wants it, and gets none.
func folderWarnings(mount string, declared []string) []string {
	mount = cleanFolder(mount)
	folders := make([]string, 0, len(declared))
	for _, folder := range declared {
		folders = append(folders, cleanFolder(folder))
	}
	slices.Sort(folders)
	folders = slices.Compact(folders)
	if slices.Contains(folders, mount) {
		return nil
	}
	warnings := make([]string, 0, len(folders))
	for _, folder := range folders {
		where := "which is outside the volume at " + mount + ". Files"
		if holdsFolder(folder, mount) {
			where = "and the volume at " + mount + " is only a part of it. All other files"
		}
		warning := fmt.Sprintf(
			"The image stores files in %s, %s in %s are deleted with the replica.", folder, where, folder,
		)
		if len(folders) == 1 {
			warning += fmt.Sprintf(" Mount the volume at %s to keep them.", folder)
		}
		warnings = append(warnings, warning)
	}
	return warnings
}

// cleanFolder is folder as the container sees it: from the root, without "..", "." or a closing slash.
func cleanFolder(folder string) string {
	return path.Clean("/" + folder)
}

// holdsFolder reports whether folder is below parent. Both are clean.
func holdsFolder(parent, folder string) bool {
	return folder != parent && strings.HasPrefix(folder, strings.TrimSuffix(parent, "/")+"/")
}

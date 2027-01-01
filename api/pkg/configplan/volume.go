package configplan

import (
	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	ErrVolumeNoStorage = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region has no storage for volumes",
	)
	ErrVolumeNoRoom = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region has no room for a volume this large",
	)
)

const bytesPerGiB = 1 << 30

// CheckVolumeRoom refuses to add addedGiB of volume in region when its cluster has no storage for
// volumes, or reports that less is free. largestFree is nil when the cluster does not know.
func CheckVolumeRoom(region string, hasStorage bool, largestFree *int64, addedGiB int32) error {
	switch {
	case !hasStorage:
		return ErrVolumeNoStorage.Detail("%s", region)
	case largestFree != nil && int64(addedGiB)*bytesPerGiB > *largestFree:
		return ErrVolumeNoRoom.Detail(
			"%s has room for %d GiB more, and this needs %d GiB", region, *largestFree/bytesPerGiB, addedGiB,
		)
	}
	return nil
}

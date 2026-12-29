package appdomain

import (
	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	ErrCustomDomain = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"domain is not under an app domain any cluster serves",
	)
	ErrDomainNotServed = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a cluster the service deploys to does not serve the domain",
	)
	ErrNotSingleLabel = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"domain must be a single label under its app domain",
	)
	ErrReservedLabel = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"the label s3 is reserved for the app domain's S3 endpoint",
	)
	ErrReservedHostname = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"the domain is reserved for a worker's S3 endpoint",
	)
	ErrPreviewLabel = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"labels ending in -pr- and a number, or -ref- and 6 hex digits, are reserved for preview environments",
	)
	ErrNotPreviewLabel = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a preview environment's domain takes a label followed by a hyphen and the preview's slug",
	)
	ErrInvalidLabel = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"domain label must be an RFC 1123 DNS label: lowercase letters, digits and hyphens, "+
			"1 to 63 characters, starting and ending with a letter or digit",
	)
)

package service

import (
	"errors"
	"log/slog"
	"strconv"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/internal/logquery"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	ErrImproperUsage = errors.New("improper usage of the api")

	errUnknownOperation = errors.New("configplan produced an operation kind outside KindCreate..KindImport")
)

// invalidInputError rejects a request with a fixed public message. err stays the private cause.
type invalidInputError struct {
	public string
	err    error
}

func (e *invalidInputError) Error() string {
	return e.err.Error()
}

// Unwrap puts the public message first, so rpcerr.Public reports it rather than a coded error
// inside the private cause.
func (e *invalidInputError) Unwrap() []error {
	return []error{rpcerr.NewCoded(connect.CodeInvalidArgument, e.public), e.err}
}

func withDetail(err *connect.Error, msg proto.Message) *connect.Error {
	detail, detailErr := connectproto.NewErrorDetail(msg)
	if detailErr != nil {
		slog.Error("failed to attach an error detail", "detail", proto.MessageName(msg), "error", detailErr)
		return err
	}
	return err.WithDetail(detail)
}

const (
	buildErrorDomain               = "loco.build"
	imageNotFoundReason            = "IMAGE_NOT_FOUND"
	imageAccessDeniedReason        = "IMAGE_ACCESS_DENIED"
	imageReferenceInvalidReason    = "IMAGE_REFERENCE_INVALID"
	imageSizeExceededReason        = "IMAGE_SIZE_EXCEEDED"
	imagePlatformUnsupportedReason = "IMAGE_PLATFORM_UNSUPPORTED"
)

// elevationRequiredReason marks a refusal an elevation of the caller's installation role would lift.
const (
	elevationErrorDomain    = "loco.admin"
	elevationRequiredReason = "ELEVATION_REQUIRED"
)

// permissionDenied is the public refusal of a failed authorization check. A refusal that an
// elevation would lift says so and carries elevationRequiredReason, so clients can offer one.
func permissionDenied(err error) *connect.Error {
	if !errors.Is(err, authz.ErrElevationRequired) {
		return connect.NewError(connect.CodePermissionDenied, publicPermissionDenied).WithCause(err)
	}
	public := connect.NewError(connect.CodePermissionDenied, publicElevationRequired).WithCause(err)
	return withDetail(public, &errdetails.ErrorInfo{Reason: elevationRequiredReason, Domain: elevationErrorDomain})
}

// querySyntaxReason marks a rejected query; its ErrorInfo carries the 1-based character position.
const querySyntaxReason = "QUERY_SYNTAX"

// querySyntaxError rejects a query with a BadRequest violation on query and the position as
// ErrorInfo metadata, so clients can point at the problem. err must hold a *logquery.SyntaxError.
func querySyntaxError(err error) error {
	var syntax *logquery.SyntaxError
	if !errors.As(err, &syntax) {
		return connect.NewError(connect.CodeInternal, publicRequestFailed).WithCause(err)
	}
	public := withDetail(connect.NewError(connect.CodeInvalidArgument, syntax.Error()), &errdetails.BadRequest{
		FieldViolations: []*errdetails.BadRequest_FieldViolation{{Field: "query", Description: syntax.Message}},
	})
	return withDetail(public, &errdetails.ErrorInfo{
		Reason:   querySyntaxReason,
		Domain:   buildErrorDomain,
		Metadata: map[string]string{"position": strconv.Itoa(syntax.Position)},
	})
}

func fieldError(field, message, reason string) *connect.Error {
	err := withDetail(connect.NewError(connect.CodeInvalidArgument, message), &errdetails.BadRequest{
		FieldViolations: []*errdetails.BadRequest_FieldViolation{{Field: field, Description: message}},
	})
	if reason != "" {
		return withDetail(err, &errdetails.ErrorInfo{Reason: reason, Domain: buildErrorDomain})
	}
	return err
}

// pgDeadlockDetected is the SQLSTATE of a transaction Postgres aborts to break a deadlock.
const pgDeadlockDetected = "40P01"

// Unique constraints whose violation is a client error. Postgres names an inline UNIQUE
// <table>_<columns>_key; the rest are the index names in api/migrations.
const (
	pgEnvironmentNameUnique = "uniq_environments_workspace_lower_name"
	pgEnvironmentSlugUnique = "environments_workspace_id_slug_key"
	pgResourceNameUnique    = "uniq_resources_workspace_lower_name"
	pgResourceSlugUnique    = "resources_workspace_id_slug_key"
	pgDomainUnique          = "resource_domains_domain_key"
	pgAppSubdomainUnique    = "uniq_app_subdomain"
	pgResourceDomainUnique  = "uniq_resource_domain_per_environment"
	pgOpenInvitationUnique  = "invitations_open_idx"
	pgClusterKeyUnique      = "clusters_cluster_key_key"
	pgVolumeMountUnique     = "uniq_volume_mounts_volume"
)

func isUniqueViolation(err error, constraint string) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}

// isDomainTaken reports whether a resource_domains write hit another resource's hostname.
func isDomainTaken(err error) bool {
	return isUniqueViolation(err, pgDomainUnique) || isUniqueViolation(err, pgAppSubdomainUnique)
}

const (
	pgWorkspaceScopeReference   = "user_scopes_workspace_ref_fkey"
	pgSourceConnectionReference = "github_sources_connection_fkey"
)

func pgForeignKeyConstraint(err error) string {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || (pgErr.Code != "23503" && pgErr.Code != "23001") {
		return ""
	}
	return pgErr.ConstraintName
}

const pgLockNotAvailable = "55P03"

func isPgLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgLockNotAvailable
}

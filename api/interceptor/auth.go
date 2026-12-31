package interceptor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/elevation"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/api/tvm"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
	"github.com/team-loco/loco/internal/bearer"
)

var (
	errNoToken   = errors.New("no authentication token provided")
	errWebCookie = errors.New("web session cookie rejected for this request")
)

type authInterceptor struct {
	machine *tvm.VendingMachine
	streams auth.StreamConfig
	cookies auth.WebCookies
	// pool reads system elevations; without it no principal is elevated.
	pool *pgxpool.Pool
	// reaches records elevation reaches.
	reaches *pgxpool.Pool
}

func NewAuthInterceptor(machine *tvm.VendingMachine, streams auth.StreamConfig) *authInterceptor {
	return &authInterceptor{machine: machine, streams: streams}
}

// Elevations lets a signed-in user's installation role reach organizations' data while they are
// elevated, reading elevations from pool and recording each reach through reaches. Requests never
// hold a reaches connection, so recording a reach cannot wait on the connection its request holds.
func (i *authInterceptor) Elevations(pool, reaches *pgxpool.Pool) *authInterceptor {
	i.pool = pool
	i.reaches = reaches
	return i
}

// elevate attaches p's active elevation and the request's reach recorder.
func (i *authInterceptor) elevate(ctx context.Context, p reqctx.Principal) (context.Context, error) {
	p, err := i.reloadElevation(ctx, p)
	if err != nil {
		return nil, err
	}
	if i.pool != nil {
		ctx = reqctx.WithReachRecorder(ctx, elevation.NewRecorder(i.reaches))
	}
	return reqctx.WithPrincipal(ctx, p), nil
}

// WebCookies enables dashboard cookie authentication on this interceptor.
func (i *authInterceptor) WebCookies(cookies auth.WebCookies) *authInterceptor {
	i.cookies = cookies
	return i
}

var publicProcedures = map[string]struct{}{
	authv1connect.AuthServiceExchangeCLICodeProcedure:   {},
	authv1connect.AuthServiceStartDeviceLoginProcedure:  {},
	authv1connect.AuthServicePollDeviceLoginProcedure:   {},
	authv1connect.AuthServiceRefreshCLITokenProcedure:   {},
	authv1connect.AuthServiceStartWebLoginProcedure:     {},
	authv1connect.AuthServiceCompleteWebLoginProcedure:  {},
	authv1connect.AuthServiceRefreshWebSessionProcedure: {},
	authv1connect.AuthServiceSignOutProcedure:           {},
}

func isPublicProcedure(procedure string) bool {
	_, ok := publicProcedures[procedure]
	return ok
}

func (i *authInterceptor) authenticate(
	ctx context.Context,
	procedure string,
	header interface {
		Get(string) string
		Values(string) []string
	},
) (context.Context, error) {
	if isPublicProcedure(procedure) {
		return ctx, nil
	}

	var token string
	fromCookie := len(header.Values("Authorization")) == 0
	if fromCookie {
		token = i.cookies.Read(header, auth.WebSessionCookie)
		if token != "" && !i.cookies.AllowsRequest(ctx, header) {
			return nil, connect.NewError(connect.CodeUnauthenticated, publicUnauthorized).WithCause(errWebCookie)
		}
	} else {
		token, _ = bearer.FromHeader(header)
	}
	if token == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, publicUnauthorized).WithCause(errNoToken)
	}

	principal, err := i.machine.GetToken(ctx, token)
	if errors.Is(err, tvm.ErrInvalidExpiredToken) {
		return nil, connect.NewError(connect.CodeUnauthenticated, publicUnauthorized).WithCause(err)
	}
	if err != nil {
		return nil, fmt.Errorf("get token: %w", err)
	}

	if fromCookie && principal.Method != genDb.DeploymentMethodWeb {
		return nil, connect.NewError(connect.CodeUnauthenticated, publicUnauthorized).WithCause(errWebCookie)
	}

	c, err := i.elevate(ctx, principal)
	if err != nil {
		return nil, err
	}

	slog.DebugContext(
		c,
		"claims validated; populating ctx",
		"entityId",
		principal.Entity.ID.String(),
		"entityType",
		principal.Entity.Type,
	)

	return c, nil
}

func (i *authInterceptor) Interceptor() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			info, _ := connect.CallInfoForServerContext(ctx)
			authenticated, err := i.authenticate(ctx, spec.Procedure, info.RequestHeader())
			if err != nil {
				return err
			}
			if original, ok := reqctx.PrincipalFrom(authenticated); ok {
				authenticated = auth.WithStreamValidation(
					authenticated, i.streams, func(ctx context.Context) (reqctx.Principal, error) {
						return i.revalidate(ctx, original)
					},
				)
			}
			return next(authenticated, spec, stream)
		}
	}
}

func (i *authInterceptor) revalidate(ctx context.Context, original reqctx.Principal) (reqctx.Principal, error) {
	current, err := i.machine.ValidateToken(ctx, original.Token)
	if errors.Is(err, tvm.ErrInvalidExpiredToken) {
		return reqctx.Principal{}, connect.NewError(connect.CodeUnauthenticated, publicUnauthorized).WithCause(err)
	}
	if err != nil {
		return reqctx.Principal{}, fmt.Errorf("validate stream credential: %w", err)
	}
	if current.ActorType != original.ActorType || current.ActorID != original.ActorID ||
		current.UserID != original.UserID || current.Entity != original.Entity ||
		current.Method != original.Method {
		return reqctx.Principal{}, connect.NewError(connect.CodeUnauthenticated, publicUnauthorized)
	}
	return i.reloadElevation(ctx, current)
}

// reloadElevation gives p the elevation it has now. A stream rechecks its principal through it, so
// a stream that reaches an organization through an elevation stops when the elevation ends.
func (i *authInterceptor) reloadElevation(ctx context.Context, p reqctx.Principal) (reqctx.Principal, error) {
	if i.pool == nil {
		return p, nil
	}
	var err error
	if p.Elevation, err = elevation.Load(ctx, genDb.New(i.pool), p); err != nil {
		return reqctx.Principal{}, fmt.Errorf("read elevation: %w", err)
	}
	return p, nil
}

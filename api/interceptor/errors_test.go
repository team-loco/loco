package interceptor

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/ClickHouse/clickhouse-go/v2"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
)

var errPrivateFailure = errors.New("private handler diagnostic")

var errThingNotFound = rpcerr.NewCoded(connect.CodeNotFound, "thing not found")

type failingConfig struct {
	configv1connect.UnimplementedConfigServiceHandler
	err error
}

func (c *failingConfig) GetConfig(context.Context, *configv1.GetConfigRequest) (*configv1.GetConfigResponse, error) {
	return nil, c.err
}

func TestHandlerErrorsOnTheWire(t *testing.T) {
	cases := map[string]struct {
		err         error
		wantCode    connect.Code
		wantMessage string
	}{
		"storage memory exhausted": {
			err: fmt.Errorf(
				"query telemetry: %w",
				&clickhouse.Exception{Code: 241, Message: "private server diagnostic"},
			),
			wantCode:    connect.CodeUnavailable,
			wantMessage: publicTelemetryMemoryLimit,
		},
		"unrelated storage exception": {
			err:         &clickhouse.Exception{Code: 60, Message: "private table missing"},
			wantCode:    connect.CodeInternal,
			wantMessage: publicRequestFailed,
		},
		"plain failure": {
			err:         fmt.Errorf("load thing 0190: %w", errPrivateFailure),
			wantCode:    connect.CodeInternal,
			wantMessage: publicRequestFailed,
		},
		"wrapped coded error": {
			err:         fmt.Errorf("load thing 0190: %w", errThingNotFound),
			wantCode:    connect.CodeNotFound,
			wantMessage: errThingNotFound.Error(),
		},
		"connect error built by the handler": {
			err:         connect.NewError(connect.CodePermissionDenied, "denied"),
			wantCode:    connect.CodePermissionDenied,
			wantMessage: "denied",
		},
		"wrapped connect error": {
			err: fmt.Errorf(
				"call upstream: %w",
				connect.NewError(connect.CodePermissionDenied, "upstream detail"),
			),
			wantCode:    connect.CodeInternal,
			wantMessage: publicRequestFailed,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := connect.NewServer(NewErrorInterceptor())
			configv1connect.RegisterConfigServiceHandler(server, &failingConfig{err: tc.err})
			client := configv1connect.NewConfigServiceClient(connect.NewClient(connectinprocess.New(server)))
			_, err := client.GetConfig(t.Context(), &configv1.GetConfigRequest{})
			failure, ok := errors.AsType[*connect.Error](err)
			if !ok || failure.Code() != tc.wantCode || failure.Message() != tc.wantMessage {
				t.Fatalf("wire error = %v, want %s %q", err, tc.wantCode, tc.wantMessage)
			}
		})
	}
}

func TestPublicHandlerErrorsKeepServerCause(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{errPrivateFailure, context.Canceled, context.DeadlineExceeded} {
		wrapped := NewErrorInterceptor()(
			func(context.Context, connect.Spec, connect.ServerStream) error { return cause },
		)
		err := wrapped(t.Context(), connect.Spec{}, nil)
		if !errors.Is(err, cause) {
			t.Fatalf("error = %v, cause = %v", err, cause)
		}
	}
}

func TestCanceledHandlerErrorFollowsTheRequest(t *testing.T) {
	t.Parallel()
	handler := NewErrorInterceptor()(func(context.Context, connect.Spec, connect.ServerStream) error {
		return fmt.Errorf("acquire connection: %w", context.Canceled)
	})
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if code := connect.CodeOf(handler(canceled, connect.Spec{}, nil)); code != connect.CodeCanceled {
		t.Fatalf("client canceled: code = %s, want %s", code, connect.CodeCanceled)
	}
	if code := connect.CodeOf(handler(t.Context(), connect.Spec{}, nil)); code != connect.CodeInternal {
		t.Fatalf("dependency canceled: code = %s, want %s", code, connect.CodeInternal)
	}
}

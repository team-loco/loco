package interceptor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/otelconnect"
	"github.com/team-loco/loco/api/pkg/tracingtest"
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
		err            error
		wantCode       connect.Code
		wantMessage    string
		wantDiagnostic string
	}{
		"plain failure": {
			err:            fmt.Errorf("load thing 0190: %w", errPrivateFailure),
			wantCode:       connect.CodeInternal,
			wantMessage:    publicRequestFailed,
			wantDiagnostic: "load thing 0190: private handler diagnostic",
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
		"connect error with private cause": {
			err: connect.NewError(connect.CodeUnavailable, publicRequestFailed).WithCause(
				fmt.Errorf("load signing keys: %w", errPrivateFailure),
			),
			wantCode:       connect.CodeUnavailable,
			wantMessage:    publicRequestFailed,
			wantDiagnostic: "load signing keys: private handler diagnostic",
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
			recorder := tracingtest.Record(t)
			tracing, err := otelconnect.NewServerInterceptor(otelconnect.WithoutMetrics())
			if err != nil {
				t.Fatal(err)
			}
			server := connect.NewServer(tracing, NewErrorInterceptor())
			configv1connect.RegisterConfigServiceHandler(server, &failingConfig{err: tc.err})
			mux := http.NewServeMux()
			connecthttp.Mount(mux, server)
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			transport := connecthttp.NewTransport(srv.Client(), srv.URL)
			client := configv1connect.NewConfigServiceClient(connect.NewClient(transport))
			_, err = client.GetConfig(t.Context(), &configv1.GetConfigRequest{})
			failure, ok := errors.AsType[*connect.Error](err)
			if !ok || failure.Code() != tc.wantCode || failure.Message() != tc.wantMessage {
				t.Fatalf("wire error = %v, want %s %q", err, tc.wantCode, tc.wantMessage)
			}
			if tc.wantDiagnostic == "" {
				return
			}
			spans := recorder.Ended()
			if len(spans) != 1 {
				t.Fatalf("recorded %d spans, want the RPC span", len(spans))
			}
			var diagnostic string
			for _, event := range spans[0].Events() {
				for _, attr := range event.Attributes {
					if attr.Key == "exception.message" {
						diagnostic = attr.Value.AsString()
					}
				}
			}
			t.Logf("POST %s {}; handler error: %v; client: %v; trace exception: %q",
				configv1connect.ConfigServiceGetConfigProcedure, tc.err, err, diagnostic)
			if diagnostic != tc.wantDiagnostic {
				t.Fatalf("trace exception = %q, want %q", diagnostic, tc.wantDiagnostic)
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

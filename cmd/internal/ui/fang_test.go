package ui

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"charm.land/fang/v2"
	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"

	"github.com/team-loco/loco/internal/rpc"
)

func TestDisplayErrorUsesTheConnectMessage(t *testing.T) {
	unavailable := connect.NewError(connect.CodeUnavailable, "the log store is down")
	denied := connect.NewError(connect.CodePermissionDenied, "not a system admin")
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "plain error", err: errors.New("boom"), want: "boom"},
		{
			name: "the API answers unavailable",
			err:  fmt.Errorf("list: %w", unavailable),
			want: "list: the log store is down",
		},
		{
			name: "no answer",
			err: fmt.Errorf(
				"list: %w",
				connect.NewError(connect.CodeUnavailable, "connection refused").WithCause(rpc.ErrUnreachable),
			),
			want: "list: could not reach the Loco API: connection refused",
		},
		{name: "denied", err: denied, want: "not a system admin"},
		{
			name: "full stop",
			err:  connect.NewError(connect.CodeInternal, "Something failed. Try again."),
			want: "Something failed. Try again",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := displayError(tc.err).Error(); got != tc.want {
				t.Fatalf("displayError = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestErrorsCapitalizeOnlyAPlainFirstWord(t *testing.T) {
	for message, want := range map[string]string{
		"open the file":                "Open the file.",
		"error: no such file":          "Error: no such file.",
		"output, domain are required":  "Output, domain are required.",
		"/private/tmp/x is not a file": "/private/tmp/x is not a file.",
		"loco.yaml has no services":    "loco.yaml has no services.",
		"DATABASE_URL is empty":        "DATABASE_URL is empty.",
	} {
		var output bytes.Buffer
		command := &cobra.Command{RunE: func(*cobra.Command, []string) error { return errors.New(message) }}
		command.SetArgs([]string{})
		command.SetErr(&output)
		if err := fang.Execute(t.Context(), command, fang.WithErrorHandler(HandleError)); err == nil {
			t.Fatal("the command did not fail")
		}
		if !strings.Contains(output.String(), want) {
			t.Errorf("error %q prints %q, want %q", message, output.String(), want)
		}
	}
}

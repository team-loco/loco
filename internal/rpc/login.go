package rpc

import (
	"context"

	"connectrpc.com/connect/v2"
)

// TokenSource returns the access token of a login that renews it. refused is a token the API refused, or
// empty; the source returns it again when the login has no other. Calls can come from several goroutines.
type TokenSource func(ctx context.Context, refused string) (string, error)

// loginInterceptor sends the login's current token with every call. When the API refuses the token of a
// call or of an open stream, the error is CodeUnavailable if the login has another token, which
// StreamDropped reports as resumable.
func loginInterceptor(tokens TokenSource) connect.ClientInterceptor {
	return func(next connect.ClientFunc) connect.ClientFunc {
		return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
			token, err := tokens(ctx, "")
			if err != nil {
				return nil, err
			}
			stream, err := next(withBearer(ctx, token), spec)
			if err != nil {
				return nil, err
			}
			renewed := func() (bool, error) {
				current, renewErr := tokens(ctx, token)
				return current != token, renewErr
			}
			return loginStream{ClientStream: stream, renewed: renewed}, nil
		}
	}
}

type loginStream struct {
	connect.ClientStream

	// renewed is whether the login has another token than the one the stream opened with.
	renewed func() (bool, error)
}

func (s loginStream) Receive(msg any) error {
	err := s.ClientStream.Receive(msg)
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		return err
	}
	renewed, renewErr := s.renewed()
	if renewErr != nil {
		return renewErr
	}
	if !renewed {
		return err
	}
	return connect.NewError(connect.CodeUnavailable, "the login was renewed during the call").WithCause(err)
}

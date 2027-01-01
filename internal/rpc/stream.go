package rpc

import (
	"errors"
	"io"
	"net"

	"connectrpc.com/connect/v2"
	"golang.org/x/net/http2"
)

// connectionLost is the net/http error of a connection whose ping got no answer. It has no type.
const connectionLost = "http2: client connection lost"

// StreamDropped is whether err ended a server stream that a new one can resume: the server ended it, the
// connection was lost or reset, or the API could not answer for now.
//
// A reset and a lost connection can arrive as CodeInternal, like an internal error of the API. They wrap the
// net or net/http error that caused them, and an error the API sent wraps none.
func StreamDropped(err error) bool {
	if _, reset := errors.AsType[http2.StreamError](err); reset {
		return true
	}
	if _, socket := errors.AsType[*net.OpError](err); socket {
		return true
	}
	if sent, ok := errors.AsType[*connect.Error](err); ok {
		if cause := sent.Unwrap(); cause != nil && cause.Error() == connectionLost {
			return true
		}
	}
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded:
		return true
	default:
		return errors.Is(err, io.EOF)
	}
}

// UnlessDropped is err, or nil when a new stream can resume the one err ended.
func UnlessDropped(err error) error {
	if StreamDropped(err) {
		return nil
	}
	return err
}

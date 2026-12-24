// Package signedurl sends requests to the signed URLs of an object store.
package signedurl

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
)

const errorBodyMaxBytes = 4096

var s3ErrorCode = regexp.MustCompile(`<Code>([^<]+)</Code>`)

// StatusError is an answer of the store other than success.
type StatusError struct {
	StatusCode int
	// Detail is the HTTP status and the S3 error code, such as "403 Forbidden, AccessDenied".
	Detail string
}

func (e *StatusError) Error() string {
	return "the storage service answered " + e.Detail
}

// Do sends req and returns a successful response, whose body the caller closes. Its errors leave out
// the URL, whose signature grants access to the object.
func Do(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req) //nolint:gosec // The API the user signed in to chose the URL.
	if err != nil {
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("reach the storage service: %w", err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	detail := resp.Status
	// The code only adds detail to the status, so a body that fails to read is left out.
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, errorBodyMaxBytes))
	if match := s3ErrorCode.FindSubmatch(body); readErr == nil && match != nil {
		detail += ", " + string(match[1])
	}
	return nil, &StatusError{StatusCode: resp.StatusCode, Detail: detail}
}

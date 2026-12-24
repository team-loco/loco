package signedurl

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const signedQuery = "?X-Amz-Credential=AKFAKE&X-Amz-Signature=5ec2e7"

func get(t *testing.T, target string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target+signedQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Do(http.DefaultClient, req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func TestAFailedConnectionKeepsTheSignatureOutOfTheError(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	err := get(t, server.URL)
	if err == nil {
		t.Fatal("a request to a closed server succeeded")
	}
	if strings.Contains(err.Error(), "X-Amz") {
		t.Errorf("error %q holds the signed URL", err)
	}
}

func TestARefusalNamesTheS3Code(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
	}))
	defer server.Close()
	statusErr, ok := errors.AsType[*StatusError](get(t, server.URL))
	if !ok || statusErr.StatusCode != http.StatusForbidden || statusErr.Detail != "403 Forbidden, AccessDenied" {
		t.Errorf("error = %+v, want 403 Forbidden, AccessDenied", statusErr)
	}
}

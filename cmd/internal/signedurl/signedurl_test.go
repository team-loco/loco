package signedurl

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAFailedConnectionKeepsTheSignatureOutOfTheError(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	target := server.URL + "?X-Amz-Credential=AKFAKE&X-Amz-Signature=5ec2e7"
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Do(http.DefaultClient, req)
	if err == nil {
		t.Fatalf("a request to a closed server succeeded: %v", resp.Body.Close())
	}
	if strings.Contains(err.Error(), "X-Amz") {
		t.Errorf("error %q holds the signed URL", err)
	}
}

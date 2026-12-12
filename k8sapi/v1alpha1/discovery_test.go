package v1alpha1

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/private-service-names.json is also read by web/src/lib/slug.test.ts.
func TestPrivateServiceName(t *testing.T) {
	raw, err := os.ReadFile("testdata/private-service-names.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input string `json:"input"`
		Want  bool   `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, test := range cases {
		want := ""
		if test.Want {
			want = test.Input
		}
		if got := PrivateServiceName(test.Input); got != want {
			t.Errorf("PrivateServiceName(%q) = %q, want %q", test.Input, got, want)
		}
	}
}

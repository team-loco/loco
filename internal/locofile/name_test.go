package locofile

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testdata/slug.json is also read by web/src/lib/slug.test.ts.
func TestSlug(t *testing.T) {
	raw, err := os.ReadFile("testdata/slug.json")
	require.NoError(t, err)
	var cases []struct {
		Input string `json:"input"`
		Want  struct {
			Slug  string `json:"slug"`
			Label bool   `json:"label"`
		} `json:"want"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	for _, test := range cases {
		got := Slug(test.Input)
		assert.Equal(t, test.Want.Slug, got, test.Input)
		assert.Equal(t, test.Want.Label, IsDNSLabel(got), test.Input)
	}
}

func TestIsDNSLabel(t *testing.T) {
	for _, name := range []string{"web", "qa-echo", strings.Repeat("a", MaxServiceNameLength)} {
		assert.True(t, IsDNSLabel(name), name)
	}
	for _, name := range []string{
		"", "!!!", "--", "123cart", "7", "-bad-", "Checkout API", "Café", "🚀rocket",
		strings.Repeat("a", MaxServiceNameLength+1),
	} {
		assert.False(t, IsDNSLabel(name), name)
	}
}

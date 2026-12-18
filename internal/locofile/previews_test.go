package locofile

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseReadsPreviews(t *testing.T) {
	file, err := Parse([]byte(minimalFile + `previews:
  base: staging
  ttlHours: 24
  secrets: [DATABASE_URL, STRIPE_KEY]
`))
	require.NoError(t, err)
	require.NotNil(t, file.Previews)
	assert.Equal(t, "staging", file.Previews.Base)
	assert.Equal(t, int32(24), *file.Previews.TTLHours)
	assert.Equal(t, []string{"DATABASE_URL", "STRIPE_KEY"}, file.Previews.Secrets)
}

func TestParseRejectsPreviews(t *testing.T) {
	tests := []struct {
		name     string
		previews string
		want     error
	}{
		{"no base", "previews: { ttlHours: 2 }\n", ErrPreviewBaseRequired},
		{"base not a slug", "previews: { base: Staging }\n", ErrInvalidName},
		{"base is the preview key", "previews: { base: preview }\n", ErrPreviewBase},
		{"ttl zero", "previews: { base: staging, ttlHours: 0 }\n", ErrPreviewTTL},
		{"ttl past 30 days", "previews: { base: staging, ttlHours: 721 }\n", ErrPreviewTTL},
		{"secret name", "previews: { base: staging, secrets: [db-url] }\n", ErrPreviewSecret},
		{"secret twice", "previews: { base: staging, secrets: [DB, DB] }\n", ErrPreviewSecret},
		{"bucket key", "previews: { base: staging, secrets: [LOCO_BUCKET_0a1b_KEY] }\n", ErrPreviewSecretReserved},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(minimalFile + tt.previews))
			assert.ErrorIs(t, err, tt.want)
		})
	}
}

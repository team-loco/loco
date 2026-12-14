package service

import (
	"testing"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
)

func TestGetConfigReturnsTheDefaultRegionOnlyWhileItIsLive(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	const removedRegion = "jp-13-1"
	for _, region := range []string{testRegion, removedRegion} {
		dbtest.SeedRegion(t, pool, region)
	}
	if _, err := pool.Exec(t.Context(), `
INSERT INTO clusters (platforms, name, region, provider, is_active, is_default, removed_at)
VALUES (ARRAY['linux/amd64'], 'live', $1, 'kubernetes', true, false, NULL),
       (ARRAY['linux/amd64'], 'removed', $2, 'kubernetes', false, false, now())`,
		testRegion, removedRegion); err != nil {
		t.Fatal(err)
	}
	queries := genDb.New(pool)
	for configured, want := range map[string]string{testRegion: testRegion, removedRegion: "", "us-tx-1": "", "": ""} {
		server := NewConfigServer(ConfigSettings{
			APIVersion:      configAPIVersion,
			ServiceDefaults: testServiceDefaults(),
			DefaultRegion:   configured,
		}, queries)
		resp, err := server.GetConfig(t.Context(), &configv1.GetConfigRequest{})
		if err != nil {
			t.Fatalf("GetConfig with %q: %v", configured, err)
		}
		if resp.GetDefaultRegion() != want {
			t.Fatalf("default region with LOCO_DEFAULT_REGION=%q = %q, want %q",
				configured, resp.GetDefaultRegion(), want)
		}
	}
}

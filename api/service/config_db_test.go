package service

import (
	"fmt"
	"testing"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/workloadplatform"
)

func TestGetConfigDefaultRegion(t *testing.T) {
	t.Parallel()
	const (
		live        = testRegion
		otherLive   = "us-tx-1"
		offline     = "de-be-1"
		deactivated = "jp-13-1"
		removed     = "fr-idf-1"
		buildsOnly  = "gb-lnd-1"
		otherArch   = "au-nsw-1"
		unknown     = "us-ny-9"
	)
	unavailable := []string{deactivated, removed, buildsOnly, otherArch}
	for name, tt := range map[string]struct {
		clusters         []string
		configured, want string
	}{
		"set with several regions":       {[]string{live, otherLive}, live, live},
		"set and offline":                {[]string{live, offline}, offline, offline},
		"set but deactivated":            {[]string{live, deactivated}, deactivated, ""},
		"set but removed":                {[]string{live, removed}, removed, ""},
		"set but unknown":                {[]string{live}, unknown, ""},
		"unset with one region":          {append([]string{live}, unavailable...), "", live},
		"unset with one offline region":  {[]string{offline}, "", offline},
		"unset with several regions":     {[]string{live, otherLive}, "", ""},
		"unset with one of two offline":  {[]string{live, offline}, "", ""},
		"unset with two in one region":   {[]string{live, live}, "", live},
		"unset with no region":           {nil, "", ""},
		"unset with none that runs apps": {unavailable, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := dbtest.NewPool(t)
			for i, region := range tt.clusters {
				dbtest.SeedRegion(t, pool, region)
				role, platform := genDb.ClusterRoleAll, workloadplatform.AMD64
				if region == buildsOnly {
					role = genDb.ClusterRoleBuilds
				}
				if region == otherArch {
					platform = workloadplatform.ARM64
				}
				if _, err := pool.Exec(t.Context(), `
WITH cluster AS (
    INSERT INTO clusters (name, region, provider, is_active, is_default, removed_at, role, platforms)
    VALUES ($1, $2, 'kubernetes', $3, false, CASE WHEN $4 THEN now() END, $5, ARRAY[$6::text])
    RETURNING id
)
INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status)
SELECT id, now(), 'healthy' FROM cluster WHERE $7`,
					fmt.Sprintf("cluster-%d", i), region, region != deactivated && region != removed, region == removed,
					role, platform, region != offline); err != nil {
					t.Fatal(err)
				}
			}
			server := NewConfigServer(ConfigSettings{
				APIVersion: configAPIVersion, ServiceDefaults: testServiceDefaults(), DefaultRegion: tt.configured,
			}, genDb.New(pool))
			resp, err := server.GetConfig(t.Context(), &configv1.GetConfigRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if resp.GetDefaultRegion() != tt.want {
				t.Fatalf("default region = %q, want %q", resp.GetDefaultRegion(), tt.want)
			}
		})
	}
}

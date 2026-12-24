package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/workloadplatform"
)

func TestGetConfigDefaultRegion(t *testing.T) {
	t.Parallel()
	const (
		live         = testRegion
		otherLive    = "us-tx-1"
		offline      = "de-be-1"
		deactivated  = "jp-13-1"
		removed      = "fr-idf-1"
		buildsOnly   = "gb-lnd-1"
		otherArch    = "au-nsw-1"
		notConnected = "nl-nh-1"
		unknown      = "us-ny-9"
	)
	for name, tt := range map[string]struct {
		clusters         []string
		configured, want string
	}{
		"set with several regions":            {[]string{live, otherLive}, live, live},
		"set and offline":                     {[]string{live, offline}, offline, offline},
		"set but deactivated":                 {[]string{live, deactivated}, deactivated, ""},
		"set but removed":                     {[]string{live, removed}, removed, ""},
		"set but unknown":                     {[]string{live}, unknown, ""},
		"unset with one region":               {[]string{live}, "", live},
		"unset with one offline region":       {[]string{offline}, "", offline},
		"unset with two clusters in a region": {[]string{live, live}, "", live},
		"unset with several regions":          {[]string{live, otherLive}, "", ""},
		"unset with one of two offline":       {[]string{live, offline}, "", ""},
		"unset with one of two deactivated":   {[]string{live, deactivated}, "", ""},
		"unset with one of two removed":       {[]string{live, removed}, "", live},
		"unset with one of two not connected": {[]string{live, notConnected}, "", ""},
		"unset with one of two only building": {[]string{live, buildsOnly}, "", ""},
		"unset with only a deactivated one":   {[]string{deactivated}, "", ""},
		"unset with only a building one":      {[]string{buildsOnly}, "", ""},
		"unset with only another platform":    {[]string{otherArch}, "", ""},
		"unset with no region":                {nil, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := dbtest.NewPool(t)
			for i, region := range tt.clusters {
				dbtest.SeedRegion(t, pool, region)
				role, heartbeatAge := genDb.ClusterRoleAll, time.Duration(0)
				platforms := []string{string(workloadplatform.AMD64)}
				switch region {
				case buildsOnly:
					role = genDb.ClusterRoleBuilds
				case otherArch:
					platforms = []string{string(workloadplatform.ARM64)}
				case notConnected:
					platforms = []string{}
				case offline:
					heartbeatAge = time.Hour
				}
				if _, err := pool.Exec(t.Context(), `
WITH cluster AS (
    INSERT INTO clusters (name, region, provider, is_active, is_default, removed_at, role, platforms)
    VALUES ($1, $2, 'kubernetes', $3, false, CASE WHEN $4 THEN now() END, $5, $6)
    RETURNING id
)
INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status)
SELECT id, $7, 'healthy' FROM cluster WHERE $8`,
					fmt.Sprintf("cluster-%d", i), region, region != deactivated && region != removed, region == removed,
					role, platforms, time.Now().Add(-heartbeatAge), region != notConnected); err != nil {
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

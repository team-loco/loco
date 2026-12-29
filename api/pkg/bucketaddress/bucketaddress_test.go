package bucketaddress

import "testing"

func TestABucketIsALabelOfItsRegionHostOrAPathOfItsStoresHostname(t *testing.T) {
	domain := "uploads-3fa1." + RegionHost("us-ny-1", "loco.test")
	for hostname, want := range map[string]Address{
		"": {Endpoint: "https://s3.us-ny-1.loco.test", URL: "https://uploads-3fa1.s3.us-ny-1.loco.test"},
		"s3-us-ny-1.loco.test": {
			Endpoint: "https://s3-us-ny-1.loco.test", URL: "https://s3-us-ny-1.loco.test/uploads-3fa1", PathStyle: true,
		},
	} {
		if got := Of(domain, hostname); got != want {
			t.Errorf("Of(%q, %q) = %+v, want %+v", domain, hostname, got, want)
		}
	}
}

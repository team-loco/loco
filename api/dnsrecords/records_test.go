package dnsrecords

import (
	"reflect"
	"testing"
)

const (
	testAppsWildcard   = "*.apps.test"
	testBucketWildcard = "*.s3.us-ca-1.apps.test"
	testAppsObject     = "wildcard.apps.test"
	testBucketObject   = "wildcard.s3.us-ca-1.apps.test"
	testDomain         = "apps.test"
	testRegion         = "us-ca-1"
	testOtherRegion    = "us-nj-1"
	testIP             = "203.0.113.7"
	testIPOldest       = "203.0.113.1"
	testIPNewer        = "203.0.113.2"
	testIPv6           = "2001:db8::7"
	testHostname       = "lb.example.net"
)

func TestDesired(t *testing.T) {
	cases := []struct {
		name     string
		clusters []Cluster
		want     []Record
	}{
		{
			name: "an IPv4 address takes an A record",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{testIP}},
			},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}}},
		},
		{
			name: "IPv4 and IPv6 addresses take an A and an AAAA record",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain},
				Addresses: []string{testIPv6, "203.0.113.8", testIP},
			}},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP, "203.0.113.8"}},
				{Name: testAppsWildcard, Type: TypeAAAA, Targets: []string{testIPv6}},
			},
		},
		{
			name: "an IPv4-mapped IPv6 address takes the A record",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{"::ffff:203.0.113.7"}},
			},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}}},
		},
		{
			name: "a hostname takes a CNAME, which leaves no room for the IPs",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain},
				Addresses: []string{testIP, "lb-b.example.net", "lb-a.example.net"},
			}},
			want: []Record{{Name: testAppsWildcard, Type: TypeCNAME, Targets: []string{"lb-a.example.net"}}},
		},
		{
			name: "each app domain gets its wildcard",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain, "other.test"}, Addresses: []string{testIP},
			}},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}},
				{Name: "*.other.test", Type: TypeA, Targets: []string{testIP}},
			},
		},
		{
			name: "an object store adds the region's bucket wildcard under each domain",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain, "other.test"}, ObjectStore: true,
				Addresses: []string{testHostname},
			}},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeCNAME, Targets: []string{testHostname}},
				{Name: "*.other.test", Type: TypeCNAME, Targets: []string{testHostname}},
				{Name: testBucketWildcard, Type: TypeCNAME, Targets: []string{testHostname}},
				{Name: "*.s3.us-ca-1.other.test", Type: TypeCNAME, Targets: []string{testHostname}},
			},
		},
		{
			name: "the oldest cluster serving a domain holds its wildcard",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{testIPOldest}},
				{Region: testOtherRegion, Domains: []string{testDomain}, Addresses: []string{testIPNewer}},
			},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPOldest}}},
		},
		{
			name: "a cluster with no address yet leaves the wildcard to the next oldest",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, ObjectStore: true},
				{Region: testOtherRegion, Domains: []string{testDomain}, Addresses: []string{testIPNewer}},
			},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPNewer}}},
		},
		{
			name: "each region's bucket wildcard points at its own object store",
			clusters: []Cluster{
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPOldest},
				},
				{
					Region:      testOtherRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPNewer},
				},
			},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPOldest}},
				{Name: testBucketWildcard, Type: TypeA, Targets: []string{testIPOldest}},
				{Name: "*.s3.us-nj-1.apps.test", Type: TypeA, Targets: []string{testIPNewer}},
			},
		},
		{
			name: "a region's bucket wildcard skips its clusters without an object store",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{testIPOldest}},
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPNewer},
				},
			},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPOldest}},
				{Name: testBucketWildcard, Type: TypeA, Targets: []string{testIPNewer}},
			},
		},
		{
			name:     "no clusters need no records",
			clusters: nil,
			want:     []Record{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Desired(tc.clusters); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Desired() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

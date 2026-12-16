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
	testIPFirst        = "203.0.113.1"
	testIPSecond       = "203.0.113.2"
	testIPv6           = "2001:db8::7"
	testHostname       = "lb.example.net"
	testLoopback       = "127.0.0.1"
)

var testAllowed = []string{"test"}

func TestDesired(t *testing.T) {
	cases := []struct {
		name     string
		clusters []Cluster
		allowed  []string
		want     []Record
		refused  []string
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
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{"::ffff:" + testIP}},
			},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}}},
		},
		{
			name: "a hostname takes a CNAME, which leaves no room for the IPs",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain},
				Addresses: []string{testIP, "lb-b.example.net", "LB-A.Example.net."},
			}},
			want: []Record{{Name: testAppsWildcard, Type: TypeCNAME, Targets: []string{"lb-a.example.net"}}},
		},
		{
			name: "a private IP is a target",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{"10.0.0.7"}},
			},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{"10.0.0.7"}}},
		},
		{
			name: "loopback, link-local, unspecified and multicast IPs are refused targets",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain},
				Addresses: []string{
					testLoopback, "::1", "169.254.1.1", "fe80::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", testIP,
				},
			}},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}}},
			refused: []string{
				"0.0.0.0", testLoopback, "169.254.1.1", "224.0.0.1", "::", "::1", "fe80::1", "ff02::1",
			},
		},
		{
			name: "a cluster with only refused targets leaves its names to the next cluster",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{testLoopback}},
				{Region: testOtherRegion, Domains: []string{testDomain}, Addresses: []string{testIPSecond}},
			},
			want:    []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPSecond}}},
			refused: []string{testLoopback},
		},
		{
			name: "a name outside the allowed domains is refused",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain, "bank.example", "Other.Test."},
				Addresses: []string{testIP},
			}},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}},
				{Name: "*.other.test", Type: TypeA, Targets: []string{testIP}},
			},
			refused: []string{"*.bank.example"},
		},
		{
			name:    "a suffix that is not a whole label is outside the allowed domain",
			allowed: []string{testDomain},
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{"bad" + testDomain}, Addresses: []string{testIP}},
			},
			want:    []Record{},
			refused: []string{"*.badapps.test"},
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
			name: "the first cluster serving a domain holds its wildcard",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{testIPFirst}},
				{Region: testOtherRegion, Domains: []string{testDomain}, Addresses: []string{testIPSecond}},
			},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPFirst}}},
		},
		{
			name: "a cluster with no address yet leaves its names to the next cluster",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, ObjectStore: true},
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPSecond},
				},
			},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPSecond}},
				{Name: testBucketWildcard, Type: TypeA, Targets: []string{testIPSecond}},
			},
		},
		{
			name: "each region's bucket wildcard points at its own cluster",
			clusters: []Cluster{
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPFirst},
				},
				{
					Region: testOtherRegion, Domains: []string{testDomain}, ObjectStore: true,
					Addresses: []string{testIPSecond},
				},
			},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPFirst}},
				{Name: testBucketWildcard, Type: TypeA, Targets: []string{testIPFirst}},
				{Name: "*.s3.us-nj-1.apps.test", Type: TypeA, Targets: []string{testIPSecond}},
			},
		},
		{
			name: "a region whose first cluster runs no object store gets no bucket wildcard, as placement refuses buckets",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{testIPFirst}},
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPSecond},
				},
			},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPFirst}}},
		},
		{
			name:     "no clusters need no records",
			clusters: nil,
			want:     []Record{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allowed := tc.allowed
			if allowed == nil {
				allowed = testAllowed
			}
			got, refused := Desired(tc.clusters, allowed)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Desired() records = %+v, want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(refused, tc.refused) {
				t.Fatalf("Desired() refused = %v, want %v", refused, tc.refused)
			}
		})
	}
}

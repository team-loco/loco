package dnsrecords

import (
	"reflect"
	"slices"
	"testing"
)

const (
	testAppsWildcard   = "*.apps.test"
	testS3Address      = "s3.us-ca-1.apps.test"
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
		// idle lists the clusters that are not serving.
		idle     []int
		want     []Record
		refused  []string
		shadowed []string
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
			want:     []Record{{Name: testAppsWildcard, Type: TypeCNAME, Targets: []string{"lb-a.example.net"}}},
			shadowed: []string{testIP},
		},
		{
			name: "a hostname that is not a DNS name is refused",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain},
				Addresses: []string{"lb_a.example.net", "-lb.example.net", testIP},
			}},
			want:    []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}}},
			refused: []string{"-lb.example.net", "lb_a.example.net"},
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
			name: "an object store adds the region's S3 address and bucket wildcard under each domain",
			clusters: []Cluster{{
				Region: testRegion, Domains: []string{testDomain, "other.test"}, ObjectStore: true,
				Addresses: []string{testHostname},
			}},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeCNAME, Targets: []string{testHostname}},
				{Name: "*.other.test", Type: TypeCNAME, Targets: []string{testHostname}},
				{Name: testBucketWildcard, Type: TypeCNAME, Targets: []string{testHostname}},
				{Name: "*.s3.us-ca-1.other.test", Type: TypeCNAME, Targets: []string{testHostname}},
				{Name: testS3Address, Type: TypeCNAME, Targets: []string{testHostname}},
				{Name: "s3.us-ca-1.other.test", Type: TypeCNAME, Targets: []string{testHostname}},
			},
		},
		{
			name:    "an object store with a hostname adds that name alone, under an allowed domain only",
			allowed: []string{testDomain},
			clusters: []Cluster{
				{
					Region: testRegion, Domains: []string{testDomain}, ObjectStore: true,
					ObjectStoreHostname: "s3-us-ca-1.apps.test", Addresses: []string{testIPFirst},
				},
				{
					Region: testOtherRegion, Domains: []string{testDomain}, ObjectStore: true,
					ObjectStoreHostname: "s3.other.test", Addresses: []string{testIPSecond},
				},
			},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPFirst}},
				{Name: "s3-us-ca-1.apps.test", Type: TypeA, Targets: []string{testIPFirst}},
			},
			refused: []string{"s3.other.test"},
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
				{Name: testS3Address, Type: TypeA, Targets: []string{testIPSecond}},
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
				{Name: testS3Address, Type: TypeA, Targets: []string{testIPFirst}},
				{Name: "s3.us-nj-1.apps.test", Type: TypeA, Targets: []string{testIPSecond}},
			},
		},
		{
			name: "a region's bucket wildcard goes to its first cluster with an object store",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{testIPFirst}},
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPSecond},
				},
			},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPFirst}},
				{Name: testBucketWildcard, Type: TypeA, Targets: []string{testIPSecond}},
				{Name: testS3Address, Type: TypeA, Targets: []string{testIPSecond}},
			},
		},
		{
			name: "a region that is no DNS label gets no bucket wildcard",
			clusters: []Cluster{
				{Region: "US_CA", Domains: []string{testDomain}, ObjectStore: true, Addresses: []string{testIP}},
			},
			want:    []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}}},
			refused: []string{"region US_CA"},
		},
		{
			name: "a lone cluster that is not serving keeps its records",
			clusters: []Cluster{
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPFirst},
				},
			},
			idle: []int{0},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPFirst}},
				{Name: testBucketWildcard, Type: TypeA, Targets: []string{testIPFirst}},
				{Name: testS3Address, Type: TypeA, Targets: []string{testIPFirst}},
			},
		},
		{
			name: "a serving cluster takes the records of an older one that is not serving",
			clusters: []Cluster{
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPFirst},
				},
				{
					Region:      testRegion,
					Domains:     []string{testDomain},
					ObjectStore: true,
					Addresses:   []string{testIPSecond},
				},
			},
			idle: []int{0},
			want: []Record{
				{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPSecond}},
				{Name: testBucketWildcard, Type: TypeA, Targets: []string{testIPSecond}},
				{Name: testS3Address, Type: TypeA, Targets: []string{testIPSecond}},
			},
		},
		{
			name: "among clusters that are not serving the newest keeps a name",
			clusters: []Cluster{
				{Region: testRegion, Domains: []string{testDomain}, Addresses: []string{testIPFirst}},
				{Region: testOtherRegion, Domains: []string{testDomain}, Addresses: []string{testIPSecond}},
			},
			idle: []int{0, 1},
			want: []Record{{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIPSecond}}},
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
			clusters := slices.Clone(tc.clusters)
			for i := range clusters {
				clusters[i].Serving = !slices.Contains(tc.idle, i)
			}
			plan := Desired(clusters, allowed)
			if !reflect.DeepEqual(plan.Records, tc.want) {
				t.Fatalf("Desired() records = %+v, want %+v", plan.Records, tc.want)
			}
			if !reflect.DeepEqual(plan.Refused, tc.refused) {
				t.Fatalf("Desired() refused = %v, want %v", plan.Refused, tc.refused)
			}
			if !reflect.DeepEqual(plan.Shadowed, tc.shadowed) {
				t.Fatalf("Desired() shadowed = %v, want %v", plan.Shadowed, tc.shadowed)
			}
		})
	}
}

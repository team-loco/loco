// Package dnsrecords publishes the DNS records that point the app wildcards, the S3 addresses and the bucket
// wildcards at the workers' gateways, as external-dns DNSEndpoint objects in the control plane's cluster.
package dnsrecords

import (
	"cmp"
	"net/netip"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/team-loco/loco/api/pkg/bucketaddress"
)

// Record types.
const (
	TypeA     = "A"
	TypeAAAA  = "AAAA"
	TypeCNAME = "CNAME"
)

const wildcardPrefix = "*."

// Cluster is a worker that runs apps and is not removed, as the records need it.
type Cluster struct {
	Region      string
	Domains     []string
	ObjectStore bool
	// ObjectStoreHostname is the one name the cluster's object store answers at, empty for its region's S3 names.
	ObjectStoreHostname string
	// Addresses are the IPs and hostnames in the status of the cluster's Gateway.
	Addresses []string
	// Serving clusters are active and heard from recently; see cluster_is_serving.
	Serving bool
}

// Record is one DNS record set: a name, its type and what it points at.
type Record struct {
	Name    string
	Type    string
	Targets []string
}

// Plan is the records the clusters need and what Desired left out.
type Plan struct {
	Records []Record
	// Refused are the names outside the allowed domains, the addresses no record may point at and the
	// regions that are no DNS label, whose bucket names could not exist.
	Refused []string
	// Shadowed are the IPs a cluster reported beside a hostname, which takes the CNAME.
	Shadowed []string
}

// Desired returns the records the clusters need, sorted by name and type. clusters is in placement order.
// Serving clusters claim names first, in that order; a name no serving cluster claims stays with the newest
// cluster that reports it, so a paused or silent cluster keeps its records until a serving one takes them.
// Each app domain's wildcard goes to its first claimant. Each region's S3 address and bucket wildcard, which
// does not match the address, go to the region's first claimant that runs an object store, the only clusters
// that hold buckets. An object store with a hostname claims that name and none of its region's. A cluster
// with no address a record may point at claims nothing. Only names under allowed are published.
func Desired(clusters []Cluster, allowed []string) Plan {
	var plan Plan
	owners := map[string][]string{}
	claim := func(name string, targets []string) {
		if !under(name, allowed) {
			plan.Refused = append(plan.Refused, name)
			return
		}
		if _, held := owners[name]; !held {
			owners[name] = targets
		}
	}
	for _, cluster := range claimOrder(clusters) {
		targets, refused, shadowed := usableTargets(cluster.Addresses)
		plan.Refused = append(plan.Refused, refused...)
		plan.Shadowed = append(plan.Shadowed, shadowed...)
		if len(targets) == 0 {
			continue
		}
		bucketRegion := cluster.ObjectStore && len(validation.IsDNS1123Label(cluster.Region)) == 0
		if cluster.ObjectStore && !bucketRegion {
			plan.Refused = append(plan.Refused, "region "+cluster.Region)
		}
		if bucketRegion && cluster.ObjectStoreHostname != "" {
			claim(normalize(cluster.ObjectStoreHostname), targets)
		}
		for _, domain := range cluster.Domains {
			domain = normalize(domain)
			claim(wildcardPrefix+domain, targets)
			if bucketRegion && cluster.ObjectStoreHostname == "" {
				endpoint := bucketaddress.RegionHost(cluster.Region, domain)
				claim(endpoint, targets)
				claim(wildcardPrefix+endpoint, targets)
			}
		}
	}
	plan.Records = make([]Record, 0, len(owners))
	for name, targets := range owners {
		plan.Records = append(plan.Records, recordsAt(name, targets)...)
	}
	slices.SortFunc(plan.Records, func(a, b Record) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Type, b.Type))
	})
	plan.Refused = sortedUnique(plan.Refused)
	plan.Shadowed = sortedUnique(plan.Shadowed)
	return plan
}

// claimOrder puts the serving clusters first in placement order, then the others newest first.
func claimOrder(clusters []Cluster) []Cluster {
	ordered := make([]Cluster, 0, len(clusters))
	var idle []Cluster
	for _, cluster := range clusters {
		if cluster.Serving {
			ordered = append(ordered, cluster)
			continue
		}
		idle = append(idle, cluster)
	}
	slices.Reverse(idle)
	return append(ordered, idle...)
}

// under reports whether name is one of the allowed domains or below one.
func under(name string, allowed []string) bool {
	return slices.ContainsFunc(allowed, func(domain string) bool {
		domain = normalize(domain)
		return name == domain || strings.HasSuffix(name, "."+domain)
	})
}

// usableTargets returns the addresses a public record may point at, normalized, the ones it refuses and
// the IPs a hostname shadows. It refuses a hostname that is not a DNS name and loopback, link-local,
// unspecified and multicast IPs, which never reach a gateway from the internet. A hostname takes a CNAME,
// which allows no other record beside it, so any hostname shadows the IPs.
func usableTargets(addresses []string) ([]string, []string, []string) {
	var ips, hostnames, refused []string
	for _, address := range addresses {
		ip, err := netip.ParseAddr(address)
		if err != nil {
			hostname := normalize(address)
			if len(validation.IsDNS1123Subdomain(hostname)) > 0 {
				refused = append(refused, address)
				continue
			}
			hostnames = append(hostnames, hostname)
			continue
		}
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			refused = append(refused, address)
			continue
		}
		ips = append(ips, ip.String())
	}
	if len(hostnames) > 0 {
		return hostnames, refused, ips
	}
	return ips, refused, nil
}

// normalize lowercases a DNS name and drops its trailing dot.
func normalize(name string) string {
	return strings.TrimSuffix(strings.ToLower(name), ".")
}

// recordsAt points name at targets: the first hostname takes a CNAME; otherwise IPv4 addresses take an A
// record and IPv6 ones an AAAA.
func recordsAt(name string, targets []string) []Record {
	var v4, v6, hostnames []string
	for _, target := range targets {
		ip, err := netip.ParseAddr(target)
		switch {
		case err != nil:
			hostnames = append(hostnames, target)
		case ip.Is4():
			v4 = append(v4, target)
		default:
			v6 = append(v6, target)
		}
	}
	if len(hostnames) > 0 {
		return []Record{{Name: name, Type: TypeCNAME, Targets: []string{slices.Min(hostnames)}}}
	}
	var records []Record
	if len(v4) > 0 {
		records = append(records, Record{Name: name, Type: TypeA, Targets: sortedUnique(v4)})
	}
	if len(v6) > 0 {
		records = append(records, Record{Name: name, Type: TypeAAAA, Targets: sortedUnique(v6)})
	}
	return records
}

func sortedUnique(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}

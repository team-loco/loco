// Package dnsrecords publishes the DNS records that point the app and bucket wildcards at the workers'
// gateways, as external-dns DNSEndpoint objects in the control plane's cluster.
package dnsrecords

import (
	"cmp"
	"net/netip"
	"slices"
	"strings"

	"github.com/team-loco/loco/api/pkg/appdomain"
)

// Record types.
const (
	TypeA     = "A"
	TypeAAAA  = "AAAA"
	TypeCNAME = "CNAME"
)

const wildcardPrefix = "*."

// Cluster is a worker that serves apps, as the records need it.
type Cluster struct {
	Region      string
	Domains     []string
	ObjectStore bool
	// Addresses are the IPs and hostnames in the status of the cluster's Gateway.
	Addresses []string
}

// Record is one DNS record set: a name, its type and what it points at.
type Record struct {
	Name    string
	Type    string
	Targets []string
}

// Desired returns the records the clusters need, sorted by name and type, and the names and targets it
// refused. clusters is in placement order, and a cluster with no address a record may point at is skipped.
// Each app domain's wildcard points at the first cluster serving it. A region's bucket wildcards point at
// the region's first cluster, which takes its buckets, when it runs an object store. Only names under
// allowed are published.
func Desired(clusters []Cluster, allowed []string) ([]Record, []string) {
	owners := map[string][]string{}
	regions := map[string]bool{}
	var refused []string
	claim := func(name string, targets []string) {
		if !under(name, allowed) {
			refused = append(refused, name)
			return
		}
		if _, held := owners[name]; !held {
			owners[name] = targets
		}
	}
	for _, cluster := range clusters {
		targets, bad := usableTargets(cluster.Addresses)
		refused = append(refused, bad...)
		if len(targets) == 0 {
			continue
		}
		regionCluster := !regions[cluster.Region]
		regions[cluster.Region] = true
		for _, domain := range cluster.Domains {
			domain = normalize(domain)
			claim(wildcardPrefix+domain, targets)
			if regionCluster && cluster.ObjectStore {
				claim(wildcardPrefix+appdomain.S3Label+"."+cluster.Region+"."+domain, targets)
			}
		}
	}
	records := make([]Record, 0, len(owners))
	for name, targets := range owners {
		records = append(records, recordsAt(name, targets)...)
	}
	slices.SortFunc(records, func(a, b Record) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Type, b.Type))
	})
	slices.Sort(refused)
	return records, slices.Compact(refused)
}

// under reports whether name is one of the allowed domains or below one.
func under(name string, allowed []string) bool {
	return slices.ContainsFunc(allowed, func(domain string) bool {
		domain = normalize(domain)
		return name == domain || strings.HasSuffix(name, "."+domain)
	})
}

// usableTargets returns the normalized addresses a public record may point at, and the ones it refuses:
// loopback, link-local, unspecified and multicast IPs, which never reach a gateway from the internet.
func usableTargets(addresses []string) ([]string, []string) {
	var usable, refused []string
	for _, address := range addresses {
		ip, err := netip.ParseAddr(address)
		if err != nil {
			if hostname := normalize(address); hostname != "" {
				usable = append(usable, hostname)
			}
			continue
		}
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			refused = append(refused, address)
			continue
		}
		usable = append(usable, ip.String())
	}
	return usable, refused
}

// normalize lowercases a DNS name and drops its trailing dot.
func normalize(name string) string {
	return strings.TrimSuffix(strings.ToLower(name), ".")
}

// recordsAt points name at targets. A hostname takes a CNAME, which allows no other record beside it,
// so the first hostname wins over IPs; otherwise IPv4 addresses take an A record and IPv6 ones an AAAA.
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

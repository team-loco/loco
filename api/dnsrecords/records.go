// Package dnsrecords publishes the DNS records that point the app and bucket wildcards at the workers'
// gateways, as external-dns DNSEndpoint objects in the control plane's cluster.
package dnsrecords

import (
	"cmp"
	"net/netip"
	"slices"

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

// Desired returns the records the clusters need, sorted by name and type. clusters is ordered oldest
// first. Each app domain's wildcard points at the oldest cluster serving it, and each region's bucket
// wildcard under a domain at the region's oldest cluster that runs an object store and serves it.
func Desired(clusters []Cluster) []Record {
	owners := map[string]Cluster{}
	for _, cluster := range clusters {
		if len(cluster.Addresses) == 0 {
			continue
		}
		for _, domain := range cluster.Domains {
			claim(owners, wildcardPrefix+domain, cluster)
			if cluster.ObjectStore {
				claim(owners, wildcardPrefix+appdomain.S3Label+"."+cluster.Region+"."+domain, cluster)
			}
		}
	}
	records := make([]Record, 0, len(owners))
	for name, cluster := range owners {
		records = append(records, recordsAt(name, cluster.Addresses)...)
	}
	slices.SortFunc(records, func(a, b Record) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Type, b.Type))
	})
	return records
}

// claim gives name to cluster unless an older cluster already holds it.
func claim(owners map[string]Cluster, name string, cluster Cluster) {
	if _, held := owners[name]; !held {
		owners[name] = cluster
	}
}

// recordsAt points name at addresses. A hostname takes a CNAME, which allows no other record beside it,
// so the first hostname wins over IPs; otherwise IPv4 addresses take an A record and IPv6 ones an AAAA.
func recordsAt(name string, addresses []string) []Record {
	var v4, v6, hostnames []string
	for _, address := range addresses {
		ip, err := netip.ParseAddr(address)
		switch {
		case err != nil:
			hostnames = append(hostnames, address)
		case ip.Unmap().Is4():
			v4 = append(v4, ip.Unmap().String())
		default:
			v6 = append(v6, ip.String())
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

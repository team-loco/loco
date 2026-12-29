// Package bucketaddress derives where S3 clients reach a bucket.
package bucketaddress

import (
	"strings"

	"github.com/team-loco/loco/api/pkg/appdomain"
)

const scheme = "https://"

// Address is where S3 clients reach one bucket.
type Address struct {
	// Endpoint is the base URL clients take, without the bucket's name.
	Endpoint string
	// URL is the bucket's own address.
	URL string
	// PathStyle clients send the bucket's name in the path instead of the host.
	PathStyle bool
}

// RegionHost is the S3 host of a region under an app domain its cluster serves; each bucket is the label in
// front of it. App domains span regions, so the host names the region.
func RegionHost(region, appDomain string) string {
	return appdomain.S3Label + "." + region + "." + appDomain
}

// Of returns the address of the bucket whose domain is <bucket>.<region host>. storeHostname is the one
// hostname of the store that holds it, or empty for a store that answers at its region host.
func Of(domain, storeHostname string) Address {
	bucket, host, _ := strings.Cut(domain, ".")
	if storeHostname != "" {
		endpoint := scheme + storeHostname
		return Address{Endpoint: endpoint, URL: endpoint + "/" + bucket, PathStyle: true}
	}
	return Address{Endpoint: scheme + host, URL: scheme + domain}
}

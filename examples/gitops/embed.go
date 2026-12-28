// Package gitops is the example Flux repository.
package gitops

import "embed"

// Files holds the starter values and Secrets of both clusters.
//
//go:embed control-plane/loco-control-plane.yaml control-plane/secrets worker/loco-worker.yaml
var Files embed.FS

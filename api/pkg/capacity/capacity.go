// Package capacity holds the free room a cluster's agent reports for each of its nodes.
package capacity

// Node is the room one schedulable node had free in the cluster's latest capacity report.
type Node struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	CPU      int64  `json:"cpuMillicores"`
	Memory   int64  `json:"memoryBytes"`
	Pods     int64  `json:"pods"`
}

package clickhouse

import (
	"slices"
	"strings"
)

// tenancyScope selects the records of a workspace, optionally of one environment and of some
// resources. A bucket's records carry no workspace or environment and its S3 name as resource.
type tenancyScope struct {
	workspaceID, environmentID string
	resourceIDs                []string
}

// bucket reports whether the scope holds buckets.
func (s tenancyScope) bucket() bool {
	return s.workspaceID == ""
}

func (s tenancyScope) where(b binder) string {
	parts := []string{workspaceColumn + " = " + b.str(s.workspaceID)}
	if s.environmentID != "" {
		parts = append(parts, environmentColumn+" = "+b.str(s.environmentID))
	}
	if len(s.resourceIDs) > 0 {
		parts = append(parts, columnIn(resourceColumn, s.resourceIDs, b))
	}
	return strings.Join(parts, " AND ")
}

// tenancyScopes splits a read of resourceIDs, or of the whole workspace when there are none, into
// the workspace's own records and the records of the buckets among them, or of every bucket in
// bucketNames for the whole workspace. bucketNames maps resource ID to S3 names, one per
// environment that holds the bucket.
func tenancyScopes(
	workspaceID, environmentID string,
	resourceIDs []string,
	bucketNames map[string][]string,
) []tenancyScope {
	own := tenancyScope{workspaceID: workspaceID, environmentID: environmentID}
	var buckets tenancyScope
	for _, id := range resourceIDs {
		if names, ok := bucketNames[id]; ok {
			buckets.resourceIDs = append(buckets.resourceIDs, names...)
		} else {
			own.resourceIDs = append(own.resourceIDs, id)
		}
	}
	if len(resourceIDs) == 0 {
		for _, names := range bucketNames {
			buckets.resourceIDs = append(buckets.resourceIDs, names...)
		}
		// map order varies; a sorted list keeps the query text stable
		slices.Sort(buckets.resourceIDs)
	}
	var scopes []tenancyScope
	if len(own.resourceIDs) > 0 || len(resourceIDs) == 0 {
		scopes = append(scopes, own)
	}
	if len(buckets.resourceIDs) > 0 {
		scopes = append(scopes, buckets)
	}
	return scopes
}

func tenancyWhere(scopes []tenancyScope, b binder) string {
	if len(scopes) == 1 {
		return scopes[0].where(b)
	}
	clauses := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		clauses = append(clauses, "("+scope.where(b)+")")
	}
	return "(" + strings.Join(clauses, " OR ") + ")"
}

// bucketResources maps each bucket's S3 name back to its resource ID.
func bucketResources(bucketNames map[string][]string) map[string]string {
	resources := make(map[string]string, len(bucketNames))
	for id, names := range bucketNames {
		for _, name := range names {
			resources[name] = id
		}
	}
	return resources
}

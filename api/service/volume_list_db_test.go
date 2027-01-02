package service

import (
	"slices"
	"testing"

	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// listNames lists the workspace as a caller who reads it, and returns the names in order.
func (f *volumeFixture) listNames(
	t *testing.T, req *resourcev1.ListWorkspaceResourcesRequest,
) ([]string, *resourcev1.ListWorkspaceResourcesResponse) {
	t.Helper()
	req.WorkspaceId = f.workspaceID(t).String()
	req.OrderBy = resourcev1.ResourceOrder_RESOURCE_ORDER_NAME
	req.IncludeTotalCount, req.IncludeFacets = true, true
	response, err := f.resources.ListWorkspaceResources(f.as(t, genDb.ScopeRead), req)
	if err != nil {
		t.Fatalf("list resources: %v", err)
	}
	names := make([]string, 0, len(response.GetResources()))
	for _, resource := range response.GetResources() {
		names = append(names, resource.GetName())
	}
	return names, response
}

func volumesByType(response *resourcev1.ListWorkspaceResourcesResponse) (total int32) {
	for _, count := range response.GetFacets().GetTypes() {
		if count.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME {
			total += count.GetCount()
		}
	}
	return total
}

func regionCounted(response *resourcev1.ListWorkspaceResourcesResponse) (total int32) {
	for _, count := range response.GetFacets().GetRegions() {
		total += count.GetCount()
	}
	return total
}

func statusCounted(response *resourcev1.ListWorkspaceResourcesResponse) (total int32) {
	for _, count := range response.GetFacets().GetStatuses() {
		total += count.GetCount()
	}
	return total + response.GetFacets().GetNotDeployed()
}

func TestListWorkspaceResourcesLeavesOutAttachedVolumes(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.attach(t)
	staging := f.addStagingEnvironment(t)
	hiding := func(query, environmentID string) *resourcev1.ListWorkspaceResourcesRequest {
		return &resourcev1.ListWorkspaceResourcesRequest{
			Query: query, AttachedVolumesEnvironmentId: environmentID, HideAttachedVolumes: true,
		}
	}

	names, response := f.listNames(t, hiding("", f.envID.String()))
	if slices.Contains(names, testVolumeSlug) || int(response.GetTotalCount()) != len(names) {
		t.Errorf("listed %v of %d, want the attached volume left out", names, response.GetTotalCount())
	}
	if attached := response.GetFacets().GetAttachedVolumes(); attached != 1 {
		t.Errorf("attached volumes = %d, want 1", attached)
	}
	if counted := volumesByType(response); counted != 1 {
		t.Errorf("volumes counted by type = %d, want the attached one too", counted)
	}
	_, all := f.listNames(t, &resourcev1.ListWorkspaceResourcesRequest{AttachedVolumesEnvironmentId: f.envID.String()})
	if got, want := regionCounted(response), regionCounted(all)-1; got != want {
		t.Errorf("resources counted by region = %d, want %d without the attached volume", got, want)
	}
	if got, want := statusCounted(response), statusCounted(all)-1; got != want {
		t.Errorf("resources counted by status = %d, want %d without the attached volume", got, want)
	}

	names, _ = f.listNames(t, &resourcev1.ListWorkspaceResourcesRequest{
		Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME, AttachedVolumesEnvironmentId: f.envID.String(),
	})
	if !slices.Equal(names, []string{testVolumeSlug}) {
		t.Errorf("volumes = %v, want the attached one", names)
	}

	// The volume is not in staging, so where it is mounted decides.
	if names, _ = f.listNames(t, hiding("", staging.String())); slices.Contains(names, testVolumeSlug) {
		t.Errorf("staging lists %v, want the volume left out", names)
	}

	// In production and staging, mounted in production only.
	f.exec(t, `INSERT INTO resource_environments
		SELECT (jsonb_populate_record(NULL::resource_environments,
			to_jsonb(x) || jsonb_build_object('environment_id', $2::uuid))).*
		FROM resource_environments x WHERE x.resource_id = $1`, f.volumeID, staging)
	if names, _ = f.listNames(t, hiding("", f.envID.String())); slices.Contains(names, testVolumeSlug) {
		t.Errorf("production lists %v, want the volume it mounts left out", names)
	}
	dev := f.addEnvironment(t, "dev")
	if names, _ = f.listNames(t, hiding("", dev.String())); !slices.Contains(names, testVolumeSlug) {
		t.Errorf("dev lists %v, want the volume that one of its environments does not mount", names)
	}
	names, _ = f.listNames(t, hiding(testVolumeSlug, staging.String()))
	if !slices.Equal(names, []string{testVolumeSlug}) {
		t.Errorf("searching in staging lists %v, want no service that mounts the volume elsewhere", names)
	}

	names, response = f.listNames(t, hiding(testVolumeSlug, f.envID.String()))
	if len(names) != 1 || names[0] == testVolumeSlug {
		t.Fatalf("searching the volume's name lists %v, want the service that mounts it", names)
	}
	var mounted string
	for _, environment := range response.GetResources()[0].GetEnvironments() {
		if environment.GetEnvironmentId() == f.envID.String() {
			mounted = environment.GetAttachedVolume().GetVolumeName()
		}
	}
	if mounted != testVolumeSlug {
		t.Errorf("attached volume = %q, want %q", mounted, testVolumeSlug)
	}

	if err := f.saveVolume(t, nil); err != nil {
		t.Fatal(err)
	}
	if names, _ = f.listNames(t, hiding("", f.envID.String())); !slices.Contains(names, testVolumeSlug) {
		t.Errorf("listed %v, want the detached volume", names)
	}
}

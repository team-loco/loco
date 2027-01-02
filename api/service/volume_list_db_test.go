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
	for _, count := range response.GetFacets().GetTypes() {
		if count.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME && count.GetCount() != 1 {
			t.Errorf("volumes counted by type = %d, want the attached one too", count.GetCount())
		}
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

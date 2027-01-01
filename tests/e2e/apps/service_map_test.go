package apps

import (
	"testing"

	"google.golang.org/protobuf/proto"

	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestServiceMapArrangementIsSharedByTheEnvironment(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		EnvironmentId: w.EnvironmentID,
		WorkspaceId:   w.ID, Name: "mapped", Type: resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
			Regions: map[string]*resourcev1.RegionTarget{p.Region: {Enabled: true, MinReplicas: 1, MaxReplicas: 1}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	box := &environmentv1.ServiceMapBox{
		ResourceId: created.GetResourceId(),
		Position:   &environmentv1.ServiceMapPosition{X: -120, Y: 40},
		Icon:       environmentv1.ServiceMapIcon_SERVICE_MAP_ICON_API,
	}
	internet := &environmentv1.ServiceMapPosition{X: -400, Y: 60}
	if _, err = p.User.Environment.SaveServiceMapBoxes(t.Context(), &environmentv1.SaveServiceMapBoxesRequest{
		EnvironmentId: w.EnvironmentID, Boxes: []*environmentv1.ServiceMapBox{box}, Internet: internet,
	}); err != nil {
		t.Fatal(err)
	}

	reader := inviteLifecycleUser(t, p.User, w.OrgID, "service-map@test.local")
	grantLifecycleWorkspace(t, w.ID, reader.id, "read")
	got, err := reader.session.Environment.ListServiceMapBoxes(t.Context(),
		&environmentv1.ListServiceMapBoxesRequest{EnvironmentId: w.EnvironmentID})
	if err != nil {
		t.Fatal(err)
	}
	if boxes := got.GetBoxes(); len(boxes) != 1 || !proto.Equal(boxes[0], box) {
		t.Errorf("boxes = %v, want %v", boxes, box)
	}
	if !proto.Equal(got.GetInternet(), internet) {
		t.Errorf("the Internet is at %v, want %v", got.GetInternet(), internet)
	}
}

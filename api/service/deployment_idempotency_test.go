package service

import (
	"bytes"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func hashedRequest(regions []string, key string, port int32) *deploymentv1.CreateDeploymentRequest {
	service := imageService()
	service.Port = &port
	return &deploymentv1.CreateDeploymentRequest{
		ResourceId:     uuid.NewString(),
		EnvironmentId:  uuid.NewString(),
		Regions:        regions,
		Spec:           &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
		IdempotencyKey: key,
	}
}

func TestIdempotencyKeyRules(t *testing.T) {
	t.Parallel()
	for key, valid := range map[string]bool{
		"":                      true,
		uuid.NewString():        true,
		"deploy_1-A":            true,
		strings.Repeat("k", 64): true,
		strings.Repeat("k", 65): false,
		"deploy 1":              false,
		"deploy/1":              false,
		"dépl":                  false,
	} {
		req := hashedRequest([]string{testRegion}, key, 8080)
		if err := protovalidate.Validate(req); (err == nil) != valid {
			t.Errorf("key %q: err = %v, want valid %v", key, err, valid)
		}
	}
}

func TestRequestHashIgnoresTheKeyAndRegionOrder(t *testing.T) {
	t.Parallel()
	base := hashedRequest([]string{testRegion, "us-va-1"}, "a", 8080)
	hash := func(edit func(*deploymentv1.CreateDeploymentRequest)) []byte {
		t.Helper()
		req := hashedRequest(base.GetRegions(), base.GetIdempotencyKey(), base.GetSpec().GetService().GetPort())
		req.ResourceId, req.EnvironmentId = base.GetResourceId(), base.GetEnvironmentId()
		edit(req)
		sum, err := requestHash(req)
		if err != nil {
			t.Fatalf("hash: %v", err)
		}
		return sum
	}
	want := hash(func(*deploymentv1.CreateDeploymentRequest) {})
	same := map[string]func(*deploymentv1.CreateDeploymentRequest){
		"another key":       func(r *deploymentv1.CreateDeploymentRequest) { r.IdempotencyKey = "b" },
		"regions reordered": func(r *deploymentv1.CreateDeploymentRequest) { r.Regions = []string{"us-va-1", testRegion} },
	}
	for name, edit := range same {
		if got := hash(edit); !bytes.Equal(got, want) {
			t.Errorf("%s changed the hash", name)
		}
	}
	differ := map[string]func(*deploymentv1.CreateDeploymentRequest){
		"another port":   func(r *deploymentv1.CreateDeploymentRequest) { r.GetSpec().GetService().Port = new(int32(9090)) },
		"another region": func(r *deploymentv1.CreateDeploymentRequest) { r.Regions = []string{testRegion} },
		"another image": func(r *deploymentv1.CreateDeploymentRequest) {
			r.GetSpec().GetService().GetBuild().Image = "ghcr.io/acme/web:2"
		},
	}
	for name, edit := range differ {
		if got := hash(edit); bytes.Equal(got, want) {
			t.Errorf("%s kept the hash", name)
		}
	}
}

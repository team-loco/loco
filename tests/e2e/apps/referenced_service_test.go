package apps

import (
	"slices"
	"strings"
	"testing"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// TestAReferencedServiceIsDeletedOnlyAfterTheReference checks the CLI refuses to destroy a service
// another one refers to, and loco.yaml to drop it, until the file drops the reference too.
func TestAReferencedServiceIsDeletedOnlyAfterTheReference(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const producer, consumer = "ref-api", "ref-web"
	dir := t.TempDir()
	web := platform.ImageService(p.PublicImage)
	web.Env = map[string]string{"API_HOST": "${{ " + producer + ".PRIVATE_HOST }}"}
	file := locofile.File{Partial: consumer, Services: map[string]locofile.Service{
		producer: platform.ImageService(p.PublicImage), consumer: web,
	}}
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")

	want := consumer + " API_HOST " + producer + " PRIVATE_HOST"
	for _, referencesOnly := range []bool{false, true} {
		listed, err := p.User.Resource.ListResourceOutputs(t.Context(), &resourcev1.ListResourceOutputsRequest{
			EnvironmentId: w.EnvironmentID, ReferencesOnly: referencesOnly,
		})
		if err != nil {
			t.Fatal(err)
		}
		var read []string
		for _, resource := range listed.GetResources() {
			if outputs := resource.GetOutputs(); (len(outputs) == 0) != referencesOnly {
				t.Fatalf("references_only %t: %s lists %v", referencesOnly, resource.GetResourceSlug(), outputs)
			}
			for _, user := range resource.GetUsedBy() {
				for _, reference := range user.GetReferences() {
					read = append(read, strings.Join([]string{
						user.GetResourceSlug(), reference.GetVariable(), resource.GetResourceSlug(), reference.GetKey(),
					}, " "))
				}
			}
		}
		if !slices.Equal(read, []string{want}) {
			t.Fatalf("references_only %t: references = %v, want %s", referencesOnly, read, want)
		}
	}

	refused := func(reason string, args ...string) {
		t.Helper()
		result := w.Loco(t.Context(), dir, nil, args...)
		if result.Err == nil || !strings.Contains(result.Output(), reason) {
			t.Fatalf("loco %s: %v, want a refusal with %q:\n%s",
				strings.Join(args, " "), result.Err, reason, result.Output())
		}
		if _, err := w.Resource(t.Context(), producer); err != nil {
			t.Fatalf("%s after the refusal: %v", producer, err)
		}
	}
	refused(consumer+" in "+platform.Production, "resource", "destroy", producer, "--yes")
	delete(file.Services, producer)
	platform.WriteLocoFile(t, dir, file)
	refused("API_HOST refers to", "deploy", "--yes", "--confirm-destructive")

	web.Env = nil
	file.Services[consumer] = web
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--yes", "--confirm-destructive", "--wait")
	if _, err := w.Resource(t.Context(), producer); err == nil {
		t.Fatalf("%s remains after the deploy that dropped it", producer)
	}
}

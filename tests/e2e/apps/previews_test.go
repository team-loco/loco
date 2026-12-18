package apps

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	previewv1 "github.com/team-loco/loco/gen/go/loco/preview/v1"
	"github.com/team-loco/loco/internal/locofile"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

var previewLine = regexp.MustCompile(`Preview (ref-[0-9a-f]{6}) of `)

func TestPreviewDeploysABranchAtItsOwnHostnameWithTheListedSecrets(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app, secretKey, secretValue, ref = "preview-web", "PREVIEW_SECRET", "base-fixture-secret", "feature/e2e"
	service := platform.ImageService(p.PublicImage, w.Host(app))
	service.Env = map[string]string{secretKey: "${{ secrets." + secretKey + " }}"}
	file := locofile.File{
		Partial:  app,
		Services: map[string]locofile.Service{app: service},
		Previews: &locofile.Previews{Base: platform.Production, Secrets: []string{secretKey}},
	}
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "secret", "set", "--env", platform.Production, secretKey+"="+secretValue)
	w.MustLoco(t, dir, "deploy", "--env", platform.Production, "--yes", "--wait")

	out := w.MustLoco(t, dir, "preview", "deploy", "--ref", ref, "--yes", "--wait")
	match := previewLine.FindStringSubmatch(out.Stdout)
	if match == nil {
		t.Fatalf("preview deploy printed no preview: %s", out.Output())
	}
	slug := match[1]
	listed, err := p.User.Preview.ListPreviews(t.Context(), &previewv1.ListPreviewsRequest{WorkspaceId: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(listed.GetPreviews(), func(preview *previewv1.Preview) bool {
		return preview.GetSlug() == slug
	})
	if index < 0 || listed.GetPreviews()[index].GetRef() != ref {
		t.Fatalf("previews = %v, want %s of %s", listed.GetPreviews(), slug, ref)
	}
	previewID := listed.GetPreviews()[index].GetEnvironmentId()
	namespace := p.EnvironmentNamespace(previewID)
	id := w.ResourceID(t, app)

	// The preview takes the base hostname's label followed by its slug, and the base keeps its own.
	previewHost := strings.Replace(w.Host(app), app+"-"+w.ID, app+"-"+w.ID+"-"+slug, 1)
	hostnames := p.MustKubectl(t, "-n", namespace, "get", "httproute", "resource-"+id+"-route",
		"-o", "jsonpath={.spec.hostnames[*]}")
	if !strings.Contains(hostnames, previewHost) || strings.Contains(hostnames, w.Host(app)) {
		t.Fatalf("the preview's HTTPRoute serves %q, want %s", hostnames, previewHost)
	}
	secret, err := p.Kubectl(
		t.Context(),
		"-n",
		namespace,
		"exec",
		"deployment/"+loco.PlacementName(id),
		"--",
		"printenv",
		secretKey,
	)
	if err != nil || strings.TrimSpace(secret) != secretValue {
		t.Fatalf("the preview's %s = %q, %v, want the base's value", secretKey, secret, err)
	}

	w.MustLoco(t, dir, "preview", "delete", slug, "--yes")
	all, err := p.User.Environment.ListEnvironments(t.Context(), &environmentv1.ListEnvironmentsRequest{
		WorkspaceId: w.ID, IncludePreviews: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range all.GetEnvironments() {
		if env.GetId() == previewID {
			t.Fatalf("preview %s still listed after delete", slug)
		}
	}
	requireEnvironmentNamespacePruned(t, previewID, namespace)
	if _, err = w.Resource(t.Context(), app); err != nil {
		t.Fatalf("deleting the preview took the base's resource: %v", err)
	}
}

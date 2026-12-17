package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
)

// addPreviewResource configures the fixture's resource in the preview as its base has it.
func (f *deployFixture) addPreviewResource(t *testing.T, preview uuid.UUID) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
SELECT resource_id, $2, workspace_id, spec, spec_version FROM resource_environments
WHERE resource_id = $1 AND environment_id = $3`, f.resourceID, preview, f.envID); err != nil {
		t.Fatalf("configure the resource in the preview: %v", err)
	}
}

func TestAPreviewTakesOnlyItsBasesDomains(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.serveDomains(t, testAppDomain)
	f.addDomain(t, testDomain)
	preview := f.addPreview(t, f.envID, "pr-5", time.Now().Add(time.Hour))
	service := strings.Replace(planFileNew, "routing: {}", "routing: {}\n    domains: [%s]", 1)

	for domain, refused := range map[string]bool{
		testDomain:                       false,
		"other." + testAppDomain:         true,
		"other-pr-5." + testAppDomain:    true,
		"elsewhere-ref-0a1b2c.acme.test": true,
	} {
		file := planFileHeader + strings.Replace(service, "%s", domain, 1)
		resp, err := planIn(t, f, preview, file, f.workspaceReadScopes(t))
		if err != nil {
			t.Fatalf("Plan(%s): %v", domain, err)
		}
		domainErrors := 0
		for _, planErr := range resp.GetErrors() {
			if planErr.GetPath() == domainsPath {
				domainErrors++
			}
		}
		if refused != (domainErrors == 1) || domainErrors > 1 {
			t.Errorf("Plan(%s) errors = %v, want refused %v once", domain, resp.GetErrors(), refused)
		}
	}
}

func TestDomainsOfAPreviewCannotBeSetDirectly(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	f.addDomain(t, testDomain)
	preview := f.addPreview(t, f.envID, "pr-5", time.Now().Add(time.Hour))
	f.addPreviewResource(t, preview)

	_, err := client.server.CreateResourceDomain(client.ctx, &domainv1.CreateResourceDomainRequest{
		ResourceId:    f.resourceID.String(),
		EnvironmentId: preview.String(),
		Domain: &domainv1.DomainInput{
			DomainSource: domainv1.DomainSource_DOMAIN_SOURCE_APP,
			Subdomain:    new("svc-pr-5"),
			AppDomain:    new(testAppDomain),
		},
	})
	if !errors.Is(err, errPreviewDomain) {
		t.Fatalf("CreateResourceDomain in a preview err = %v, want errPreviewDomain", err)
	}

	if _, err = f.pool.Exec(
		t.Context(),
		insertAppDomain,
		f.resourceID,
		preview,
		"svc-pr-5."+testAppDomain,
	); err != nil {
		t.Fatal(err)
	}
	var id uuid.UUID
	if err = f.pool.QueryRow(t.Context(), `SELECT id FROM resource_domains WHERE environment_id = $1`,
		preview).Scan(&id); err != nil {
		t.Fatal(err)
	}
	_, err = client.server.UpdateResourceDomain(client.ctx, &domainv1.UpdateResourceDomainRequest{
		DomainId: id.String(), Domain: new("taken-pr-5." + testAppDomain),
	})
	if !errors.Is(err, errPreviewDomain) {
		t.Fatalf("UpdateResourceDomain in a preview err = %v, want errPreviewDomain", err)
	}
}

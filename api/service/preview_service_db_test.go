package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	previewv1 "github.com/team-loco/loco/gen/go/loco/preview/v1"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
	"github.com/team-loco/loco/internal/locofile"
)

const previewFileHeader = `version: 1
partial: web
services:
  web:
    image: nginx:1.27
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`

func previewFile(previews string) []byte {
	return []byte(previewFileHeader + previews)
}

func (f *secretFixture) previewServer(t *testing.T, previewLimit int32) (*PreviewServer, *SecretServer) {
	t.Helper()
	secrets := f.server(t, newTestKeyProvider(t, "k1"))
	counts := limits.Defaults()
	limits.PreviewsPerWorkspace.Set(counts, previewLimit)
	return NewPreviewServer(f.pool, f.queries, counts, secrets), secrets
}

func (f *secretFixture) baseSlug(t *testing.T) string {
	t.Helper()
	env, err := f.queries.GetEnvironmentByID(t.Context(), f.environmentID)
	if err != nil {
		t.Fatal(err)
	}
	return env.Slug
}

func (f *secretFixture) createPreview(
	t *testing.T, server *PreviewServer, file []byte, ref string,
) (*previewv1.Preview, error) {
	t.Helper()
	res, err := server.CreatePreview(f.owner, &previewv1.CreatePreviewRequest{
		WorkspaceId: f.workspaceID.String(), File: file, Ref: ref,
	})
	return res.GetPreview(), err
}

func TestCreatePreviewCopiesTheListedSecretsAndRefreshesTheSamePreview(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server, secrets := f.previewServer(t, 5)
	f.set(t, secrets, map[string]string{stripeKey: stripeValue, databaseURL: "postgres://base"})
	file := previewFile("previews:\n  base: " + f.baseSlug(t) + "\n  ttlHours: 2\n  secrets: [" + stripeKey + "]\n")

	created, err := f.createPreview(t, server, file, "feature/checkout")
	if err != nil {
		t.Fatalf("CreatePreview: %v", err)
	}
	if created.GetSlug() != refPreviewSlug("feature/checkout") || created.GetBaseSlug() != f.baseSlug(t) ||
		created.GetRef() != "feature/checkout" || created.GetPullRequest() != 0 {
		t.Fatalf("preview = %+v", created)
	}
	expires := created.GetExpiresAt().AsTime()
	if until := time.Until(expires); until < time.Hour || until > 2*time.Hour {
		t.Fatalf("expires in %s, want about 2h", until)
	}
	env, err := f.queries.GetEnvironmentByID(t.Context(), uuid.MustParse(created.GetEnvironmentId()))
	if err != nil || env.Kind != genDb.EnvironmentKindPreview {
		t.Fatalf("environment = %+v, %v, want a preview", env, err)
	}

	listed, err := secrets.ListSecrets(f.owner, &secretv1.ListSecretsRequest{EnvironmentId: env.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	if got := listed.GetSecrets(); len(got) != 1 || got[0].GetName() != stripeKey {
		t.Fatalf("preview secrets = %v, want only %s", got, stripeKey)
	}
	// Setting the value the copy holds changes nothing, so the copy holds the base's value.
	same, err := secrets.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: env.ID.String(), Values: map[string]string{stripeKey: stripeValue},
	})
	if err != nil || same.GetVersions()[0].GetVersion() != 1 {
		t.Fatalf("set the copied value = %v, %v, want version 1 unchanged", same, err)
	}

	f.set(t, secrets, map[string]string{stripeKey: "rotated"})
	again, err := f.createPreview(t, server, file, "feature/checkout")
	if err != nil {
		t.Fatalf("CreatePreview again: %v", err)
	}
	if again.GetEnvironmentId() != created.GetEnvironmentId() || again.GetExpiresAt().AsTime().Before(expires) {
		t.Fatalf("again = %+v, want the same preview expiring no sooner", again)
	}
	rotated, err := secrets.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: env.ID.String(), Values: map[string]string{stripeKey: "rotated"},
	})
	if err != nil || rotated.GetVersions()[0].GetVersion() != 2 {
		t.Fatalf("set the rotated value = %v, %v, want version 2 from the second copy", rotated, err)
	}
	all, err := server.ListPreviews(f.owner, &previewv1.ListPreviewsRequest{WorkspaceId: f.workspaceID.String()})
	if err != nil || len(all.GetPreviews()) != 1 {
		t.Fatalf("ListPreviews = %v, %v, want one preview", all, err)
	}
}

func TestCreatePreviewRefusesABadBaseAMissingSecretAndPreviewsPastTheLimit(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server, _ := f.previewServer(t, 1)
	base := f.baseSlug(t)

	if _, err := f.createPreview(t, server, previewFile(""), "main"); !errors.Is(err, errNoPreviews) {
		t.Fatalf("no previews block: err = %v, want the error", err)
	}
	missingBase := previewFile("previews: { base: nowhere }\n")
	if _, err := f.createPreview(t, server, missingBase, "main"); !errors.Is(err, errPreviewBase) {
		t.Fatalf("unknown base: err = %v, want the error", err)
	}
	missingSecret := previewFile("previews: { base: " + base + ", secrets: [NOT_SET] }\n")
	if _, err := f.createPreview(t, server, missingSecret, "main"); !errors.Is(err, errPreviewSecretMissing) {
		t.Fatalf("unset secret: err = %v, want the error", err)
	}
	file := previewFile("previews: { base: " + base + " }\n")
	first, err := f.createPreview(t, server, file, "other")
	if err != nil {
		t.Fatalf("first preview: %v", err)
	}
	if _, err = f.createPreview(t, server, file, "another"); !errors.Is(err, limits.ErrLimitReached) {
		t.Fatalf("past the limit: err = %v, want ErrLimitReached", err)
	}

	extended, err := server.ExtendPreview(f.owner, &previewv1.ExtendPreviewRequest{
		EnvironmentId: first.GetEnvironmentId(), Hours: 200,
	})
	if err != nil || time.Until(extended.GetPreview().GetExpiresAt().AsTime()) < 199*time.Hour {
		t.Fatalf("ExtendPreview = %v, %v, want about 200h", extended, err)
	}
	_, err = server.ExtendPreview(f.owner, &previewv1.ExtendPreviewRequest{
		EnvironmentId: f.environmentID.String(), Hours: 1,
	})
	if !errors.Is(err, errNotPreview) {
		t.Fatalf("extend a standard environment: err = %v, want the error", err)
	}
}

func TestCreateEnvironmentRefusesThePreviewSlugs(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	for _, slug := range []string{"preview", "pr-3", "ref-0a1b2c"} {
		_, err := server.CreateEnvironment(f.owner, &environmentv1.CreateEnvironmentRequest{
			WorkspaceId: f.workspaceID.String(), Name: "Reserved " + slug, Slug: &slug,
		})
		if !errors.Is(err, errReservedEnvironmentSlug) {
			t.Errorf("CreateEnvironment(%s) err = %v, want errReservedEnvironmentSlug", slug, err)
		}
	}
}

func TestCreatePreviewRefusesARefWhoseSlugAnotherRefHolds(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server, _ := f.previewServer(t, 5)
	file := previewFile("previews: { base: " + f.baseSlug(t) + " }\n")
	// Both refs hash to the slug ref-1ea399.
	if refPreviewSlug("feature/3579") != refPreviewSlug("feature/3835") {
		t.Fatal("the refs no longer share a slug")
	}
	if _, err := f.createPreview(t, server, file, "feature/3579"); err != nil {
		t.Fatalf("first ref: %v", err)
	}
	if _, err := f.createPreview(t, server, file, "feature/3835"); !errors.Is(err, errPreviewSlugTaken) {
		t.Fatalf("second ref with the same slug: err = %v, want errPreviewSlugTaken", err)
	}
}

func TestExtendPreviewWaitsForTheEnvironmentLock(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server, _ := f.previewServer(t, 5)
	created, err := f.createPreview(t, server, previewFile("previews: { base: "+f.baseSlug(t)+" }\n"), "main")
	if err != nil {
		t.Fatal(err)
	}
	// The sweeper holds the environment's lock while it decides to tear the preview down.
	sweep, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sweep.Rollback(context.Background()) }()
	if _, err = genDb.New(sweep).LockEnvironment(t.Context(), uuid.MustParse(created.GetEnvironmentId())); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, extendErr := server.ExtendPreview(f.owner, &previewv1.ExtendPreviewRequest{
			EnvironmentId: created.GetEnvironmentId(), Hours: 24,
		})
		done <- extendErr
	}()
	select {
	case err = <-done:
		t.Fatalf("ExtendPreview returned %v while the sweeper held the environment", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err = sweep.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatalf("ExtendPreview after the sweeper: %v", err)
	}
}

func TestPreviewsCopyNoBucketKeys(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	_, secrets := f.previewServer(t, 5)
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.environmentID)
	if err != nil {
		t.Fatal(err)
	}
	bucketKey := bucketSecretPrefix + "0a1b_KEY"
	if err = secrets.writeSecretValues(f.owner, base, map[string]string{bucketKey: "bucket-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err = secrets.readSecrets(f.owner, base, []string{bucketKey}); !errors.Is(err, errSecretPrefixReserved) {
		t.Fatalf("readSecrets(%s) err = %v, want errSecretPrefixReserved", bucketKey, err)
	}
}

func TestCreatePreviewRefusesASlugAStandardEnvironmentHolds(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server, _ := f.previewServer(t, 5)
	slug := refPreviewSlug("main")
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO environments (workspace_id, slug, name, created_by)
SELECT workspace_id, $2, $2, created_by FROM environments WHERE id = $1`, f.environmentID, slug); err != nil {
		t.Fatal(err)
	}
	_, err := f.createPreview(t, server, previewFile("previews: { base: "+f.baseSlug(t)+" }\n"), "main")
	wantCode(t, err, connect.CodeAlreadyExists)
}

func TestEnvironmentsCannotTakeAPreviewsName(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	previews, _ := f.previewServer(t, 5)
	reserved := refPreviewSlug("main")
	for _, name := range []string{locofile.PreviewEnvironment, "PR-3", reserved} {
		slug := "standard-" + strings.ToLower(name)
		_, err := server.CreateEnvironment(f.owner, &environmentv1.CreateEnvironmentRequest{
			WorkspaceId: f.workspaceID.String(), Name: name, Slug: &slug,
		})
		if !errors.Is(err, errReservedEnvironmentSlug) {
			t.Errorf("CreateEnvironment(name %s) err = %v, want errReservedEnvironmentSlug", name, err)
		}
	}
	_, err := server.UpdateEnvironment(f.owner, &environmentv1.UpdateEnvironmentRequest{
		EnvironmentId: f.environmentID.String(), Name: &reserved,
	})
	if !errors.Is(err, errReservedEnvironmentSlug) {
		t.Errorf("UpdateEnvironment(name %s) err = %v, want errReservedEnvironmentSlug", reserved, err)
	}
	if _, err = f.createPreview(
		t,
		previews,
		previewFile("previews: { base: "+f.baseSlug(t)+" }\n"),
		"main",
	); err != nil {
		t.Fatalf("CreatePreview(main) after the refused names: %v", err)
	}
}

func TestRefreshingAPreviewDropsTheSecretsItsFileNoLongerLists(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server, secrets := f.previewServer(t, 5)
	f.set(t, secrets, map[string]string{stripeKey: stripeValue, databaseURL: "postgres://base"})
	file := func(names string) []byte {
		return previewFile("previews:\n  base: " + f.baseSlug(t) + "\n  secrets: [" + names + "]\n")
	}
	created, err := f.createPreview(t, server, file(stripeKey+", "+databaseURL), "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.createPreview(t, server, file(stripeKey), "main"); err != nil {
		t.Fatal(err)
	}
	listed, err := secrets.ListSecrets(f.owner, &secretv1.ListSecretsRequest{EnvironmentId: created.GetEnvironmentId()})
	if err != nil {
		t.Fatal(err)
	}
	if got := listed.GetSecrets(); len(got) != 1 || got[0].GetName() != stripeKey {
		t.Fatalf("preview secrets = %v, want only %s", got, stripeKey)
	}
	if _, err = f.createPreview(t, server, file(""), "main"); err != nil {
		t.Fatal(err)
	}
	listed, err = secrets.ListSecrets(f.owner, &secretv1.ListSecretsRequest{EnvironmentId: created.GetEnvironmentId()})
	if err != nil || len(listed.GetSecrets()) != 0 {
		t.Fatalf("preview secrets = %v, %v, want none", listed.GetSecrets(), err)
	}
}

func TestRefreshingAPreviewKeepsAnExtendedExpiry(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server, _ := f.previewServer(t, 5)
	file := previewFile("previews: { base: " + f.baseSlug(t) + ", ttlHours: 1 }\n")
	created, err := f.createPreview(t, server, file, "main")
	if err != nil {
		t.Fatal(err)
	}
	extended, err := server.ExtendPreview(f.owner, &previewv1.ExtendPreviewRequest{
		EnvironmentId: created.GetEnvironmentId(), Hours: 48,
	})
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.createPreview(t, server, file, "main")
	if err != nil {
		t.Fatal(err)
	}
	if want := extended.GetPreview().GetExpiresAt().AsTime(); again.GetExpiresAt().AsTime().Before(want) {
		t.Errorf("the deploy moved the expiry to %s, before the extended %s", again.GetExpiresAt().AsTime(), want)
	}
}

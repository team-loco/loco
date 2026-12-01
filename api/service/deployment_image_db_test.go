package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func TestDeploymentImageRetention(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"direct", "tagged direct", "source"} {
		source := name == "source"
		t.Run(name, func(t *testing.T) {
			f := newImageSweepFixture(t)
			built := f.succeeded(t)
			row := f.row(t, built.id)
			if !source {
				row.ImageRepository = "registry.example.test/app"
				built.image = testDigest
				if _, updateErr := f.pool.Exec(
					f.ctx,
					`UPDATE builds SET image_repository=$2, image_digest=$3 WHERE id=$1`,
					built.id,
					row.ImageRepository,
					built.image,
				); updateErr != nil {
					t.Fatal(updateErr)
				}
			}
			image := row.ImageRepository + "@" + built.image
			if name == "tagged direct" {
				image = row.ImageRepository + ":release@" + built.image
			}
			seedDeployment(t, f.deployFixture, sameRegionSpec)
			build := &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: image}
			if source {
				build = &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &built.id}
			}
			response, err := deployService(t, f.deployFixture, &deploymentv1.ServiceDeploymentSpec{Build: build})
			if err != nil {
				t.Fatal(err)
			}
			id := uuid.MustParse(response.GetDeploymentId())
			d, err := f.queries.GetDeploymentByID(f.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if d.ImageRepository != row.ImageRepository || d.ImageDigest != built.image {
				t.Fatalf("image columns = %s@%s", d.ImageRepository, d.ImageDigest)
			}
			if got := f.getDeployment(t, id.String()).GetSpec().GetService().GetBuild().GetImage(); got != image {
				t.Fatalf("API image=%q, want %q", got, image)
			}
			if source && (d.BuildID == nil || d.BuildID.String() != built.id) {
				t.Fatalf("build link = %v", d.BuildID)
			}
			if !source && d.BuildID != nil {
				t.Fatalf("direct image build link = %v", d.BuildID)
			}
			candidates := func(want int) {
				t.Helper()
				got, queryErr := f.queries.ListDeletableBuildImages(
					f.ctx, genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
				)
				if queryErr != nil || len(got) != want {
					t.Fatalf("deletable images = %+v, %v; want %d", got, queryErr, want)
				}
			}
			candidates(0)
			f.finishRollouts(t)
			if _, deployErr := deployService(t, f.deployFixture, imageService()); deployErr != nil {
				t.Fatal(deployErr)
			}
			f.finishRollouts(t)
			d, err = f.queries.GetDeploymentByID(f.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if d.Status != genDb.DeploymentStatusSuperseded {
				t.Fatalf("rollback version status = %s", d.Status)
			}
			candidates(0)
			if _, err := f.queries.PruneDeploymentHistory(
				f.ctx,
				genDb.PruneDeploymentHistoryParams{ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 1},
			); err != nil {
				t.Fatal(err)
			}
			candidates(1)
		})
	}
}

func TestDeploymentImageRetentionUsesExactReference(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t)
	built := f.succeeded(t)
	row := f.row(t, built.id)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	id, err := f.deploy(f.ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []struct{ repository, digest string }{
		{row.ImageRepository + "/other", built.image},
		{row.ImageRepository, built.image + "0"},
	} {
		if _, err := f.pool.Exec(f.ctx, `UPDATE deployments SET image_repository=$2, image_digest=$3,
   spec=jsonb_set(spec, '{env}', jsonb_build_object('DIGEST_NOTE',$4::text)) WHERE id=$1`,
			id, ref.repository, ref.digest, built.image); err != nil {
			t.Fatal(err)
		}
		got, err := f.queries.ListDeletableBuildImages(
			f.ctx, genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
		)
		if err != nil || len(got) != 1 {
			t.Fatalf("unrelated reference retained image: %+v, %v", got, err)
		}
	}
	if _, err := f.pool.Exec(
		f.ctx,
		`UPDATE deployments SET build_id=$2 WHERE id=$1`,
		id,
		uuid.New(),
	); err == nil ||
		!strings.Contains(err.Error(), "deployments_build_id_fkey") {
		t.Fatalf("missing build accepted: %v", err)
	}
}

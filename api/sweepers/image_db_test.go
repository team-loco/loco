package sweepers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/buildsource"
	"github.com/team-loco/loco/api/pkg/imagepath"
	"github.com/team-loco/loco/api/pkg/registryclient"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testRegistryPrefix  = "builds"
	testSweepInterval   = time.Minute
	testSweepBuildBatch = 100
	testRepoBatch       = 2
	testBuildSpacing    = time.Hour
	testTagBatch        = 100
	testTagMinAge       = time.Hour
	testTagOld          = 2 * time.Hour
	testTagRecent       = 10 * time.Minute
	uuidVersionBits     = 0x70
	uuidVariantBits     = 0x80
	uuidVersionByte     = 6
	uuidVariantByte     = 8
	uuidLowNibble       = 0x0f
	uuidVariantMask     = 0x3f
	uuidTimestampBytes  = 6
	bitsPerByte         = 8
)

var errFakeRegistry = errors.New("fake registry failure")

type fakeRegistry struct {
	mu          sync.Mutex
	tags        map[string]map[string]string
	deleted     []string
	deleteFails map[string]int
	onDelete    func(digest string)
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{tags: map[string]map[string]string{}, deleteFails: map[string]int{}}
}

func (r *fakeRegistry) tag(path, tag, digest string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tags, ok := r.tags[path]
	if !ok {
		tags = map[string]string{}
		r.tags[path] = tags
	}
	tags[tag] = digest
}

func (r *fakeRegistry) push(path string, digests ...string) {
	for _, digest := range digests {
		r.tag(path, "tag-"+digest, digest)
	}
}

func (r *fakeRegistry) has(path, digest string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, tagged := range r.tags[path] {
		if tagged == digest {
			return true
		}
	}
	return false
}

func (r *fakeRegistry) hasTag(path, tag string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.tags[path][tag]
	return ok
}

func (r *fakeRegistry) deleteCount(digest string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, deleted := range r.deleted {
		if strings.HasSuffix(deleted, "@"+digest) {
			n++
		}
	}
	return n
}

func (r *fakeRegistry) DeleteManifest(_ context.Context, path, digest string) error {
	r.mu.Lock()
	hook := r.onDelete
	r.mu.Unlock()
	if hook != nil {
		hook(digest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleteFails[digest] > 0 {
		r.deleteFails[digest]--
		return errFakeRegistry
	}
	r.deleted = append(r.deleted, path+"@"+digest)
	maps.DeleteFunc(r.tags[path], func(_, tagged string) bool { return tagged == digest })
	return nil
}

func (r *fakeRegistry) Repositories(_ context.Context, after string, limit int) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var repos []string
	for path := range r.tags {
		if path > after {
			repos = append(repos, path)
		}
	}
	slices.Sort(repos)
	if len(repos) > limit {
		repos = repos[:limit]
	}
	return repos, nil
}

func (r *fakeRegistry) Tags(_ context.Context, path string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tags := slices.Collect(maps.Keys(r.tags[path]))
	slices.Sort(tags)
	return tags, nil
}

func (r *fakeRegistry) TagDigest(_ context.Context, path, tag string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	digest, ok := r.tags[path][tag]
	if !ok {
		return "", registryclient.ErrTagNotFound
	}
	return digest, nil
}

type imageSweepFixture struct {
	*fixture
	registry    *fakeRegistry
	sweeper     *ImageSweeper
	workspaceID uuid.UUID
	repoPath    string
	now         time.Time
	built       int
}

func newImageSweepFixture(t *testing.T, retention int32) *imageSweepFixture {
	t.Helper()
	f := newFixture(t)
	repository := imagepath.Repository(testRegistryHost, testRegistryPrefix, f.workspaceID, f.resourceID)
	repoPath, err := imagepath.Path(testRegistryHost, repository)
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}
	fixture := &imageSweepFixture{
		fixture:     f,
		registry:    newFakeRegistry(),
		workspaceID: f.workspaceID,
		repoPath:    repoPath,
		now:         time.Now(),
	}
	fixture.sweeper = fixture.newSweeper(retention)
	return fixture
}

func (f *imageSweepFixture) newSweeper(retention int32) *ImageSweeper {
	return f.newSweeperWith(retention, testTagBatch)
}

func (f *imageSweepFixture) newSweeperWith(retention int32, tagBatch int) *ImageSweeper {
	return NewImageSweeper(f.pool, f.queries, f.registry, imageSweepConfig(retention, tagBatch))
}

func imageSweepConfig(retention int32, tagBatch int) ImageSweepConfig {
	return ImageSweepConfig{
		RegistryHost:    testRegistryHost,
		RegistryPrefix:  testRegistryPrefix,
		Retention:       retention,
		Interval:        testSweepInterval,
		BuildBatch:      testSweepBuildBatch,
		RepositoryBatch: testRepoBatch,
		TagBatch:        tagBatch,
		TagMinAge:       testTagMinAge,
	}
}

func fakeDigest(label string, n int) string {
	return fmt.Sprintf("sha256:%s%060d", label, n)
}

type sweptBuild struct {
	id    string
	image string
	cache string
}

func (f *imageSweepFixture) succeeded(t *testing.T) sweptBuild {
	t.Helper()
	f.built++
	image := fakeDigest("aaaa", f.built)
	cache := fakeDigest("cccc", f.built)
	return f.succeededWith(t, image, cache)
}

func (f *imageSweepFixture) succeededWith(t *testing.T, image, cache string) sweptBuild {
	t.Helper()
	f.built++
	id := uuid.Must(uuid.NewV7())
	finished := f.now.Add(time.Duration(f.built) * testBuildSpacing)
	repository := testRegistryHost + "/" + f.repoPath
	key := buildsource.Key(id)
	if _, err := f.pool.Exec(f.ctx, `
INSERT INTO builds (platform, id, resource_id, cluster_id, status, source_type, source_key, source_size,
                    dockerfile_path, image_repository, image_digest, cache_digest, requested_by_audit_id,
                    finished_at)
VALUES ('linux/amd64', $1, $2, $3, 'succeeded', 'upload', $4, 10, 'Dockerfile', $5, $6, $7, $8, $9)`,
		id, f.resourceID, f.clusterID, key, repository, image, cache, f.requestedBy, finished,
	); err != nil {
		t.Fatalf("insert build: %v", err)
	}
	f.registry.tag(f.repoPath, locoControllerV1.BuildImageTagPrefix+id.String(), image)
	f.registry.tag(f.repoPath, locoControllerV1.BuildCacheTagPrefix+id.String(), cache)
	return sweptBuild{id: id.String(), image: image, cache: cache}
}

func (f *imageSweepFixture) sweep(t *testing.T) ImageSweepResult {
	t.Helper()
	result, err := f.sweeper.Sweep(f.ctx)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return result
}

func (f *imageSweepFixture) imageDeleted(t *testing.T, b sweptBuild) bool {
	t.Helper()
	return f.build(t, uuid.MustParse(b.id)).ImageDeletedAt != nil
}

func (f *imageSweepFixture) wantDeleted(t *testing.T, builds ...sweptBuild) {
	t.Helper()
	for _, b := range builds {
		if !f.imageDeleted(t, b) {
			t.Errorf("build %s is not marked image deleted", b.id)
		}
		if f.registry.has(f.repoPath, b.image) {
			t.Errorf("build %s image is still in the registry", b.id)
		}
		if f.registry.has(f.repoPath, b.cache) {
			t.Errorf("build %s cache is still in the registry", b.id)
		}
	}
}

func (f *imageSweepFixture) wantKept(t *testing.T, builds ...sweptBuild) {
	t.Helper()
	for _, b := range builds {
		if f.imageDeleted(t, b) {
			t.Errorf("build %s is marked image deleted", b.id)
		}
		if !f.registry.has(f.repoPath, b.image) {
			t.Errorf("build %s image was deleted from the registry", b.id)
		}
	}
}

func (f *imageSweepFixture) activeDeployment(t *testing.T, image string, clusterID uuid.UUID) uuid.UUID {
	t.Helper()
	spec := fmt.Sprintf(
		`{"build":{"type":"dockerfile","image":"%s/%s@%s"},"regions":{"us-ca-1":{"minReplicas":1}}}`,
		testRegistryHost,
		f.repoPath,
		image,
	)
	var id uuid.UUID
	err := f.pool.QueryRow(f.ctx, `
WITH d AS (
    INSERT INTO deployment_requests (requested_by_audit_id, resource_id, trigger, spec, spec_version,
    environment_id, image_repository, image_digest) VALUES ($5, $1, 'deploy', $3, 1, $4, $6, $7)
    RETURNING id
), dp AS (
    INSERT INTO placements(resource_id,environment_id,cluster_id,region,pending_deployment_id,
    desired_revision) SELECT $1,$4,$2,'us-ca-1',id,0 FROM d
)
SELECT id FROM d`, f.resourceID, clusterID, []byte(spec), f.envID, f.requestedBy,
		testRegistryHost+"/"+f.repoPath, image).Scan(&id)
	if err != nil {
		t.Fatalf("insert deployment: %v", err)
	}
	return id
}

func (f *imageSweepFixture) desiredPlacement(t *testing.T, clusterID uuid.UUID, image string) {
	t.Helper()
	deployment := f.activeDeployment(t, image, clusterID)
	if _, err := f.pool.Exec(
		f.ctx,
		`UPDATE placements SET status='deploying' WHERE deployment_id=$1`,
		deployment,
	); err != nil {
		t.Fatal(err)
	}
	spec := fmt.Sprintf(`{"app_spec":{"serviceSpec":{"image":"%s/%s@%s"}}}`, testRegistryHost, f.repoPath, image)
	if _, err := f.pool.Exec(f.ctx, `
UPDATE placements SET desired_spec=$3, pending_deployment_id=NULL, deployment_id=$5,desired_revision=1,
    desired_deleted=false
WHERE resource_id=$1 AND environment_id=$4 AND cluster_id=$2
`, f.resourceID, clusterID, spec, f.envID, deployment); err != nil {
		t.Fatalf("insert placement: %v", err)
	}
}

func TestImageSweepKeepsTheNewestBuilds(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 2)
	oldest := f.succeeded(t)
	older := f.succeeded(t)
	newer := f.succeeded(t)
	newest := f.succeeded(t)
	f.insertBuild(t, genDb.BuildStatusFailed)

	result := f.sweep(t)
	if result.ImagesDeleted != 2 {
		t.Fatalf("deleted %d images, want 2", result.ImagesDeleted)
	}
	f.wantDeleted(t, oldest, older)
	f.wantKept(t, newer, newest)

	if again := f.sweep(t); again.ImagesDeleted != 0 {
		t.Fatalf("second sweep deleted %d images, want 0", again.ImagesDeleted)
	}
	if n := f.registry.deleteCount(oldest.image); n != 1 {
		t.Fatalf("oldest image deleted %d times, want 1", n)
	}
}

func TestImageSweepPausesForActiveBuilds(t *testing.T) {
	t.Parallel()
	for _, status := range []genDb.BuildStatus{
		genDb.BuildStatusAwaitingUpload, genDb.BuildStatusQueued, genDb.BuildStatusRunning,
	} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			f := newImageSweepFixture(t, 1)
			f.now = f.now.Add(-24 * time.Hour)
			old := f.succeeded(t)
			newest := f.succeeded(t)
			active := f.unfinishedBuild(t, status, nil)

			if result := f.sweep(t); result.ImagesDeleted != 0 {
				t.Fatalf("deleted %d images during %s build, want 0", result.ImagesDeleted, status)
			}
			if deleted, err := f.sweeper.deleteBuildImage(f.ctx, uuid.MustParse(old.id)); err != nil || deleted {
				t.Fatalf("per-build deletion = %v, %v, want false, nil", deleted, err)
			}
			f.wantKept(t, old, newest)

			if _, err := f.pool.Exec(f.ctx, `
UPDATE builds SET status = 'succeeded', finished_at = NOW(), image_digest = $2, cache_digest = $3
WHERE id = $1`, active.id, active.image, active.cache); err != nil {
				t.Fatal(err)
			}
			if result := f.sweep(t); result.ImagesDeleted != 2 {
				t.Fatalf("deleted %d images after build finished, want 2", result.ImagesDeleted)
			}
			f.wantDeleted(t, old, newest)
			f.wantKept(t, sweptBuild{id: active.id.String(), image: active.image, cache: active.cache})
		})
	}
}

func TestImageSweepKeepsImagesInUse(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	history := f.succeeded(t)
	deployed := f.succeeded(t)
	placed := f.succeeded(t)
	newest := f.succeeded(t)

	inactive := f.activeDeployment(t, history.image, f.clusterID)
	if _, err := f.pool.Exec(
		f.ctx, `DELETE FROM placements WHERE pending_deployment_id=$1`, inactive,
	); err != nil {
		t.Fatalf("deactivate deployment: %v", err)
	}
	active := f.activeDeployment(t, deployed.image, f.clusterID)
	f.desiredPlacement(t, f.otherCluster, placed.image)

	if result := f.sweep(t); result.ImagesDeleted != 1 {
		t.Fatalf("deleted %d images, want 1", result.ImagesDeleted)
	}
	f.wantDeleted(t, history)
	f.wantKept(t, deployed, placed, newest)

	if _, err := f.pool.Exec(
		f.ctx, `DELETE FROM placements WHERE pending_deployment_id=$1`, active,
	); err != nil {
		t.Fatalf("deactivate deployment: %v", err)
	}
	if _, err := f.pool.Exec(
		f.ctx,
		`UPDATE placements SET desired_deleted = true, desired_spec = NULL WHERE resource_id = $1`,
		f.resourceID,
	); err != nil {
		t.Fatalf("delete placement: %v", err)
	}
	if _, err := f.pool.Exec(f.ctx, `DELETE FROM placements WHERE resource_id=$1`, f.resourceID); err != nil {
		t.Fatal(err)
	}
	if result := f.sweep(t); result.ImagesDeleted != 2 {
		t.Fatalf("deleted %d images once unused, want 2", result.ImagesDeleted)
	}
	f.wantDeleted(t, history, deployed, placed)
	f.wantKept(t, newest)
}

func TestImageSweepKeepsDigestsSharedWithKeptBuilds(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	shared := fakeDigest("aaaa", 0)
	old := f.succeededWith(t, shared, fakeDigest("cccc", 0))
	rebuilt := f.succeededWith(t, shared, fakeDigest("dddd", 0))

	if result := f.sweep(t); result.ImagesDeleted != 0 {
		t.Fatalf("deleted %d images, want 0", result.ImagesDeleted)
	}
	f.wantKept(t, old, rebuilt)
}

func TestImageSweepRecordsDeletionAfterRegistryConfirms(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	old := f.succeeded(t)
	f.succeeded(t)
	f.registry.onDelete = func(digest string) {
		build := f.build(t, uuid.MustParse(old.id))
		if build.ImageDeletedAt != nil {
			t.Errorf("image marked deleted before registry confirmed %s", digest)
		}
		if build.ImageDeletionStartedAt == nil {
			t.Errorf("image deletion is not reserved before deleting %s", digest)
		}
	}
	f.sweep(t)
	f.wantDeleted(t, old)
}

func TestImageSweepHoldsNoDatabaseConnectionDuringARegistryDelete(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	old := f.succeeded(t)
	f.succeeded(t)
	f.registry.onDelete = func(digest string) {
		if held := f.pool.Stat().AcquiredConns(); held != 0 {
			t.Errorf("%d database connections held while the registry deletes %s, want 0", held, digest)
		}
	}
	f.sweep(t)
	f.wantDeleted(t, old)
}

func TestImageSweepRetriesFailedDeletes(t *testing.T) {
	t.Parallel()
	for name, failing := range map[string]func(sweptBuild) string{
		"image": func(b sweptBuild) string { return b.image },
		"cache": func(b sweptBuild) string { return b.cache },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newImageSweepFixture(t, 1)
			old := f.succeeded(t)
			f.succeeded(t)
			digest := failing(old)
			f.registry.mu.Lock()
			f.registry.deleteFails[digest] = 1
			f.registry.mu.Unlock()

			if result := f.sweep(t); result.ImagesDeleted != 0 {
				t.Fatalf("deleted %d images while the registry failed, want 0", result.ImagesDeleted)
			}
			if f.imageDeleted(t, old) {
				t.Fatal("the image is marked deleted while a registry delete failed")
			}
			if f.build(t, uuid.MustParse(old.id)).ImageDeletionStartedAt == nil {
				t.Fatal("deletion intent was lost")
			}
			if !f.registry.has(f.repoPath, digest) {
				t.Fatalf("the %s whose delete failed is gone", name)
			}

			if result := f.sweep(t); result.ImagesDeleted != 1 {
				t.Fatalf("sweep after the registry recovered = %+v, want one image deletion confirmed", result)
			}
			f.wantDeleted(t, old)
		})
	}
}

func TestImageSweepFailedDeletionDoesNotStarveBuilds(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	f.now = time.Now().Add(-24 * time.Hour)
	old := f.succeeded(t)
	next := f.succeeded(t)
	f.succeeded(t)
	f.sweeper.config.BuildBatch = 1
	f.registry.deleteFails[old.image] = 10
	f.sweep(t)
	f.sweep(t)
	f.wantDeleted(t, next)
	if f.imageDeleted(t, old) {
		t.Fatal("failed deletion is marked complete")
	}
	f.registry.deleteFails[old.image] = 0
	f.sweep(t)
	f.wantDeleted(t, old)
}

func TestImageSweepStopsWhenTheRegistryKeepsFailing(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	old := make([]sweptBuild, 0, maxRegistryFailures+2)
	for range maxRegistryFailures + 2 {
		build := f.succeeded(t)
		f.registry.deleteFails[build.cache] = 1
		old = append(old, build)
	}
	f.succeeded(t)

	if _, err := f.sweeper.Sweep(f.ctx); err == nil {
		t.Fatal("sweep with a failing registry returned no error")
	}
	reserved := 0
	for _, build := range old {
		if f.build(t, uuid.MustParse(build.id)).ImageDeletionStartedAt != nil {
			reserved++
		}
	}
	if reserved != maxRegistryFailures {
		t.Fatalf("sweep reserved %d builds, want %d", reserved, maxRegistryFailures)
	}
}

func TestImageSweepStopsWhenTagsOrRepositoriesKeepFailing(t *testing.T) {
	t.Parallel()
	const failing = maxRegistryFailures + 2
	tests := map[string]func(t *testing.T, f *imageSweepFixture, digest string){
		"stale tags": func(t *testing.T, f *imageSweepFixture, digest string) {
			t.Helper()
			id := uuidV7At(t, time.Now().Add(-testTagOld))
			f.registry.tag(f.repoPath, locoControllerV1.BuildImageTagPrefix+id.String(), digest)
		},
		"orphaned repositories": func(t *testing.T, f *imageSweepFixture, digest string) {
			t.Helper()
			f.registry.push(sweptRepository(t, uuid.New(), uuid.New()), digest)
		},
	}
	for name, add := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newImageSweepFixture(t, 1)
			f.sweeper.config.RepositoryBatch = failing
			for n := range failing {
				digest := fakeDigest("eeee", n)
				f.registry.deleteFails[digest] = 1
				add(t, f, digest)
			}
			if _, err := f.sweeper.Sweep(f.ctx); err == nil {
				t.Fatal("sweep with a failing registry returned no error")
			}
			tried := 0
			for _, left := range f.registry.deleteFails {
				if left == 0 {
					tried++
				}
			}
			if tried != maxRegistryFailures {
				t.Fatalf("sweep tried %d deletes, want %d", tried, maxRegistryFailures)
			}
		})
	}
}

func TestImageSweepContinuesPastFailuresBetweenSuccesses(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	good := make([]sweptBuild, 0, maxRegistryFailures+1)
	for range maxRegistryFailures + 1 {
		bad := f.succeeded(t)
		f.registry.deleteFails[bad.cache] = 1
		good = append(good, f.succeeded(t))
	}
	f.succeeded(t)
	f.sweep(t)
	f.wantDeleted(t, good...)
}

func TestImageSweepFinishesReservedDeletionAfterRetentionIncreases(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	old := f.succeeded(t)
	newest := f.succeeded(t)
	f.registry.mu.Lock()
	f.registry.deleteFails[old.image] = 1
	f.registry.mu.Unlock()
	if result := f.sweep(t); result.ImagesDeleted != 0 {
		t.Fatalf("deleted %d images while the registry failed, want 0", result.ImagesDeleted)
	}
	build := f.build(t, uuid.MustParse(old.id))
	if build.ImageDeletionStartedAt == nil || build.ImageDeletedAt != nil {
		t.Fatal("failed deletion was not left reserved")
	}

	f.sweeper = f.newSweeper(2)
	if result := f.sweep(t); result.ImagesDeleted != 1 {
		t.Fatalf("deleted %d images after retention increased, want 1", result.ImagesDeleted)
	}
	f.wantDeleted(t, old)
	f.wantKept(t, newest)
}

func TestImageSweepPurgesOrphanedRepositories(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	live := f.succeeded(t)

	gone := f.otherResource(t)
	gonePath := sweptRepository(t, f.workspaceID, gone)
	if _, execErr := f.pool.Exec(f.ctx, `DELETE FROM resources WHERE id = $1`, gone); execErr != nil {
		t.Fatalf("delete resource: %v", execErr)
	}
	goneDigests := []string{fakeDigest("eeee", 1), fakeDigest("eeee", 2)}
	f.registry.push(gonePath, goneDigests...)

	strangerPath := sweptRepository(t, uuid.New(), uuid.New())
	strangerDigest := fakeDigest("ffff", 1)
	f.registry.push(strangerPath, strangerDigest)

	unrelated := map[string]string{
		"other/" + imagepath.WorkspaceDirPrefix + f.workspaceID.String() + "/" + gone.String(): fakeDigest("9999", 1),
		testRegistryPrefix + "/ws-x/not-a-uuid":                                                fakeDigest("9999", 2),
		testRegistryPrefix + "/e2e/build-app":                                                  fakeDigest("9999", 3),
	}
	for path, digest := range unrelated {
		f.registry.push(path, digest)
	}

	if purged := f.sweep(t).OrphanManifests; purged != len(goneDigests)+1 {
		t.Fatalf("purged %d orphaned manifests, want %d", purged, len(goneDigests)+1)
	}
	for _, digest := range goneDigests {
		if f.registry.has(gonePath, digest) {
			t.Fatalf("%s is still in the deleted resource's repository", digest)
		}
	}
	if f.registry.has(strangerPath, strangerDigest) {
		t.Fatal("a repository of an unknown resource was not purged")
	}
	f.wantKept(t, live)
	for path, digest := range unrelated {
		if !f.registry.has(path, digest) {
			t.Fatalf("%s outside the loco repository layout was purged", path)
		}
	}
}

func uuidV7At(t *testing.T, at time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ms := uint64(at.UnixMilli())
	for i := range uuidTimestampBytes {
		shift := uint((uuidTimestampBytes - 1 - i) * bitsPerByte)
		id[i] = byte(ms >> shift)
	}
	id[uuidVersionByte] = id[uuidVersionByte]&uuidLowNibble | uuidVersionBits
	id[uuidVariantByte] = id[uuidVariantByte]&uuidVariantMask | uuidVariantBits
	return id
}

type taggedBuild struct {
	id    uuid.UUID
	image string
	cache string
}

func (f *imageSweepFixture) tagBuild(id uuid.UUID) taggedBuild {
	f.built++
	b := taggedBuild{id: id, image: fakeDigest("bbbb", f.built), cache: fakeDigest("dddd", f.built)}
	f.registry.tag(f.repoPath, locoControllerV1.BuildImageTagPrefix+id.String(), b.image)
	f.registry.tag(f.repoPath, locoControllerV1.BuildCacheTagPrefix+id.String(), b.cache)
	return b
}

func (f *imageSweepFixture) unfinishedBuild(t *testing.T, status genDb.BuildStatus, finished *time.Time) taggedBuild {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	key := buildsource.Key(id)
	repository := testRegistryHost + "/" + f.repoPath
	if _, err := f.pool.Exec(f.ctx, `
INSERT INTO builds (platform, id, resource_id, cluster_id, status, source_type, source_key, source_size,
                    dockerfile_path, image_repository, requested_by_audit_id, finished_at)
VALUES ('linux/amd64', $1, $2, $3, $4, 'upload', $5, 10, 'Dockerfile', $6, $7, $8)`,
		id, f.resourceID, f.clusterID, status, key, repository, f.requestedBy, finished,
	); err != nil {
		t.Fatalf("insert build: %v", err)
	}
	return f.tagBuild(id)
}

func (f *imageSweepFixture) wantTagsGone(t *testing.T, builds ...taggedBuild) {
	t.Helper()
	for _, b := range builds {
		if f.registry.has(f.repoPath, b.image) || f.registry.has(f.repoPath, b.cache) {
			t.Errorf("build %s still has its tags", b.id)
		}
	}
}

func (f *imageSweepFixture) wantTagsKept(t *testing.T, builds ...taggedBuild) {
	t.Helper()
	for _, b := range builds {
		imageTag := locoControllerV1.BuildImageTagPrefix + b.id.String()
		cacheTag := locoControllerV1.BuildCacheTagPrefix + b.id.String()
		if !f.registry.hasTag(f.repoPath, imageTag) || !f.registry.hasTag(f.repoPath, cacheTag) {
			t.Errorf("build %s lost its tags", b.id)
		}
	}
}

func TestImageSweepDeletesTagsOfUnfinishedBuilds(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	kept := f.succeeded(t)
	now := time.Now()
	old := now.Add(-testTagOld)
	recent := now.Add(-testTagRecent)

	failed := f.unfinishedBuild(t, genDb.BuildStatusFailed, &old)
	canceled := f.unfinishedBuild(t, genDb.BuildStatusCanceled, &old)
	recentlyCanceled := f.unfinishedBuild(t, genDb.BuildStatusCanceled, &recent)
	vanished := f.tagBuild(uuidV7At(t, old))
	vanishedRecently := f.tagBuild(uuidV7At(t, recent))

	sharedID := uuid.Must(uuid.NewV7())
	if _, err := f.pool.Exec(f.ctx, `
INSERT INTO builds (platform, id, resource_id, cluster_id, status, source_type, source_key, source_size,
                    dockerfile_path, image_repository, requested_by_audit_id, finished_at)
VALUES ('linux/amd64', $1, $2, $3, 'failed', 'upload', $4, 10, 'Dockerfile', $5, $6, $7)`,
		sharedID, f.resourceID, f.clusterID, buildsource.Key(sharedID), testRegistryHost+"/"+f.repoPath,
		f.requestedBy, old,
	); err != nil {
		t.Fatalf("insert build: %v", err)
	}
	sharedTag := locoControllerV1.BuildImageTagPrefix + sharedID.String()
	f.registry.tag(f.repoPath, sharedTag, kept.image)
	f.registry.tag(f.repoPath, "latest", fakeDigest("eeee", 1))

	result := f.sweep(t)
	if result.StaleTags != 6 {
		t.Fatalf("deleted %d stale tags, want 6", result.StaleTags)
	}
	f.wantTagsGone(t, failed, canceled, vanished)
	f.wantTagsKept(t, recentlyCanceled, vanishedRecently)
	f.wantKept(t, kept)
	if !f.registry.hasTag(f.repoPath, sharedTag) {
		t.Fatal("a failed build's tag that shares a kept build's digest was deleted")
	}
	if !f.registry.hasTag(f.repoPath, "latest") {
		t.Fatal("a tag outside the build tag layout was deleted")
	}
}

func TestImageSweepKeepsStaleTagsDuringBuild(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	old := time.Now().Add(-testTagOld)
	failed := f.unfinishedBuild(t, genDb.BuildStatusFailed, &old)
	running := f.unfinishedBuild(t, genDb.BuildStatusRunning, nil)
	f.registry.tag(f.repoPath, locoControllerV1.BuildImageTagPrefix+running.id.String(), failed.image)

	if result := f.sweep(t); result.StaleTags != 0 {
		t.Fatalf("deleted %d stale tags during build, want 0", result.StaleTags)
	}
	f.wantTagsKept(t, failed, running)
	if len(f.registry.deleted) != 0 {
		t.Fatalf("registry deletes = %v, want none", f.registry.deleted)
	}
}

func TestImageSweepDefersReservedDeletionDuringBuild(t *testing.T) {
	t.Parallel()
	for _, cache := range []bool{false, true} {
		t.Run(fmt.Sprintf("cache=%t", cache), func(t *testing.T) {
			t.Parallel()
			f := newImageSweepFixture(t, 1)
			image := fakeDigest("aaaa", 0)
			cacheDigest := image
			if cache {
				cacheDigest = fakeDigest("cccc", 0)
			}
			old := f.succeededWith(t, image, cacheDigest)
			newest := f.succeeded(t)
			f.registry.deleteFails[old.cache] = 1
			f.sweep(t)
			running := f.unfinishedBuild(t, genDb.BuildStatusRunning, nil)
			if result := f.sweep(t); result.ImagesDeleted != 0 {
				t.Fatalf("deleted %d images during build, want 0", result.ImagesDeleted)
			}
			build := f.build(t, uuid.MustParse(old.id))
			if build.ImageDeletionStartedAt == nil || build.ImageDeletedAt != nil {
				t.Fatal("deferred deletion must remain reserved and unconfirmed")
			}
			f.wantKept(t, old, newest)
			if len(f.registry.deleted) != 0 {
				t.Fatalf("registry deletes = %v, want none", f.registry.deleted)
			}

			if _, err := f.pool.Exec(
				f.ctx,
				`UPDATE builds SET status = 'failed', finished_at = NOW() WHERE id = $1`,
				running.id,
			); err != nil {
				t.Fatal(err)
			}
			if result := f.sweep(t); result.ImagesDeleted != 1 {
				t.Fatalf("deleted %d images after build finished, want 1", result.ImagesDeleted)
			}
			f.wantDeleted(t, old)
			f.wantKept(t, newest)
		})
	}
}

func TestImageSweepKeepsADigestARebuildRecordsMidSweep(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                          string
		retry, oldCache, rebuildCache bool
	}{
		{name: "first delete of image as rebuild image"},
		{name: "first delete of image as rebuild cache", rebuildCache: true},
		{name: "first delete of cache as rebuild image", oldCache: true},
		{name: "first delete of cache as rebuild cache", oldCache: true, rebuildCache: true},
		{name: "stale tag retry as rebuild image", retry: true},
		{name: "stale tag retry as rebuild cache", retry: true, rebuildCache: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newImageSweepFixture(t, 1)
			// The rebuild finishes now, after the seeded builds, so retention keeps it.
			f.now = time.Now().Add(-24 * time.Hour)
			shared, unshared := fakeDigest("aaaa", 0), fakeDigest("cccc", 0)
			oldImage, oldCache := shared, unshared
			if c.oldCache {
				oldImage, oldCache = unshared, shared
			}
			old := f.succeededWith(t, oldImage, oldCache)
			f.succeeded(t)
			if c.retry {
				_, err := f.pool.Exec(
					f.ctx,
					`UPDATE builds SET image_deletion_started_at = NOW(), image_deleted_at = NOW() WHERE id = $1`,
					old.id,
				)
				if err != nil {
					t.Fatalf("mark image deleted: %v", err)
				}
			}
			rebuild := f.unfinishedBuild(t, genDb.BuildStatusRunning, nil)
			image, cache := shared, rebuild.cache
			if c.rebuildCache {
				image, cache = rebuild.image, shared
			}
			f.registry.tag(f.repoPath, locoControllerV1.BuildImageTagPrefix+rebuild.id.String(), image)
			f.registry.tag(f.repoPath, locoControllerV1.BuildCacheTagPrefix+rebuild.id.String(), cache)

			f.sweepWhileBuildSucceeds(t, rebuild.id, image, cache)
			if len(f.registry.deleted) != 0 {
				t.Fatalf("registry deletes before the rebuild's success = %v, want none", f.registry.deleted)
			}
			f.sweep(t)
			if !c.retry && !f.imageDeleted(t, old) {
				t.Fatal("deletion sharing a succeeded build's digest must finish")
			}
			if !f.registry.has(f.repoPath, shared) {
				t.Fatal("the sweep deleted the digest a rebuild recorded during the sweep")
			}
			if f.registry.has(f.repoPath, unshared) {
				t.Fatal("the sweep kept the expired build's unshared digest")
			}
		})
	}
}

// sweepWhileBuildSucceeds sweeps while a transaction that records the build's success is uncommitted.
func (f *imageSweepFixture) sweepWhileBuildSucceeds(t *testing.T, buildID uuid.UUID, image, cache string) {
	t.Helper()
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rollbackErr := tx.Rollback(f.ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Errorf("roll back success: %v", rollbackErr)
		}
	})
	qtx := genDb.New(tx)
	if err = qtx.LockBuildResource(f.ctx, buildID); err != nil {
		t.Fatal(err)
	}
	if _, err = qtx.FinishBuild(f.ctx, genDb.FinishBuildParams{
		ID:          buildID,
		ClusterID:   &f.clusterID,
		Status:      genDb.BuildStatusSucceeded,
		ImageDigest: &image,
		CacheDigest: &cache,
	}); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestImageSweepBoundsTagDeletesPerRun(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	f.succeeded(t)
	old := time.Now().Add(-testTagOld)
	first := f.unfinishedBuild(t, genDb.BuildStatusFailed, &old)
	second := f.unfinishedBuild(t, genDb.BuildStatusFailed, &old)
	f.sweeper = f.newSweeperWith(1, 1)

	if result := f.sweep(t); result.StaleTags != 1 {
		t.Fatalf("first run deleted %d stale tags, want 1", result.StaleTags)
	}
	f.sweep(t)
	f.sweep(t)
	f.sweep(t)
	f.wantTagsGone(t, first, second)
}

func TestImageSweepCountsOnlyDeletedTagsAgainstTheLimit(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	kept := f.succeeded(t)
	old := time.Now().Add(-testTagOld)
	shared := uuidV7At(t, old.Add(-time.Hour)).String()
	f.registry.tag(f.repoPath, locoControllerV1.BuildImageTagPrefix+shared, kept.image)
	f.registry.tag(f.repoPath, locoControllerV1.BuildCacheTagPrefix+shared, kept.image)
	f.tagBuild(uuidV7At(t, old))
	f.sweeper = f.newSweeperWith(1, 1)

	if result := f.sweep(t); result.StaleTags != 1 {
		t.Fatalf("deleted %d stale tags, want 1", result.StaleTags)
	}
	f.wantKept(t, kept)
}

func sweptRepository(t *testing.T, workspaceID, resourceID uuid.UUID) string {
	t.Helper()
	repository := imagepath.Repository(testRegistryHost, testRegistryPrefix, workspaceID, resourceID)
	path, err := imagepath.Path(testRegistryHost, repository)
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}
	return path
}

func (f *imageSweepFixture) deletedResourceRepository(t *testing.T) string {
	t.Helper()
	gone := f.otherResource(t)
	if _, err := f.pool.Exec(f.ctx, `DELETE FROM resources WHERE id = $1`, gone); err != nil {
		t.Fatalf("delete resource: %v", err)
	}
	return sweptRepository(t, f.workspaceID, gone)
}

func TestImageSweepToleratesEmptyRepositories(t *testing.T) {
	t.Parallel()
	f := newImageSweepFixture(t, 1)
	kept := f.succeeded(t)
	emptyLive := sweptRepository(t, f.workspaceID, f.otherResource(t))
	emptyOrphan := f.deletedResourceRepository(t)
	f.registry.mu.Lock()
	f.registry.tags[emptyLive] = map[string]string{}
	f.registry.tags[emptyOrphan] = map[string]string{}
	f.registry.mu.Unlock()

	for range len(f.registry.tags) {
		result := f.sweep(t)
		if result.OrphanRepositories != 0 || result.OrphanManifests != 0 || result.StaleTags != 0 {
			t.Fatalf("sweep over empty repositories = %+v, want nothing removed", result)
		}
	}
	f.wantKept(t, kept)
}

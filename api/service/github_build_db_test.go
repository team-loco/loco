package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/buildsource"
	"github.com/team-loco/loco/api/pkg/githubapp"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/internal/githubtest"
)

const (
	githubBuildInstallation = 501
	githubBuildRepo         = "Acme/Web"
	githubBuildSHA          = "2222222222222222222222222222222222222222"
	githubBuildBranch       = "main"
	appMain                 = "app/main.go"
)

const (
	mainGo = "main.go"
)

type gitHubBuildFixture struct {
	*buildFixture
	host   *githubtest.Server
	repo   *githubtest.Repo
	worker *GitHubSourceWorker
}

// synthetic archive files, each under the host's top-level folder.
func commitArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "Acme-Web-2222222/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range files {
			if !yield(name) {
				return
			}
		}
	}) {
		body := files[name]
		hdr := &tar.Header{Name: "Acme-Web-2222222/" + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newGitHubBuildFixture(t *testing.T) *gitHubBuildFixture {
	t.Helper()
	f := newBuildFixture(t)
	f.server.config.SourceMaxBytes = 1 << 20
	f.server.config.SourceMaxContextBytes = 1 << 20
	f.server.config.SourceMaxContextFiles = 100
	host := githubtest.New(t)
	repo := &githubtest.Repo{
		FullName:      githubBuildRepo,
		DefaultBranch: githubBuildBranch,
		Branches: map[string]githubtest.Commit{
			githubBuildBranch: {SHA: githubBuildSHA, Message: "Ship it\n\nDetails"},
		},
		Archives: map[string][]byte{},
	}
	host.AddInstallation(githubBuildInstallation, "Acme", repo)
	app := githubapp.New(fakeConfig(host), http.DefaultClient)
	jobs, err := river.NewClient(riverpgxv5.New(f.pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	f.server.github, f.server.jobs = app, jobs
	if _, err = f.queries.LinkGitHubInstallation(t.Context(), genDb.LinkGitHubInstallationParams{
		ID: githubBuildInstallation, OrgID: f.tenant.orgID, AccountLogin: "Acme",
	}); err != nil {
		t.Fatal(err)
	}
	return &gitHubBuildFixture{
		buildFixture: f, host: host, repo: repo,
		worker: NewGitHubSourceWorker(f.pool, f.queries, app, f.bucket, f.server.config, f.server.counts),
	}
}

func (f *gitHubBuildFixture) saveSource(t *testing.T, folder string, dockerfile *string) {
	t.Helper()
	if _, err := f.queries.UpsertGitHubSource(t.Context(), genDb.UpsertGitHubSourceParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, InstallationID: githubBuildInstallation,
		Repository: githubBuildRepo, Branch: githubBuildBranch, Folder: folder, DockerfilePath: dockerfile,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *gitHubBuildFixture) createGitHubBuild(t *testing.T) *buildv1.Build {
	t.Helper()
	created, err := f.server.CreateGitHubBuild(f.ctx, &buildv1.CreateGitHubBuildRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	if err != nil {
		t.Fatalf("create GitHub build: %v", err)
	}
	return created.GetBuild()
}

// work runs the first attempt of the download job the build queued.
func (f *gitHubBuildFixture) work(t *testing.T, build *buildv1.Build) {
	t.Helper()
	if err := f.attempt(t.Context(), t, build, 1); err != nil {
		t.Fatalf("work: %v", err)
	}
}

func (f *gitHubBuildFixture) attempt(ctx context.Context, t *testing.T, build *buildv1.Build, attempt int) error {
	t.Helper()
	var raw []byte
	if err := f.pool.QueryRow(t.Context(), "SELECT args FROM river_job WHERE kind = $1 AND args->>'build_id' = $2",
		GitHubSourceArgs{}.Kind(), build.GetId()).Scan(&raw); err != nil {
		t.Fatalf("read queued job: %v", err)
	}
	var args GitHubSourceArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		t.Fatal(err)
	}
	job := &river.Job[GitHubSourceArgs]{
		JobRow: &rivertype.JobRow{Attempt: attempt, MaxAttempts: GitHubSourceAttempts}, Args: args,
	}
	return f.worker.Work(ctx, job)
}

func TestGitHubBuildRecordsTheCommitAndQueuesTheDownload(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.saveSource(t, "app", nil)

	build := f.createGitHubBuild(t)
	wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)
	if build.GetSourceType() != buildSourceTypeGitHub || build.GetGitRepository() != githubBuildRepo ||
		build.GetGitCommit() != githubBuildSHA || build.GetGitBranch() != githubBuildBranch ||
		build.GetGitCommitMessage() != "Ship it" || build.GetContext() != "app" ||
		build.GetOriginEnvironmentId() != f.envID.String() {
		t.Fatalf("build = %v", build)
	}
	var args GitHubSourceArgs
	var raw []byte
	if err := f.pool.QueryRow(t.Context(), "SELECT args FROM river_job WHERE kind = $1", args.Kind()).
		Scan(&raw); err != nil {
		t.Fatalf("queued job: %v", err)
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.BuildID.String() != build.GetId() ||
		args.InstallationID != githubBuildInstallation {
		t.Fatalf("job args = %s, %v", raw, err)
	}
	_, err := f.start(build.GetId())
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestGitHubBuildNeedsASavedSource(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	_, err := f.server.CreateGitHubBuild(f.ctx, &buildv1.CreateGitHubBuildRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestGitHubBuildRefusesOnlyTheCommitAndSourceTheServiceRuns(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.saveSource(t, "app", nil)
	buildsQueued := func() int {
		return f.count(t, `SELECT count(*) FROM builds WHERE resource_id = $1`)
	}
	refused := func() {
		t.Helper()
		_, err := f.server.CreateGitHubBuild(f.ctx, &buildv1.CreateGitHubBuildRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		})
		wantCode(t, err, connect.CodeAlreadyExists)
	}

	built := f.createGitHubBuild(t)
	if err := f.deployBuilt(f.resourceID, 1, built.GetId()); err != nil {
		t.Fatalf("deploy the build: %v", err)
	}
	refused()
	if n := buildsQueued(); n != 1 {
		t.Fatalf("builds after a refusal = %d, want 1", n)
	}

	f.saveSource(t, "other", nil)
	f.createGitHubBuild(t)
	if n := buildsQueued(); n != 2 {
		t.Fatalf("builds after the folder changed = %d, want 2", n)
	}
	f.saveSource(t, "app", new("Dockerfile.prod"))
	f.createGitHubBuild(t)
	if n := buildsQueued(); n != 3 {
		t.Fatalf("builds after the Dockerfile changed = %d, want 3", n)
	}
	f.saveSource(t, "app", nil)
	refused()
	f.repo.Branches[githubBuildBranch] = githubtest.Commit{
		SHA: "3333333333333333333333333333333333333333", Message: "Next",
	}
	f.createGitHubBuild(t)
	if n := buildsQueued(); n != 4 {
		t.Fatalf("builds after a newer commit = %d, want 4", n)
	}
}

func TestGitHubBuildDownloadQueuesTheBuildLikeAnUpload(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		files      map[string]string
		saved      *string
		dockerfile string
	}{
		{"Dockerfile at the folder root", map[string]string{"app/Dockerfile": "FROM scratch\n", appMain: "x"}, nil,
			"Dockerfile"},
		{
			"no Dockerfile builds with Railpack",
			map[string]string{appMain: "x", "Dockerfile": "FROM scratch\n"},
			nil,
			"",
		},
		{"saved Dockerfile path", map[string]string{appMain: "x", "app/Dockerfile": "x"}, new("deploy/Dockerfile"),
			"deploy/Dockerfile"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newGitHubBuildFixture(t)
			f.repo.Archives[githubBuildSHA] = commitArchive(t, tt.files)
			f.saveSource(t, "app", tt.saved)
			build := f.createGitHubBuild(t)

			f.work(t, build)

			queued := f.get(t, build.GetId())
			wantStatus(t, queued, buildv1.BuildStatus_BUILD_STATUS_QUEUED)
			if queued.GetClusterId() != f.clusterID.String() || queued.GetDockerfilePath() != tt.dockerfile {
				t.Fatalf("queued build = %v, want Dockerfile %q", queued, tt.dockerfile)
			}
			content := f.bucket.Content(buildsource.Key(uuid.MustParse(build.GetId())))
			if int64(len(content)) != queued.GetSourceSize() {
				t.Fatalf("stored %d bytes, build says %d", len(content), queued.GetSourceSize())
			}
			names := archiveNames(t, content)
			if !slices.Contains(names, appMain) || slices.ContainsFunc(names, func(n string) bool {
				return strings.HasPrefix(n, "Acme-Web")
			}) {
				t.Fatalf("stored entries = %v, want them without the top folder", names)
			}
		})
	}
}

func archiveNames(t *testing.T, archive []byte) []string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
	}
}

func TestGitHubBuildDownloadFailureFailsTheBuild(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		archive []byte
		want    string
	}{
		{"missing commit archive", nil, "download the source from GitHub: Not Found"},
		{"malformed archive", []byte("not a tarball"), "invalid source archive"},
		{"escaping symlink", symlinkArchive(t, "../../etc/passwd"), "invalid source archive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newGitHubBuildFixture(t)
			if tt.archive != nil {
				f.repo.Archives[githubBuildSHA] = tt.archive
			}
			f.saveSource(t, ".", nil)
			build := f.createGitHubBuild(t)

			f.work(t, build)

			failed := f.get(t, build.GetId())
			wantStatus(t, failed, buildv1.BuildStatus_BUILD_STATUS_FAILED)
			if !strings.HasPrefix(failed.GetMessage(), tt.want) {
				t.Fatalf("message = %q, want prefix %q", failed.GetMessage(), tt.want)
			}
			var reason string
			if err := f.pool.QueryRow(t.Context(),
				"SELECT reason FROM events WHERE type = $1 AND subject_id = $2",
				events.BuildFailed, build.GetId()).Scan(&reason); err != nil {
				t.Fatalf("build.failed event: %v", err)
			}
			if reason != events.BuildFailureSourceDownload {
				t.Fatalf("reason = %q", reason)
			}
		})
	}
}

func TestGitHubBuildDownloadStopsForACanceledBuild(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.repo.Archives[githubBuildSHA] = commitArchive(t, map[string]string{mainGo: "x"})
	f.saveSource(t, ".", nil)
	build := f.createGitHubBuild(t)
	if _, err := f.cancel(build.GetId()); err != nil {
		t.Fatal(err)
	}

	f.work(t, build)

	wantStatus(t, f.get(t, build.GetId()), buildv1.BuildStatus_BUILD_STATUS_CANCELED)
	if f.bucket.Has(buildsource.Key(uuid.MustParse(build.GetId()))) {
		t.Fatal("a canceled build's source was stored")
	}
}

func TestLocalBuildKeepsTheSavedGitHubSource(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.saveSource(t, ".", nil)
	created := f.create(t, 100)
	f.uploadFor(t, created.GetBuildId(), 100)
	if _, err := f.start(created.GetBuildId()); err != nil {
		t.Fatal(err)
	}
	source, err := f.queries.GetGitHubSource(t.Context(), genDb.GetGitHubSourceParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID,
	})
	if err != nil || source.Repository != githubBuildRepo {
		t.Fatalf("source after a local build = %+v, %v", source, err)
	}
	if f.get(t, created.GetBuildId()).GetSourceType() != buildSourceTypeUpload {
		t.Fatal("the local build is not an upload")
	}
}

func TestNewBuildSupersedesOnlyBuildsFromItsEnvironment(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	resource, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	staging := f.tenant.environment(t, resource.WorkspaceID, "staging")
	startIn := func(environmentID uuid.UUID) string {
		created, createErr := f.server.CreateBuild(f.ctx, &buildv1.CreateBuildRequest{
			ResourceId: f.resourceID.String(), DockerfilePath: new(testDockerfile), SourceSize: 100,
			OriginEnvironmentId: new(environmentID.String()),
		})
		if createErr != nil {
			t.Fatal(createErr)
		}
		f.uploadFor(t, created.GetBuildId(), 100)
		if _, startErr := f.start(created.GetBuildId()); startErr != nil {
			t.Fatal(startErr)
		}
		return created.GetBuildId()
	}

	production := startIn(f.envID)
	startIn(staging)
	wantStatus(t, f.get(t, production), buildv1.BuildStatus_BUILD_STATUS_QUEUED)

	startIn(f.envID)
	wantStatus(t, f.get(t, production), buildv1.BuildStatus_BUILD_STATUS_CANCELED)
}

func symlinkArchive(t *testing.T, target string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, hdr := range []*tar.Header{
		{Name: "Acme-Web-2222222/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "Acme-Web-2222222/link", Typeflag: tar.TypeSymlink, Linkname: target},
	} {
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGitHubBuildCanceledDuringTheDownloadStoresNothing(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.repo.Archives[githubBuildSHA] = commitArchive(t, map[string]string{mainGo: "x"})
	f.saveSource(t, ".", nil)
	build := f.createGitHubBuild(t)
	f.host.OnArchive = func() {
		if _, err := f.cancel(build.GetId()); err != nil {
			t.Error(err)
		}
	}

	f.work(t, build)

	wantStatus(t, f.get(t, build.GetId()), buildv1.BuildStatus_BUILD_STATUS_CANCELED)
	if f.bucket.Has(buildsource.Key(uuid.MustParse(build.GetId()))) {
		t.Fatal("a build canceled during its download kept its source")
	}
}

func TestGitHubBuildDownloadYieldsToANewerBuild(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.repo.Archives[githubBuildSHA] = commitArchive(t, map[string]string{mainGo: "x"})
	f.saveSource(t, ".", nil)
	older := f.createGitHubBuild(t)
	newer := f.createGitHubBuild(t)
	downloads := 0
	f.host.OnArchive = func() { downloads++ }

	f.work(t, older)

	if downloads != 0 {
		t.Fatalf("the superseded build downloaded its source %d times", downloads)
	}
	canceled := f.get(t, older.GetId())
	wantStatus(t, canceled, buildv1.BuildStatus_BUILD_STATUS_CANCELED)
	if canceled.GetMessage() != "superseded by build "+newer.GetId() {
		t.Fatalf("message = %q", canceled.GetMessage())
	}
	if f.bucket.Has(buildsource.Key(uuid.MustParse(older.GetId()))) {
		t.Fatal("the superseded build kept its source")
	}
	wantStatus(t, f.get(t, newer.GetId()), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)
}

func TestGitHubBuildYieldsToABuildRequestedDuringItsDownload(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.repo.Archives[githubBuildSHA] = commitArchive(t, map[string]string{mainGo: "x"})
	f.saveSource(t, ".", nil)
	older := f.createGitHubBuild(t)
	var newer *buildv1.Build
	f.host.OnArchive = func() { newer = f.createGitHubBuild(t) }

	f.work(t, older)

	wantStatus(t, f.get(t, older.GetId()), buildv1.BuildStatus_BUILD_STATUS_CANCELED)
	wantStatus(t, f.get(t, newer.GetId()), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)
	if f.bucket.Has(buildsource.Key(uuid.MustParse(older.GetId()))) {
		t.Fatal("the superseded build kept its source")
	}
}

func TestGitHubBuildRetriesAStoreFailureAndFailsOnTheLastAttempt(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.repo.Archives[githubBuildSHA] = commitArchive(t, map[string]string{mainGo: "x"})
	f.saveSource(t, ".", nil)
	build := f.createGitHubBuild(t)
	key := buildsource.Key(uuid.MustParse(build.GetId()))
	f.bucket.FailPuts(key, GitHubSourceAttempts)

	if err := f.attempt(t.Context(), t, build, 1); err == nil {
		t.Fatal("a failed store completed the job")
	}
	wantStatus(t, f.get(t, build.GetId()), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.attempt(canceled, t, build, GitHubSourceAttempts); err == nil {
		t.Fatal("a stopped job completed")
	}
	wantStatus(t, f.get(t, build.GetId()), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)

	if err := f.attempt(t.Context(), t, build, GitHubSourceAttempts); err != nil {
		t.Fatalf("last attempt: %v", err)
	}
	failed := f.get(t, build.GetId())
	wantStatus(t, failed, buildv1.BuildStatus_BUILD_STATUS_FAILED)
	if failed.GetMessage() != sourceUnstored {
		t.Fatalf("message = %q, want %q", failed.GetMessage(), sourceUnstored)
	}
}

func TestGitHubBuildRetriesARateLimitedDownload(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.repo.Archives[githubBuildSHA] = commitArchive(t, map[string]string{mainGo: "x"})
	f.saveSource(t, ".", nil)
	build := f.createGitHubBuild(t)
	f.host.Throttle(1)

	if err := f.attempt(t.Context(), t, build, 1); err == nil {
		t.Fatal("a rate-limited download completed the job")
	}
	wantStatus(t, f.get(t, build.GetId()), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)

	if err := f.attempt(t.Context(), t, build, 2); err != nil {
		t.Fatalf("second attempt: %v", err)
	}
	wantStatus(t, f.get(t, build.GetId()), buildv1.BuildStatus_BUILD_STATUS_QUEUED)
}

func TestGitHubBuildRetriesWithoutABuildCluster(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.repo.Archives[githubBuildSHA] = commitArchive(t, map[string]string{mainGo: "x"})
	f.saveSource(t, ".", nil)
	build := f.createGitHubBuild(t)
	f.disableBuilds(t, f.clusterID)
	f.disableBuilds(t, f.otherCluster)
	key := buildsource.Key(uuid.MustParse(build.GetId()))

	if err := f.attempt(t.Context(), t, build, 1); err == nil {
		t.Fatal("the job completed without a build cluster")
	}
	wantStatus(t, f.get(t, build.GetId()), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)

	if err := f.attempt(t.Context(), t, build, GitHubSourceAttempts); err != nil {
		t.Fatalf("last attempt: %v", err)
	}
	failed := f.get(t, build.GetId())
	wantStatus(t, failed, buildv1.BuildStatus_BUILD_STATUS_FAILED)
	if !strings.Contains(failed.GetMessage(), "no cluster in this install accepts builds") {
		t.Fatalf("message = %q", failed.GetMessage())
	}
	if f.bucket.Has(key) {
		t.Fatal("the failed build kept its stored source")
	}
}

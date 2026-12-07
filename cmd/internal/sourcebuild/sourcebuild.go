package sourcebuild

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"syscall"

	"connectrpc.com/connect/v2"
	"github.com/team-loco/loco/cmd/internal/gitsource"
	"github.com/team-loco/loco/cmd/internal/sourcepack"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	sourceContentType       = "application/gzip"
	uploadErrorBodyMaxBytes = 4096
)

var (
	errUploadRejected = errors.New(
		"the storage service rejected the source upload; the upload URL may have expired " +
			"or the archive no longer matches the size it was signed for. Run the deploy again",
	)
	errBuildsUnavailable = errors.New("this Loco install cannot build from source")
	s3ErrorCode          = regexp.MustCompile(`<Code>([^<]+)</Code>`)
)

// Builder uploads source and starts builds.
type Builder struct {
	clients *rpc.Clients
	out     *syncWriter
	storage *http.Client
}

// New returns a builder that reports source uploads to out.
func New(clients *rpc.Clients, out io.Writer) *Builder {
	return &Builder{
		clients: clients,
		out:     &syncWriter{out: out},
		storage: rpc.NewHTTPClient(),
	}
}

// Input names what one build of a service compiles: the service's resource, the archive
// to upload, the commit it was packed from, and the Dockerfile relative to the context
// directory of the archive, empty for a Railpack build.
type Input struct {
	ResourceID          string
	OriginEnvironmentID string
	Archive             *sourcepack.Archive
	Commit              gitsource.Commit
	Dockerfile          string
	Context             string
}

// PackedArchive prints what an archive holds, as the deploy reports it before the first build.
func PackedArchive(out io.Writer, archive *sourcepack.Archive, dir string) {
	packedSize := FormatBytes(archive.Size)
	fmt.Fprintf(out, "Packed %d files from %s (%s compressed)\n", archive.Files, dir, packedSize)
}

// Start uploads the archive and queues its build.
func (b *Builder) Start(ctx context.Context, in Input) (*buildv1.Build, error) {
	out := b.out
	created, err := b.createBuild(ctx, in)
	if err != nil {
		return nil, err
	}
	buildID := created.GetBuildId()
	out.printf("Uploading the source for build %s\n", buildID)
	uploadURL := created.GetUploadUrl()
	if uploadErr := b.upload(ctx, uploadURL, in.Archive); uploadErr != nil {
		return nil, uploadErr
	}

	startReq := &buildv1.StartBuildRequest{BuildId: buildID}
	started, err := b.clients.Build.StartBuild(ctx, startReq)
	if unavailable := BuildsUnavailable(err); unavailable != nil {
		return nil, unavailable
	}
	if err != nil {
		return nil, fmt.Errorf("start build %s: %w", buildID, err)
	}

	return started.GetBuild(), nil
}

func (b *Builder) createBuild(ctx context.Context, in Input) (*buildv1.CreateBuildResponse, error) {
	var gitCommit, gitBranch, gitMessage *string
	if commit := in.Commit; commit.SHA != "" {
		gitCommit, gitMessage = &commit.SHA, &commit.Message
		if commit.Branch != "" {
			gitBranch = &commit.Branch
		}
	}
	var dockerfile *string
	if in.Dockerfile != "" {
		dockerfile = &in.Dockerfile
	}
	req := &buildv1.CreateBuildRequest{
		OriginEnvironmentId: new(in.OriginEnvironmentID),
		ResourceId:          in.ResourceID,
		DockerfilePath:      dockerfile,
		SourceSize:          in.Archive.Size,
		Context:             in.Context,
		GitCommit:           gitCommit,
		GitBranch:           gitBranch,
		GitCommitMessage:    gitMessage,
	}
	resp, err := b.clients.Build.CreateBuild(ctx, req)
	if unavailable := BuildsUnavailable(err); unavailable != nil {
		return nil, unavailable
	}
	if connect.CodeOf(err) == connect.CodeInvalidArgument {
		return nil, b.sourceRefused(in.Archive, err)
	}
	if err != nil {
		return nil, fmt.Errorf("create build: %w", err)
	}
	return resp, nil
}

// BuildsUnavailable is the error to show for a call the API refused because it cannot build, or nil.
func BuildsUnavailable(err error) error {
	connectErr, ok := errors.AsType[*connect.Error](err)
	if !ok || connectErr.Code() != connect.CodeFailedPrecondition {
		return nil
	}
	if _, isUnavailable := rpc.ErrorDetail[*buildv1.BuildsUnavailable](err); !isUnavailable {
		return nil
	}
	return fmt.Errorf(
		"%w: %s. Set image on the service in loco.yaml to deploy a prebuilt public image instead",
		errBuildsUnavailable,
		connectErr.Message(),
	)
}

func (b *Builder) sourceRefused(archive *sourcepack.Archive, err error) error {
	message := err.Error()
	if connectErr, ok := errors.AsType[*connect.Error](err); ok {
		message = connectErr.Message()
	}
	largest := make([]string, 0, len(archive.Largest))
	for _, file := range archive.Largest {
		size := FormatBytes(file.Size)
		described := fmt.Sprintf("%s (%s)", file.Path, size)
		largest = append(largest, described)
	}
	if len(largest) > 0 {
		listed := strings.Join(largest, ", ")
		b.out.printf("Largest packed files: %s\n", listed)
	}
	b.out.printf("Nothing was uploaded. Leave out files the build does not need with .dockerignore.\n")
	archiveSize := FormatBytes(archive.Size)
	return fmt.Errorf("the API refused the %s source archive: %s", archiveSize, message)
}

func (b *Builder) upload(ctx context.Context, url string, archive *sourcepack.Archive) error {
	f, err := os.Open(archive.Path)
	if err != nil {
		return fmt.Errorf("open the source archive: %w", err)
	}
	defer f.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, f)
	if err != nil {
		return fmt.Errorf("build the upload request: %w", err)
	}
	req.ContentLength = archive.Size
	req.Header.Set("Content-Type", sourceContentType)

	resp, err := b.storage.Do(req)
	if err != nil {
		if connectionDropped(err) {
			return fmt.Errorf("%w (%w)", errUploadRejected, err)
		}
		return fmt.Errorf("upload the source: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	limited := io.LimitReader(resp.Body, uploadErrorBodyMaxBytes)
	body, readErr := io.ReadAll(limited)
	if readErr != nil {
		body = nil
	}
	detail := resp.Status
	if match := s3ErrorCode.FindSubmatch(body); match != nil {
		detail += ", " + string(match[1])
	}
	if resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w (%s)", errUploadRejected, detail)
	}
	return fmt.Errorf("upload the source: the storage service answered %s", detail)
}

func connectionDropped(err error) bool {
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, net.ErrClosed) {
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// FormatBytes renders a byte count with a binary unit.
func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value := float64(n)
	suffixes := []string{"KiB", "MiB", "GiB", "TiB"}
	suffix := ""
	for _, s := range suffixes {
		value /= unit
		suffix = s
		if value < unit {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", value, suffix)
}

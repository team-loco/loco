package bucket

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/auth"
	"github.com/team-loco/loco/cmd/internal/signedurl"
	"github.com/team-loco/loco/cmd/internal/sourcebuild"
	"github.com/team-loco/loco/cmd/internal/ui"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/internal/sleep"
)

const (
	// signedPartsMax is the most part URLs one SignBucketUploadParts call returns.
	signedPartsMax = 100
	// uploadAttempts is how often one step of an upload is tried; attempt n waits n² seconds after it.
	uploadAttempts = 5
	// uploadStepTimeout bounds the calls that Ctrl-C does not stop.
	uploadStepTimeout = 30 * time.Second
	// completeTimeout is longer than the API gives the store to join the parts.
	completeTimeout = 3 * time.Minute
	// progressInterval is the least time between two updates of the progress line.
	progressInterval = 200 * time.Millisecond
	clearLine        = "\r\x1b[K"
)

var (
	errUploadCanceled = errors.New("upload canceled")
	errFileChanged    = errors.New("the file changed during the upload")
	// errMayHaveFinished is a completion that the store may have carried out without the CLI learning it.
	errMayHaveFinished = errors.New("the upload may have finished")
)

// finalError is a failure that another attempt would meet again.
type finalError struct{ error }

func (e finalError) Unwrap() error { return e.error }

func newUploadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "upload <bucket> <file> [object]",
		Short: "Upload one file to a bucket",
		Long: `Upload one file to a bucket. Without an object name it is stored under the file's own name. A name
that ends in / is a folder to store it in: photos/ stores cat.png as photos/cat.png.

An object that already has the name is replaced without a question, once the whole file has arrived.
An upload that fails or is canceled stores nothing and keeps the object that was there. If the answer to
its last step is lost, the object may have been stored: the error says so and names the command that
shows it.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco bucket upload uploads cat.png
  loco bucket upload uploads cat.png photos/
  loco bucket upload uploads backup.sql.gz backups/2026-12-24.sql.gz`,
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := ""
			if len(args) == 3 {
				key = args[2]
			}
			return runUpload(cmd, args[0], args[1], key)
		},
	}
	addTargetFlags(cmd)
	return cmd
}

func runUpload(cmd *cobra.Command, name, path, key string) error {
	if key == "" || strings.HasSuffix(key, "/") {
		key += filepath.Base(path)
	}
	file, info, err := openRegular(path)
	if err != nil {
		return uploadError(path, name, err)
	}
	defer file.Close()
	t, err := resolveBucket(cmd, name)
	if err != nil {
		return err
	}
	u := &upload{cmd: cmd, target: t, key: key, file: file, info: info, store: rpc.NewHTTPClient()}
	defer u.store.CloseIdleConnections()

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second Ctrl-C ends the command at once.
	context.AfterFunc(ctx, stop)
	err = u.run(ctx)
	if ui.TerminalWidth(cmd.ErrOrStderr()) > 0 {
		fmt.Fprint(cmd.ErrOrStderr(), clearLine)
	}
	mayHaveFinished := errors.Is(err, errMayHaveFinished)
	if err != nil && ctx.Err() != nil && !mayHaveFinished {
		err = errUploadCanceled
	}
	if mayHaveFinished {
		err = fmt.Errorf("%w; check the object's time with %s", err, u.listCommand(name))
	}
	if err != nil {
		return errors.Join(uploadError(path, name, err), u.abort())
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Uploaded %s to %s in %s (%s).\n",
		printable(path), printable(key), name, sourcebuild.FormatBytes(info.Size()))
	return err
}

func uploadError(path, name string, err error) error {
	return fmt.Errorf("upload %s to %s: %w", printable(path), name, err)
}

// openRegular opens the regular file at path; opening a named pipe would wait for its writer.
func openRegular(path string) (*os.File, fs.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s %w", printable(path), errNotRegularFile)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	if info, err = file.Stat(); err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	return file, info, nil
}

// listCommand is the command that lists the folder of the object.
func (u *upload) listCommand(name string) string {
	command := "loco bucket list " + name
	if folder := u.key[:strings.LastIndex(u.key, "/")+1]; folder != "" {
		command += " '" + strings.ReplaceAll(folder, "'", `'\''`) + "'"
	}
	return command + " --env " + u.target.Environment.GetSlug()
}

// upload is one file on its way to one object.
type upload struct {
	cmd    *cobra.Command
	target bucketTarget
	key    string
	file   *os.File
	info   fs.FileInfo
	// store sends the parts.
	store *http.Client
	// id is empty until the upload exists.
	id       string
	partSize int64
	// urls are the signed URLs of the parts from firstSigned on.
	urls        []string
	firstSigned int32
}

// run stores the file as the object, or returns with u.id naming the unfinished upload.
func (u *upload) run(ctx context.Context) error {
	// Ctrl-C does not cut off the calls that make an upload or an object, whose answer says which.
	if err := u.create(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	// An empty file is one empty part.
	parts := max(1, int32((u.info.Size()+u.partSize-1)/u.partSize))
	for part := int32(1); part <= parts; part++ {
		if err := retry(ctx, func() error { return u.send(ctx, part, parts) }); err != nil {
			return err
		}
	}
	if err := u.unchanged(); err != nil {
		return err
	}
	return u.complete(ctx)
}

// clients signs in again, because an upload can outlive the token its command started with.
func (u *upload) clients() (*rpc.Clients, error) {
	login, err := auth.ResolveLocoLogin(u.cmd)
	if err != nil {
		return nil, finalError{err}
	}
	return login.Clients, nil
}

func (u *upload) create(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, uploadStepTimeout)
	defer cancel()
	created, err := u.target.Clients.Resource.CreateBucketUpload(ctx, &resourcev1.CreateBucketUploadRequest{
		ResourceId: u.target.bucket.GetId(), EnvironmentId: u.target.Environment.GetId(),
		Key: u.key, SizeBytes: u.info.Size(), ContentType: mime.TypeByExtension(filepath.Ext(u.key)),
	})
	if err != nil {
		return err
	}
	u.id, u.partSize = created.GetUploadId(), created.GetPartSizeBytes()
	return nil
}

// send stores one part; a failure drops the signed URLs, which can expire or lose their key.
func (u *upload) send(ctx context.Context, part, parts int32) error {
	if index := part - u.firstSigned; index >= int32(len(u.urls)) {
		if err := u.sign(ctx, part, min(signedPartsMax, parts-part+1)); err != nil {
			return err
		}
	}
	offset := int64(part-1) * u.partSize
	size := min(u.partSize, u.info.Size()-offset)
	var body io.Reader = http.NoBody
	if size > 0 {
		body = io.NewSectionReader(u.file, offset, size)
		if out := u.cmd.ErrOrStderr(); ui.TerminalWidth(out) > 0 {
			body = &progress{Reader: body, out: out, sent: offset, total: u.info.Size()}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.urls[part-u.firstSigned], body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	resp, err := signedurl.Do(u.store, req)
	if err != nil {
		u.urls = nil
		if changed := u.unchanged(); changed != nil {
			return changed
		}
		return err
	}
	return resp.Body.Close()
}

func (u *upload) sign(ctx context.Context, first, count int32) error {
	clients, err := u.clients()
	if err != nil {
		return err
	}
	signed, err := clients.Resource.SignBucketUploadParts(ctx, &resourcev1.SignBucketUploadPartsRequest{
		ResourceId: u.target.bucket.GetId(), EnvironmentId: u.target.Environment.GetId(),
		Key: u.key, UploadId: u.id, FirstPartNumber: first, PartCount: count,
	})
	if err != nil {
		return err
	}
	u.urls, u.firstSigned = signed.GetUrls(), first
	return nil
}

// complete makes the object, or fails with errMayHaveFinished once an attempt ended without a clear answer.
func (u *upload) complete(ctx context.Context) error {
	unclear := false
	err := retry(ctx, func() error {
		err := u.requestCompletion(context.WithoutCancel(ctx))
		unclear = unclear || (err != nil && !refused(err))
		return err
	})
	if err != nil && unclear {
		return fmt.Errorf("%w: %w", errMayHaveFinished, err)
	}
	return err
}

// refused reports whether err says that a completion made no object.
func refused(err error) bool {
	if _, notSent := errors.AsType[finalError](err); notSent {
		return true
	}
	switch connect.CodeOf(err) {
	case connect.CodeFailedPrecondition, connect.CodePermissionDenied, connect.CodeUnauthenticated,
		connect.CodeInvalidArgument, connect.CodeNotFound:
		return true
	default:
		return false
	}
}

func (u *upload) requestCompletion(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, completeTimeout)
	defer cancel()
	clients, err := u.clients()
	if err != nil {
		return err
	}
	_, err = clients.Resource.CompleteBucketUpload(ctx, &resourcev1.CompleteBucketUploadRequest{
		ResourceId: u.target.bucket.GetId(), EnvironmentId: u.target.Environment.GetId(),
		Key: u.key, UploadId: u.id, SizeBytes: u.info.Size(),
	})
	return err
}

// abort deletes the parts of an upload that did not finish.
func (u *upload) abort() error {
	if u.id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(u.cmd.Context()), uploadStepTimeout)
	defer cancel()
	clients, err := u.clients()
	if err == nil {
		_, err = clients.Resource.AbortBucketUpload(ctx, &resourcev1.AbortBucketUploadRequest{
			ResourceId:    u.target.bucket.GetId(),
			EnvironmentId: u.target.Environment.GetId(),
			Key:           u.key,
			UploadId:      u.id,
		})
	}
	if err != nil {
		return fmt.Errorf("delete the parts already uploaded (the store deletes them after a day): %w", err)
	}
	return nil
}

// unchanged fails when the file is not the one the upload started with.
func (u *upload) unchanged() error {
	info, err := u.file.Stat()
	if err != nil {
		return err
	}
	if info.Size() != u.info.Size() || !info.ModTime().Equal(u.info.ModTime()) {
		return finalError{errFileChanged}
	}
	return nil
}

// progress shows on out how much of the file has been read for sending.
type progress struct {
	io.Reader
	out         io.Writer
	sent, total int64
	shown       time.Time
}

func (p *progress) Read(b []byte) (int, error) {
	n, err := p.Reader.Read(b)
	p.sent += int64(n)
	if n > 0 && (p.sent == p.total || time.Since(p.shown) >= progressInterval) {
		p.shown = time.Now()
		fmt.Fprintf(
			p.out,
			"%sSent %s of %s",
			clearLine,
			sourcebuild.FormatBytes(p.sent),
			sourcebuild.FormatBytes(p.total),
		)
	}
	return n, err
}

// retry runs step until it succeeds, fails for good, has failed uploadAttempts times or ctx ends.
func retry(ctx context.Context, step func() error) error {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := step()
		if err == nil {
			return nil
		}
		lastAttempt := attempt == uploadAttempts
		if lastAttempt || !transient(err) {
			return err
		}
		if err = sleep.For(ctx, time.Duration(attempt*attempt)*time.Second); err != nil {
			return err
		}
	}
}

// transient reports whether a later attempt can succeed.
func transient(err error) bool {
	if _, final := errors.AsType[finalError](err); final {
		return false
	}
	if _, fromAPI := errors.AsType[*connect.Error](err); !fromAPI {
		return true
	}
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeInternal, connect.CodeDeadlineExceeded:
		return true
	default:
		return false
	}
}

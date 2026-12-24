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
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	// signedPartsMax is the most part URLs one SignBucketUploadParts call returns.
	signedPartsMax = 100
	// uploadAttempts is how often one step of an upload is tried; attempt n waits n² seconds after it.
	uploadAttempts = 5
	// uploadStepTimeout bounds the calls that Ctrl-C does not stop.
	uploadStepTimeout = 30 * time.Second
)

var (
	errUploadCanceled = errors.New("upload canceled")
	errFileChanged    = errors.New("the file changed during the upload")
)

func newUploadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "upload <bucket> <file> [object]",
		Short: "Upload one file to a bucket",
		Long: `Upload one file to a bucket. Without an object name it is stored under the file's own name. A name
that ends in / is a folder to store it in: photos/ stores cat.png as photos/cat.png.

An object that already has the name is replaced without a question, once the whole file has arrived.
An upload that fails or is canceled stores nothing and keeps the object that was there.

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
	u := &upload{cmd: cmd, target: t, key: key, file: file, info: info}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err = u.run(ctx); err != nil && ctx.Err() != nil {
		err = errUploadCanceled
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
	return file, info, err
}

// upload is one file on its way to one object.
type upload struct {
	cmd    *cobra.Command
	target bucketTarget
	key    string
	file   *os.File
	info   fs.FileInfo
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
	return retry(ctx, func() error { return u.complete(context.WithoutCancel(ctx)) })
}

// clients signs in again, because an upload can outlive the token its command started with.
func (u *upload) clients() (*rpc.Clients, error) {
	login, err := auth.ResolveLocoLogin(u.cmd)
	if err != nil {
		return nil, err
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
	if index := part - u.firstSigned; u.urls == nil || index >= int32(len(u.urls)) {
		if err := u.sign(ctx, part, min(signedPartsMax, parts-part+1)); err != nil {
			return err
		}
	}
	offset := int64(part-1) * u.partSize
	size := min(u.partSize, u.info.Size()-offset)
	var body io.Reader = http.NoBody
	if size > 0 {
		body = io.NewSectionReader(u.file, offset, size)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.urls[part-u.firstSigned], body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	resp, err := signedurl.Do(rpc.NewHTTPClient(), req)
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

func (u *upload) complete(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, uploadStepTimeout)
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
		return errFileChanged
	}
	return nil
}

// retry runs step until it succeeds, fails for good or has failed uploadAttempts times.
func retry(ctx context.Context, step func() error) error {
	for attempt := 1; ; attempt++ {
		err := step()
		if err == nil || attempt == uploadAttempts || !transient(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt*attempt) * time.Second):
		}
	}
}

// transient reports whether a later attempt can succeed.
func transient(err error) bool {
	if errors.Is(err, errFileChanged) || errors.Is(err, context.Canceled) {
		return false
	}
	if _, fromAPI := errors.AsType[*connect.Error](err); fromAPI {
		return connect.CodeOf(err) == connect.CodeUnavailable
	}
	return true
}

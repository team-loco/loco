package bucket

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/signedurl"
	"github.com/team-loco/loco/cmd/internal/sourcebuild"
	"github.com/team-loco/loco/internal/rpc"
)

// stdoutPath is the path that stands for standard output.
const stdoutPath = "-"

var errDownloadCanceled = errors.New("download canceled")

func newDownloadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "download <bucket> <object> [path]",
		Short: "Download one object from a bucket",
		Long: `Download one object from a bucket to a file. Without a path it is saved in the current directory
under the last part of its name: photos/cat.png becomes cat.png. A path that is a directory saves it
in there. The path - writes the object to standard output.

A file already at the path is replaced once the whole object has arrived; a download that fails or
is canceled leaves it as it was.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco bucket download uploads photos/cat.png
  loco bucket download uploads photos/cat.png /tmp/pictures/
  loco bucket download uploads backups/db.sql.gz - | gunzip`,
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := ""
			if len(args) == 3 {
				path = args[2]
			}
			return runDownload(cmd, args[0], args[1], path)
		},
	}
	addTargetFlags(cmd)
	return cmd
}

func runDownload(cmd *cobra.Command, name, key, path string) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cmd.SetContext(ctx)

	toStdout := path == stdoutPath
	if !toStdout {
		var err error
		if path, err = destination(key, path); err != nil {
			return err
		}
	}
	t, err := resolveBucket(cmd, name)
	if err != nil {
		return err
	}
	link, err := t.objectURL(cmd, key)
	if err != nil {
		return fmt.Errorf("download %s from %s: %w", printable(key), name, err)
	}
	var size int64
	if toStdout {
		_, err = fetch(ctx, link.GetUrl(), cmd.OutOrStdout())
	} else {
		size, err = fetchFile(ctx, link.GetUrl(), path)
	}
	if err != nil && ctx.Err() != nil {
		return errDownloadCanceled
	}
	if err != nil {
		return fmt.Errorf("download %s from %s: %w", printable(key), name, err)
	}
	if toStdout {
		return nil
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(),
		"Downloaded %s to %s (%s).\n", printable(key), printable(path), sourcebuild.FormatBytes(size))
	return err
}

// destination is the file to save key as: path, or the last part of key in the directory path
// names. That part comes from whoever wrote the object, so it must be a plain file name.
func destination(key, path string) (string, error) {
	directory := path
	if path != "" && !os.IsPathSeparator(path[len(path)-1]) {
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
	}
	name := key[strings.LastIndex(key, "/")+1:]
	if name == "." || !filepath.IsLocal(name) || filepath.Base(name) != name {
		return "", fmt.Errorf(
			"the object name %s does not end in a file name; pass the file to save it as", printable(key),
		)
	}
	return filepath.Join(directory, name), nil
}

// fetchFile downloads url to path. It writes beside path and renames once the object is whole, so
// path never holds part of one.
func fetchFile(ctx context.Context, url, path string) (int64, error) {
	partial := filepath.Join(filepath.Dir(path), ".loco-download-"+rand.Text())
	file, err := os.Create(partial)
	if err != nil {
		return 0, err
	}
	size, err := fetch(ctx, url, file)
	err = errors.Join(err, file.Close())
	if err == nil {
		err = os.Rename(partial, path)
	}
	if err != nil {
		return 0, errors.Join(err, os.Remove(partial))
	}
	return size, nil
}

// fetch writes the object at url to out and checks it has the size the store announced.
func fetch(ctx context.Context, url string, out io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	// The transport would otherwise ask for gzip and unpack an object stored compressed.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := signedurl.Do(rpc.NewHTTPClient(), req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	size, err := io.Copy(out, resp.Body)
	if err != nil {
		return 0, fmt.Errorf("the transfer stopped after %s: %w", sourcebuild.FormatBytes(size), err)
	}
	if size != resp.ContentLength {
		return 0, fmt.Errorf("received %d bytes of an object of %d", size, resp.ContentLength)
	}
	return size, nil
}

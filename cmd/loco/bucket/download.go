package bucket

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

var (
	errDownloadCanceled = errors.New("download canceled")
	errIsDirectory      = errors.New("is a directory; pass the file to save the object as")
	errNotRegularFile   = errors.New("is not a regular file")
	errDanglingLink     = errors.New("is a symbolic link to a file that does not exist")
)

func newDownloadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "download <bucket> <object> [path]",
		Short: "Download one object from a bucket",
		Long: `Download one object from a bucket to a file. Without a path it is saved in the current directory
under the last part of its name: photos/cat.png becomes cat.png. A path that is a directory saves it
in there. The path - writes the object to standard output.

A file already at the path is replaced once the whole object has arrived and keeps its permissions; a
download that fails or is canceled leaves it as it was. A symbolic link stays, and the file it points
to is replaced.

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
	if path == stdoutPath {
		url, err := downloadURL(cmd, name, key)
		if err != nil {
			return err
		}
		_, err = fetch(cmd.Context(), url, cmd.OutOrStdout())
		return downloadError(name, key, err)
	}

	path, err := destination(key, path)
	if err != nil {
		return err
	}
	file, existing, err := replacedFile(path)
	if err != nil {
		return err
	}
	url, err := downloadURL(cmd, name, key)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	size, err := fetchFile(ctx, url, file, existing)
	if err != nil && ctx.Err() != nil {
		return errDownloadCanceled
	}
	if err != nil {
		return downloadError(name, key, err)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(),
		"Downloaded %s to %s (%s).\n", printable(key), printable(path), sourcebuild.FormatBytes(size))
	return err
}

func downloadURL(cmd *cobra.Command, name, key string) (string, error) {
	t, err := resolveBucket(cmd, name)
	if err != nil {
		return "", err
	}
	link, err := t.objectURL(cmd, key)
	return link.GetUrl(), downloadError(name, key, err)
}

func downloadError(name, key string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("download %s from %s: %w", printable(key), name, err)
}

// destination is the file to save key as: path, or the last part of key in the directory path names.
func destination(key, path string) (string, error) {
	if !namesDirectory(path) {
		return path, nil
	}
	name := key[strings.LastIndex(key, "/")+1:]
	if !isFileName(name) {
		return "", fmt.Errorf(
			"the object name %s does not end in a file name; pass the file to save it as", printable(key),
		)
	}
	return filepath.Join(path, name), nil
}

// namesDirectory reports whether path is empty, ends in a separator or is a directory.
func namesDirectory(path string) bool {
	if path == "" || os.IsPathSeparator(path[len(path)-1]) {
		return true
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// isFileName reports whether name, which whoever wrote the object chose, stays in its directory.
func isFileName(name string) bool {
	return name != "." && filepath.IsLocal(name) && filepath.Base(name) == name
}

// replacedFile follows path to the regular file a download replaces, whose info is nil when there is none.
func replacedFile(path string) (string, fs.FileInfo, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, linkErr := os.Lstat(path); linkErr == nil {
			return "", nil, fmt.Errorf("%s %w", printable(path), errDanglingLink)
		}
		return path, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if info.IsDir() {
		return "", nil, fmt.Errorf("%s %w", printable(path), errIsDirectory)
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%s %w", printable(path), errNotRegularFile)
	}
	file, err := filepath.EvalSymlinks(path)
	return file, info, err
}

// fetchFile downloads url beside path and renames it there once whole, so path never holds a part.
func fetchFile(ctx context.Context, url, path string, existing fs.FileInfo) (int64, error) {
	partial := filepath.Join(filepath.Dir(path), ".loco-download-"+rand.Text())
	file, err := createPartial(partial, existing)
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

// createPartial creates path with the permissions of the existing file, or the default ones without one.
func createPartial(path string, existing fs.FileInfo) (*os.File, error) {
	if existing == nil {
		return os.Create(path)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, existing.Mode().Perm()); err != nil {
		return nil, errors.Join(err, file.Close(), os.Remove(path))
	}
	return file, nil
}

// fetch writes the object at url to out; a body shorter than its Content-Length is an error.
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
	return size, nil
}

package buildsource

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/team-loco/loco/internal/archivepath"
)

// maxTrailingBytes bounds the padding after the tar end marker, as the builder's extractor does.
const maxTrailingBytes = 1 << 20

var (
	// ErrInvalidArchive means the archive cannot be built: malformed, unsafe, or over its Limits.
	ErrInvalidArchive = errors.New("invalid source archive")
	// ErrLimitExceeded means the archive is over one of its Limits.
	ErrLimitExceeded = fmt.Errorf("%w: it is too large", ErrInvalidArchive)
)

// Limits are the upload's compressed size and the builder's extracted size and entry count.
type Limits struct {
	MaxArchiveBytes int64
	MaxContextBytes int64
	MaxEntries      int
}

// Repack copies a commit archive to w without its top-level folder and reports whether probe names a regular file.
func Repack(r io.Reader, w io.Writer, limits Limits, probe string) (bool, error) {
	input := &sourceReader{r: r, limit: limits.MaxArchiveBytes}
	output := &sinkWriter{w: w}
	gz, err := gzip.NewReader(input)
	if err != nil {
		return false, cause(input, output, fmt.Errorf("%w: %w", ErrInvalidArchive, err))
	}
	out := gzip.NewWriter(output)
	tw := tar.NewWriter(out)
	rp := repacker{
		in: tar.NewReader(gz), out: tw, limits: limits, tree: archivepath.NewTree(),
		files: map[string]bool{}, links: map[string]string{},
	}
	if err = rp.copy(); err != nil {
		return false, cause(input, output, err)
	}
	// Reading past the tar end checks the gzip trailer, so a corrupted or truncated download fails.
	trailing, err := io.CopyN(io.Discard, gz, maxTrailingBytes+1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, cause(input, output, fmt.Errorf("%w: %w", ErrInvalidArchive, err))
	}
	if trailing > maxTrailingBytes {
		return false, fmt.Errorf("%w: data after the tar archive", ErrInvalidArchive)
	}
	if err = tw.Close(); err != nil {
		return false, fmt.Errorf("finish source archive: %w", err)
	}
	if err = out.Close(); err != nil {
		return false, fmt.Errorf("finish source archive: %w", err)
	}
	return rp.regularFile(probe), nil
}

type repacker struct {
	in      *tar.Reader
	out     *tar.Writer
	limits  Limits
	top     string
	entries int
	written int64
	tree    *archivepath.Tree
	// files and links record the regular files and symlinks for resolving the probe.
	files map[string]bool
	links map[string]string
}

// regularFile follows name through symlinks, at most one hop per entry, to a regular file.
func (rp *repacker) regularFile(name string) bool {
	for range len(rp.links) + 1 {
		if rp.files[name] {
			return true
		}
		target, isLink := rp.links[name]
		if !isLink {
			return false
		}
		name = path.Join(path.Dir(name), target)
	}
	return false
}

func (rp *repacker) copy() error {
	for {
		hdr, err := rp.in.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidArchive, err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if err = rp.entry(hdr); err != nil {
			return err
		}
	}
	if rp.entries == 0 {
		return fmt.Errorf("%w: it holds no files", ErrInvalidArchive)
	}
	return nil
}

func (rp *repacker) entry(hdr *tar.Header) error {
	name, err := rp.strip(hdr.Name)
	if err != nil || name == "" {
		return err
	}
	rp.entries++
	if rp.entries > rp.limits.MaxEntries {
		return fmt.Errorf("%w: more than %d entries", ErrLimitExceeded, rp.limits.MaxEntries)
	}
	if err = rp.tree.Add(name, entryKind(hdr.Typeflag)); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidArchive, err)
	}
	out := &tar.Header{Name: name, Mode: hdr.Mode, ModTime: hdr.ModTime, Typeflag: hdr.Typeflag}
	switch hdr.Typeflag {
	case tar.TypeDir:
		out.Name += "/"
	case tar.TypeSymlink:
		if err = archivepath.CheckSymlink(name, hdr.Linkname); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidArchive, err)
		}
		out.Linkname = hdr.Linkname
		rp.links[name] = hdr.Linkname
	case tar.TypeReg:
		rp.written += hdr.Size
		if rp.written > rp.limits.MaxContextBytes {
			return fmt.Errorf("%w: more than %d bytes extracted", ErrLimitExceeded, rp.limits.MaxContextBytes)
		}
		out.Size = hdr.Size
		rp.files[name] = true
	default:
		return fmt.Errorf("%w: entry %q has unsupported type %q", ErrInvalidArchive, hdr.Name, hdr.Typeflag)
	}
	if err = rp.out.WriteHeader(out); err != nil {
		return fmt.Errorf("write source archive: %w", err)
	}
	if _, err = io.Copy(rp.out, rp.in); err != nil {
		return fmt.Errorf("%w: entry %q: %w", ErrInvalidArchive, hdr.Name, err)
	}
	return nil
}

func entryKind(typeflag byte) archivepath.Kind {
	switch typeflag {
	case tar.TypeDir:
		return archivepath.Dir
	case tar.TypeSymlink:
		return archivepath.Symlink
	default:
		return archivepath.File
	}
}

// strip returns the entry's path below the top-level folder, empty for the folder itself.
func (rp *repacker) strip(name string) (string, error) {
	top, rest, _ := strings.Cut(strings.TrimSuffix(name, "/"), "/")
	if rp.top == "" {
		rp.top = top
	}
	if top != rp.top || top == "" || top == ".." {
		return "", fmt.Errorf("%w: entry %q is outside the archive's top folder", ErrInvalidArchive, name)
	}
	if rest == "" {
		return "", nil
	}
	cleaned, err := archivepath.Clean(rest)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidArchive, err)
	}
	return cleaned, nil
}

// sourceReader fails a read once more than limit bytes came through, and keeps the source's own read error.
type sourceReader struct {
	r      io.Reader
	limit  int64
	read   int64
	failed error
}

func (c *sourceReader) Read(p []byte) (int, error) {
	if c.read > c.limit {
		return 0, ErrLimitExceeded
	}
	if room := c.limit + 1 - c.read; int64(len(p)) > room {
		p = p[:room]
	}
	n, err := c.r.Read(p)
	c.read += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		c.failed = err
	}
	return n, err
}

// sinkWriter keeps the error of a failed write.
type sinkWriter struct {
	w      io.Writer
	failed error
}

func (s *sinkWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil {
		s.failed = err
	}
	return n, err
}

// cause is the error a failed Repack returns: the size limit, a read or write failure, or err.
func cause(input *sourceReader, output *sinkWriter, err error) error {
	switch {
	case input.read > input.limit:
		return fmt.Errorf("%w: more than %d bytes compressed", ErrLimitExceeded, input.limit)
	case input.failed != nil:
		return fmt.Errorf("read the source: %w", input.failed)
	case output.failed != nil:
		return fmt.Errorf("write the source: %w", output.failed)
	}
	return err
}

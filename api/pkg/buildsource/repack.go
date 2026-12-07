package buildsource

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
)

var (
	// ErrInvalidArchive means the archive is not a gzipped tarball of one top-level folder with safe paths.
	ErrInvalidArchive = errors.New("invalid source archive")
	// ErrLimitExceeded means the archive is over one of its Limits.
	ErrLimitExceeded = errors.New("source archive is too large")
)

// Limits bound a downloaded source the way an uploaded one is bounded: its compressed size, as
// the API caps uploads, and its extracted size and entries, as the builder caps extraction.
type Limits struct {
	MaxArchiveBytes int64
	MaxContextBytes int64
	MaxEntries      int
}

// Repack copies a commit archive as repository hosts serve it, a gzipped tarball with every entry
// under one top-level folder, to w as a gzipped tarball without that folder. It reports whether
// the archive holds a regular file at probe, relative to the stripped root.
func Repack(r io.Reader, w io.Writer, limits Limits, probe string) (bool, error) {
	input := &cappedReader{r: r, limit: limits.MaxArchiveBytes}
	gz, err := gzip.NewReader(input)
	if err != nil {
		return false, input.blame(fmt.Errorf("%w: %w", ErrInvalidArchive, err))
	}
	out := gzip.NewWriter(w)
	tw := tar.NewWriter(out)
	rp := repacker{in: tar.NewReader(gz), out: tw, limits: limits, probe: probe}
	if err = rp.copy(); err != nil {
		return false, input.blame(err)
	}
	if err = tw.Close(); err != nil {
		return false, fmt.Errorf("finish source archive: %w", err)
	}
	if err = out.Close(); err != nil {
		return false, fmt.Errorf("finish source archive: %w", err)
	}
	return rp.found, nil
}

type repacker struct {
	in      *tar.Reader
	out     *tar.Writer
	limits  Limits
	probe   string
	top     string
	entries int
	written int64
	found   bool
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
	out := &tar.Header{Name: name, Mode: hdr.Mode, ModTime: hdr.ModTime, Typeflag: hdr.Typeflag}
	switch hdr.Typeflag {
	case tar.TypeDir:
		out.Name += "/"
	case tar.TypeSymlink:
		out.Linkname = hdr.Linkname
	case tar.TypeReg:
		rp.written += hdr.Size
		if rp.written > rp.limits.MaxContextBytes {
			return fmt.Errorf("%w: more than %d bytes extracted", ErrLimitExceeded, rp.limits.MaxContextBytes)
		}
		out.Size = hdr.Size
		rp.found = rp.found || name == rp.probe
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
	if strings.ContainsAny(rest, "\\\x00") || path.IsAbs(rest) || path.Clean(rest) != rest ||
		slices.Contains(strings.Split(rest, "/"), "..") {
		return "", fmt.Errorf("%w: entry %q leaves the archive", ErrInvalidArchive, name)
	}
	return rest, nil
}

// cappedReader fails a read once more than limit bytes came through, so a large archive stops there.
type cappedReader struct {
	r     io.Reader
	limit int64
	read  int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.read > c.limit {
		return 0, ErrLimitExceeded
	}
	if room := c.limit + 1 - c.read; int64(len(p)) > room {
		p = p[:room]
	}
	n, err := c.r.Read(p)
	c.read += int64(n)
	return n, err
}

// blame reports the size limit instead of err when the archive ran past it.
func (c *cappedReader) blame(err error) error {
	if c.read > c.limit {
		return fmt.Errorf("%w: more than %d bytes compressed", ErrLimitExceeded, c.limit)
	}
	return err
}

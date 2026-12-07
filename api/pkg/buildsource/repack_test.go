package buildsource_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/team-loco/loco/api/pkg/buildsource"
)

const (
	scratchDockerfile = "FROM scratch\n"
)

// entry is one synthetic tarball entry; a name ending in / is a directory.
type entry struct {
	name     string
	body     string
	typeflag byte
	linkname string
}

// tarball builds a gzipped tarball shaped like a repository host's commit archive: a pax global
// header, then every entry under one top-level folder.
func tarball(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(hdr *tar.Header, body string) {
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	write(&tar.Header{
		Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header",
		PAXRecords: map[string]string{"comment": "1111111111111111111111111111111111111111"},
	}, "")
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typeflag, Linkname: e.linkname}
		switch {
		case e.typeflag != 0:
		case strings.HasSuffix(e.name, "/"):
			hdr.Typeflag, hdr.Mode = tar.TypeDir, 0o755
		default:
			hdr.Typeflag, hdr.Size = tar.TypeReg, int64(len(e.body))
		}
		write(hdr, e.body)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func read(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	files := map[string]string{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = string(body) + hdr.Linkname
	}
}

const (
	topA = "top/a"
	topB = "top/b"
)

var limits = buildsource.Limits{MaxArchiveBytes: 1 << 20, MaxContextBytes: 1 << 20, MaxEntries: 100}

func TestRepackStripsTheTopFolderAndFindsTheProbe(t *testing.T) {
	t.Parallel()
	archive := tarball(t,
		entry{name: "acme-web-1111111/"},
		entry{name: "acme-web-1111111/app/"},
		entry{name: "acme-web-1111111/app/Dockerfile", body: scratchDockerfile},
		entry{name: "acme-web-1111111/app/main.go", body: "package main\n"},
		entry{name: "acme-web-1111111/app/link", typeflag: tar.TypeSymlink, linkname: "main.go"},
		entry{name: "acme-web-1111111/README.md", body: "hello\n"},
	)
	var out bytes.Buffer
	found, err := buildsource.Repack(bytes.NewReader(archive), &out, limits, "app/Dockerfile")
	if err != nil {
		t.Fatalf("repack: %v", err)
	}
	if !found {
		t.Fatal("app/Dockerfile not found")
	}
	got := read(t, out.Bytes())
	want := map[string]string{
		"app/": "", "app/Dockerfile": scratchDockerfile, "app/main.go": "package main\n", "app/link": "main.go",
		"README.md": "hello\n",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("entries = %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}

	found, err = buildsource.Repack(bytes.NewReader(archive), io.Discard, limits, "Dockerfile")
	if err != nil || found {
		t.Fatalf("root Dockerfile: found %v, err %v", found, err)
	}
}

func TestRepackFollowsADockerfileSymlink(t *testing.T) {
	t.Parallel()
	archive := tarball(t,
		entry{name: "top/docker/Dockerfile.prod", body: scratchDockerfile},
		entry{name: "top/Dockerfile", typeflag: tar.TypeSymlink, linkname: "docker/Dockerfile.prod"},
		entry{name: "top/broken", typeflag: tar.TypeSymlink, linkname: "missing"},
		entry{name: "top/loop", typeflag: tar.TypeSymlink, linkname: "loop"},
	)
	for probe, want := range map[string]bool{"Dockerfile": true, "broken": false, "loop": false} {
		found, err := buildsource.Repack(bytes.NewReader(archive), io.Discard, limits, probe)
		if err != nil || found != want {
			t.Errorf("probe %s: found %v, err %v, want %v", probe, found, err, want)
		}
	}
}

func TestRepackRefusesBadArchives(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 600)
	tests := []struct {
		name    string
		archive []byte
		limits  buildsource.Limits
		want    error
	}{
		{"not gzip", []byte("not an archive"), limits, buildsource.ErrInvalidArchive},
		{"corrupted checksum", corruptChecksum(tarball(t, entry{name: topA, body: "a"})), limits,
			buildsource.ErrInvalidArchive},
		{
			"missing trailer",
			trimTrailer(tarball(t, entry{name: topA, body: "a"})),
			limits,
			buildsource.ErrInvalidArchive,
		},
		{"truncated", tarball(t, entry{name: topA, body: "a"})[:40], limits, buildsource.ErrInvalidArchive},
		{"empty", tarball(t), limits, buildsource.ErrInvalidArchive},
		{"parent path", tarball(t, entry{name: "top/"}, entry{name: "top/../escape", body: "x"}), limits,
			buildsource.ErrInvalidArchive},
		{"second top folder", tarball(t, entry{name: topA, body: "a"}, entry{name: "other/b", body: "b"}), limits,
			buildsource.ErrInvalidArchive},
		{"absolute path", tarball(t, entry{name: "/etc/passwd", body: "x"}), limits, buildsource.ErrInvalidArchive},
		{
			"absolute symlink",
			tarball(t, entry{name: "top/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}),
			limits,
			buildsource.ErrInvalidArchive,
		},
		{"escaping symlink", tarball(t, entry{name: "top/dir/link", typeflag: tar.TypeSymlink, linkname: "../../x"}),
			limits, buildsource.ErrInvalidArchive},
		{"hard link", tarball(t, entry{name: topA, body: "a"},
			entry{name: topB, typeflag: tar.TypeLink, linkname: topA}), limits, buildsource.ErrInvalidArchive},
		{
			"compressed size",
			tarball(t, entry{name: topA, body: big}),
			buildsource.Limits{
				MaxArchiveBytes: 64,
				MaxContextBytes: 1 << 20,
				MaxEntries:      100,
			},
			buildsource.ErrLimitExceeded,
		},
		{
			"uncompressed size",
			tarball(t, entry{name: topA, body: big}, entry{name: topB, body: big}),
			buildsource.Limits{
				MaxArchiveBytes: 1 << 20,
				MaxContextBytes: 1000,
				MaxEntries:      100,
			},
			buildsource.ErrLimitExceeded,
		},
		{
			"entries",
			tarball(t, entry{name: topA, body: "a"}, entry{name: topB, body: "b"}),
			buildsource.Limits{
				MaxArchiveBytes: 1 << 20,
				MaxContextBytes: 1 << 20,
				MaxEntries:      1,
			},
			buildsource.ErrLimitExceeded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := buildsource.Repack(bytes.NewReader(tt.archive), io.Discard, tt.limits, "Dockerfile")
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

// corruptChecksum flips a bit of the gzip trailer's CRC-32.
func corruptChecksum(archive []byte) []byte {
	corrupted := slices.Clone(archive)
	corrupted[len(corrupted)-8] ^= 1
	return corrupted
}

// trimTrailer drops the gzip trailer, as a cut-off download would.
func trimTrailer(archive []byte) []byte {
	return archive[:len(archive)-8]
}

var errReset = errors.New("connection reset by peer")

// failingReader serves data, then fails as a dropped connection does.
type failingReader struct{ data []byte }

func (f *failingReader) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		return 0, errReset
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func TestRepackPassesThroughASourceReadError(t *testing.T) {
	t.Parallel()
	archive := tarball(t, entry{name: topA, body: strings.Repeat("a", 4096)})
	_, err := buildsource.Repack(&failingReader{data: archive[:len(archive)/2]}, io.Discard, limits, "Dockerfile")
	if !errors.Is(err, errReset) || errors.Is(err, buildsource.ErrInvalidArchive) {
		t.Fatalf("err = %v, want the read error and not ErrInvalidArchive", err)
	}
}

func TestRepackRefusesAnEntryBelowASymlink(t *testing.T) {
	t.Parallel()
	link := entry{name: "top/d", typeflag: tar.TypeSymlink, linkname: "."}
	escape := entry{name: "top/d/l", typeflag: tar.TypeSymlink, linkname: "../outside"}
	for name, archive := range map[string][]byte{
		"below a symlink":          tarball(t, link, escape),
		"directory over a symlink": tarball(t, link, entry{name: "top/d/"}, escape),
	} {
		_, err := buildsource.Repack(bytes.NewReader(archive), io.Discard, limits, "Dockerfile")
		if !errors.Is(err, buildsource.ErrInvalidArchive) {
			t.Errorf("%s: err = %v, want ErrInvalidArchive", name, err)
		}
	}
}

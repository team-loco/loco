package archivepath_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/team-loco/loco/internal/archivepath"
)

const (
	nested     = "a/b"
	nestedLink = "a/l"
)

func TestClean(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{nested: nested, "a/./b/": nested, "dir/": "dir"} {
		if got, err := archivepath.Clean(name); err != nil || got != want {
			t.Errorf("Clean(%q) = %q, %v, want %q", name, got, err, want)
		}
	}
	for _, name := range []string{"", "/etc/passwd", "../x", "a/../../x", "a\\b", "a\x00b", strings.Repeat("a", 4097)} {
		if _, err := archivepath.Clean(name); !errors.Is(err, archivepath.ErrInvalidName) {
			t.Errorf("Clean(%q) err = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestCheckSymlink(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, target string
		escapes      bool
	}{
		{nestedLink, "b", false},
		{nestedLink, "../c", false},
		{"l", "./a/b", false},
		{"l", "", true},
		{"l", "/etc/passwd", true},
		{"l", "../x", true},
		{nestedLink, "../../x", true},
	}
	for _, tt := range tests {
		err := archivepath.CheckSymlink(tt.name, tt.target)
		if errors.Is(err, archivepath.ErrSymlinkEscapes) != tt.escapes {
			t.Errorf("CheckSymlink(%q, %q) = %v, want escapes %v", tt.name, tt.target, err, tt.escapes)
		}
	}
}

func TestTreeRefusesEntriesThroughSymlinks(t *testing.T) {
	t.Parallel()
	type entry struct {
		name string
		kind archivepath.Kind
	}
	for name, entries := range map[string][]entry{
		"below a symlink":               {{"d", archivepath.Symlink}, {"d/l", archivepath.Symlink}},
		"deep below a symlink":          {{"a/d", archivepath.Symlink}, {"a/d/b/f", archivepath.File}},
		"symlink replacing a directory": {{"d/f", archivepath.File}, {"d", archivepath.Symlink}},
		"directory over a symlink": {
			{"d", archivepath.Symlink}, {"d", archivepath.Dir}, {"d/l", archivepath.Symlink},
		},
	} {
		tree := archivepath.NewTree()
		var err error
		for _, e := range entries {
			if err = tree.Add(e.name, e.kind); err != nil {
				break
			}
		}
		if !errors.Is(err, archivepath.ErrThroughSymlink) {
			t.Errorf("%s: err = %v, want ErrThroughSymlink", name, err)
		}
	}
	tree := archivepath.NewTree()
	for _, e := range []entry{
		{"d/f", archivepath.File}, {"l", archivepath.Symlink}, {"l", archivepath.File}, {"l/f", archivepath.File},
		{"d/g", archivepath.Symlink}, {"e", archivepath.Dir}, {"e/f", archivepath.File},
	} {
		if err := tree.Add(e.name, e.kind); err != nil {
			t.Fatalf("Add(%q) = %v", e.name, err)
		}
	}
}

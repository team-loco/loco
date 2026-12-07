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

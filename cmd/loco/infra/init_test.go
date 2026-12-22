package infra

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/team-loco/loco/internal/locofile"
)

func TestWriteProjectFileFollowsTheUmask(t *testing.T) {
	path := filepath.Join(t.TempDir(), locofile.FileName)
	previous := syscall.Umask(0o002)
	err := writeProjectFile(path, []byte("version: 1\n"))
	syscall.Umask(previous)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o664 {
		t.Fatalf("mode = %o, want 664 under umask 002", got)
	}
}

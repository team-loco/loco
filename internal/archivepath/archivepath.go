// Package archivepath holds the rules a source archive's entry names and symlink targets follow,
// shared by the API, which repacks downloaded sources, and the builder, which extracts them.
package archivepath

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

const maxNameLength = 4096

var (
	// ErrInvalidName means an entry name is empty, too long, absolute, or leaves the archive.
	ErrInvalidName = errors.New("invalid archive entry name")
	// ErrSymlinkEscapes means a symlink's target is empty, absolute, or outside the archive.
	ErrSymlinkEscapes = errors.New("symlink points outside the build context")
	// ErrThroughSymlink means an entry sits below a symlink, or a symlink replaces a directory.
	ErrThroughSymlink = errors.New("entry overlaps a symlink in the archive")
)

// Clean returns the cleaned entry name, or ErrInvalidName for one that could write outside the archive root.
func Clean(name string) (string, error) {
	if name == "" || len(name) > maxNameLength || strings.ContainsRune(name, 0) || strings.Contains(name, `\`) {
		return "", fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	if path.IsAbs(name) {
		return "", fmt.Errorf("%w: %q is absolute", ErrInvalidName, name)
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("%w: %q leaves the build context", ErrInvalidName, name)
		}
	}
	return path.Clean(name), nil
}

// CheckSymlink refuses a symlink at name whose target is empty, absolute, or resolves outside the archive root.
func CheckSymlink(name, target string) error {
	if target == "" || strings.ContainsRune(target, 0) || path.IsAbs(target) {
		return fmt.Errorf("%w: %q has an absolute or empty target %q", ErrSymlinkEscapes, name, target)
	}
	resolved := path.Join(path.Dir(name), target)
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return fmt.Errorf("%q points to %q: %w", name, target, ErrSymlinkEscapes)
	}
	return nil
}

// Tree checks each entry of an archive against the entries before it, so no entry lands below a
// symlink of the archive and no symlink takes the place of a directory.
type Tree struct {
	links map[string]bool
	dirs  map[string]bool
}

func NewTree() *Tree {
	return &Tree{links: map[string]bool{}, dirs: map[string]bool{}}
}

// Add records the cleaned entry name, a symlink when symlink is set.
func (t *Tree) Add(name string, symlink bool) error {
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if t.links[dir] {
			return fmt.Errorf("%w: %q is below symlink %q", ErrThroughSymlink, name, dir)
		}
	}
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		t.dirs[dir] = true
	}
	if !symlink {
		delete(t.links, name)
		return nil
	}
	if t.dirs[name] {
		return fmt.Errorf("%w: symlink %q replaces a directory", ErrThroughSymlink, name)
	}
	t.links[name] = true
	return nil
}

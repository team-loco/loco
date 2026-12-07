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

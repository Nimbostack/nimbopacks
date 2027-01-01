package source

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// checkTree refuses a tree that could make a reader leave it: an absolute
// symlink, a symlink (or chain of them) that ends outside, or a file that is
// not a regular file, directory or symlink (threat-model SRC-5).
//
// Links are resolved with os.Root rather than by cleaning the path. Two links
// that each look contained can escape together: with d -> ../.. in a/b, the
// target d/../x cleans to a path inside the tree but opens one outside it.
func checkTree(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		switch d.Type() {
		case 0, fs.ModeDir:
			return nil
		case fs.ModeSymlink:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if filepath.IsAbs(target) {
				return fmt.Errorf("symlink %q points at an absolute path (%q)", rel, target)
			}
			// A dangling link inside the tree is harmless and common in test data.
			if _, err := root.Stat(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("symlink %q -> %q does not resolve inside the source tree", rel, target)
			}
			return nil
		default:
			return fmt.Errorf("%q is a special file (%s)", rel, d.Type())
		}
	})
}

// applyOverlay copies the regular files under overlay over dir, replacing what
// is there. Writes go through os.Root, so a symlink in the fetched tree cannot
// redirect them outside it.
func applyOverlay(overlay, dir string) error {
	from, err := os.OpenRoot(overlay)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer to.Close()

	// WalkDir visits entries in lexical order.
	return filepath.WalkDir(overlay, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(overlay, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.Name() == ".git" {
			return fmt.Errorf("%q: the overlay must not contain .git", rel)
		}
		switch d.Type() {
		case fs.ModeDir:
			if err := to.MkdirAll(rel, 0o755); err != nil {
				return fmt.Errorf("%q: %w", rel, err)
			}
			return nil
		case 0:
			return copyFile(from, to, rel)
		default:
			return fmt.Errorf("%q is not a regular file; symlinks and special files are not allowed", rel)
		}
	})
}

func copyFile(from, to *os.Root, rel string) (err error) {
	in, err := from.Open(rel)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if info.Mode()&0o111 != 0 {
		mode = 0o755
	}
	// Remove first, so that a symlink is replaced instead of written through.
	if err := to.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("replacing %q: %w", rel, err)
	}
	out, err := to.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Chmod(mode) // the umask must not decide what ends up in the package
}

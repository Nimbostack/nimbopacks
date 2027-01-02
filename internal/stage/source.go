package stage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

// sourceDigest identifies the files a build reads, so that stages built from
// different source are not combined. It covers each file's path, content and
// executable bit, and each symlink's target.
//
// The digest must be equal on every machine that has the same source, so it
// leaves out what differs between checkouts: .git, empty directories, other
// permission bits, and nimbopacks' own output, which the documented commands
// write into the project directory.
func sourceDigest(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("hashing the source: %w", err)
	}
	defer root.Close()

	h := sha256.New()
	_, err = walkSource(root, dir, func(name string, d fs.DirEntry) error {
		if d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch d.Type() {
		case fs.ModeDir:
			return nil
		case fs.ModeSymlink:
			target, err := root.Readlink(name)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "link %q %q\n", name, target)
			return nil
		case 0:
			return hashFile(h, root, name)
		default:
			// Opening a FIFO or device could block.
			fmt.Fprintf(h, "special %q %s\n", name, d.Type())
			return nil
		}
	})
	if err != nil {
		return "", fmt.Errorf("hashing the source in %s: %w", dir, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// WithoutOutput returns a directory with the source in dir, but without the
// images, SBOMs and stages that earlier builds wrote there, and the names of
// those it left out. Packs copy directories such as output/ into the image, so
// an old image.tar would otherwise end up inside the new one.
//
// A project without such files is returned as it is. Otherwise the result is a
// copy in workDir, which the caller removes.
func WithoutOutput(dir, workDir string) (string, []string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, fmt.Errorf("reading the source: %w", err)
	}
	defer root.Close()

	skipped, err := walkSource(root, dir, func(string, fs.DirEntry) error { return nil })
	if err != nil {
		return "", nil, fmt.Errorf("reading the source in %s: %w", dir, err)
	}
	if len(skipped) == 0 {
		return dir, nil, nil
	}

	tree, err := os.MkdirTemp(workDir, "source-")
	if err != nil {
		return "", nil, fmt.Errorf("copying the source: %w", err)
	}
	if err := copySource(root, dir, tree); err != nil {
		return "", nil, errors.Join(fmt.Errorf("copying the source in %s: %w", dir, err), os.RemoveAll(tree))
	}
	return tree, skipped, nil
}

func copySource(from *os.Root, dir, tree string) error {
	to, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	defer to.Close()
	self, err := to.Stat(".")
	if err != nil {
		return err
	}
	_, err = walkSource(from, dir, func(name string, d fs.DirEntry) error {
		switch d.Type() {
		case fs.ModeDir:
			if name == "." {
				return nil
			}
			// The copy is inside the source when the build cache is.
			if info, err := d.Info(); err != nil {
				return err
			} else if os.SameFile(info, self) {
				return fs.SkipDir
			}
			return to.Mkdir(name, 0o700)
		case fs.ModeSymlink:
			target, err := from.Readlink(name)
			if err != nil {
				return err
			}
			return to.Symlink(target, name)
		case 0:
			return copySourceFile(from, to, name)
		default:
			return nil // melange does not copy FIFOs and devices either
		}
	})
	return err
}

func copySourceFile(from, to *os.Root, name string) (err error) {
	in, err := from.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	// Last, after the file is closed: tools such as make compare times.
	defer func() {
		if err == nil {
			err = to.Chtimes(name, info.ModTime(), info.ModTime())
		}
	}()
	out, err := to.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	// The mode reaches the image, so the umask must not change it.
	return out.Chmod(info.Mode().Perm())
}

// walkSource calls visit for everything in root except what nimbopacks wrote,
// and returns the names of what it left out. dir is the path of root.
func walkSource(root *os.Root, dir string, visit func(name string, d fs.DirEntry) error) ([]string, error) {
	own := map[string]bool{}
	var skipped []string
	// WalkDir visits entries in lexical order, and a directory before its content.
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if own[name] {
			skipped = append(skipped, name)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := visit(name, d); err != nil || !d.IsDir() {
			return err
		}
		outputs, err := ownOutput(root, dir, name)
		for _, o := range outputs {
			own[path.Join(name, o)] = true
		}
		return err
	})
	return skipped, err
}

// hashFile writes one line for a regular file. The content is hashed on its
// own, so no content can imitate the line of another file.
func hashFile(w io.Writer, root *os.Root, name string) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	content := sha256.New()
	if _, err := io.Copy(content, f); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "file %q exec=%t %x\n", name, info.Mode()&0o100 != 0, content.Sum(nil))
	return err
}

// ownOutput lists the entries of the directory name, relative to it, that
// nimbopacks wrote. They are recognized by content and not by the --output and
// --from flags, because those differ between the commands of one staged build.
func ownOutput(root *os.Root, dir, name string) ([]string, error) {
	var outputs []string
	if m, err := read(filepath.Join(dir, filepath.FromSlash(name))); err == nil {
		outputs = append(outputs, metadataFile, m.KeyFile, path.Join(packagesDir, m.Arch))
	}
	if _, err := root.Lstat(path.Join(name, "image.tar")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return outputs, nil
		}
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), name)
	if err != nil {
		return nil, err
	}
	sboms := false
	for _, e := range entries {
		if ok, _ := path.Match("sbom-*.spdx.json", e.Name()); ok {
			outputs = append(outputs, e.Name())
			sboms = true
		}
	}
	if sboms {
		outputs = append(outputs, "image.tar")
	}
	return outputs, nil
}

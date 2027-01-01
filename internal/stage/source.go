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
	skip := map[string]bool{}
	// WalkDir visits entries in lexical order, and a directory before its content.
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if skip[name] || d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch d.Type() {
		case fs.ModeDir:
			outputs, err := ownOutput(root, dir, name)
			for _, o := range outputs {
				skip[path.Join(name, o)] = true
			}
			return err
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

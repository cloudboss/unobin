// Package fs holds filesystem helpers shared across packages.
package fs

import (
	"errors"
	"os"
	"path/filepath"
)

// WriteFileAtomic writes content to path via a unique sibling temp
// file: write, fsync, rename into place, fsync the parent directory so
// the rename survives a crash. The parent directory must already exist.
func WriteFileAtomic(path string, content []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	if base == "" || base == "." || base == ".." {
		return errors.New("WriteFileAtomic: invalid path")
	}

	f, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	parent, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer func() { _ = parent.Close() }()
	_ = parent.Sync()
	return nil
}

// SPDX-License-Identifier: GPL-3.0-only

// Package fsutil holds small filesystem helpers shared by the control plane.
package fsutil

import (
	"os"
	"path/filepath"
)

// WriteFileAtomic replaces path with content so that readers see either the
// old file or the complete new one, never a partial write.
//
// The data goes to a uniquely named temporary file in the same directory
// (so concurrent writers never share a temp file), is flushed to disk, given
// perm, and renamed over path. The directory is then synced so the rename
// survives a crash. Missing parent directories are created with dirPerm.
func WriteFileAtomic(path string, content []byte, perm, dirPerm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err = f.Chmod(perm); err != nil {
		return err
	}
	if _, err = f.Write(content); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

// syncDir flushes directory metadata (the rename) to disk. Best effort:
// some platforms, Windows among them, cannot fsync a directory handle.
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

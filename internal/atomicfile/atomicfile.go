// Package atomicfile writes files via a temp file and rename, so a failed
// write never leaves a truncated target behind.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// DirPerm is the permission for directories created by skl.
const DirPerm = 0o755

// FilePerm is the fallback permission for files created by skl when the
// source mode carries no permission bits.
const FilePerm = 0o644

// Write writes content to path via a temp file in the same directory, then
// renames it into place. A failed write leaves the previous file intact.
func Write(path string, content []byte) error {
	err := os.MkdirAll(filepath.Dir(path), DirPerm)
	if err != nil {
		return fmt.Errorf("create directory: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}

	tmpName := tmp.Name()

	defer os.Remove(tmpName) // no-op after a successful rename

	_, err = tmp.Write(content)
	if err != nil {
		_ = tmp.Close()

		return fmt.Errorf("write temp file: %w", err)
	}

	err = tmp.Sync()
	if err != nil {
		_ = tmp.Close()

		return fmt.Errorf("sync temp file: %w", err)
	}

	err = tmp.Close()
	if err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	err = os.Rename(tmpName, path)
	if err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}

	syncDir(filepath.Dir(path))

	return nil
}

// syncDir flushes the directory entry of a rename; failures are ignored as
// best-effort durability on filesystems that support it.
func syncDir(dir string) {
	handle, err := os.Open(dir)
	if err != nil {
		return
	}

	_ = handle.Sync()

	_ = handle.Close()
}

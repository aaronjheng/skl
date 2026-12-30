// Package install places skills on disk: a canonical copy under
// .agents/skills plus a Claude Code link under .claude/skills.
package install

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aaronjheng/skl/internal/atomicfile"
)

// CopySkill copies a skill directory into place, replacing any previous
// copy. Symlinks to files are copied as content; symlinks to directories
// are followed when they resolve inside src; broken links are skipped.
func CopySkill(src, dst string) (int, error) {
	srcReal, err := filepath.EvalSymlinks(src)
	if err != nil {
		return 0, fmt.Errorf("resolve %s: %w", src, err)
	}

	srcReal = filepath.Clean(srcReal)

	removeErr := os.RemoveAll(dst)
	if removeErr != nil {
		return 0, fmt.Errorf("remove %s: %w", dst, removeErr)
	}

	mkdirErr := os.MkdirAll(dst, atomicfile.DirPerm)
	if mkdirErr != nil {
		return 0, fmt.Errorf("create %s: %w", dst, mkdirErr)
	}

	copier := &dirCopier{src: src, srcReal: srcReal, dst: dst}

	walkErr := copier.walk(srcReal, dst)
	if walkErr != nil {
		return 0, walkErr
	}

	return copier.files, nil
}

// skipCopyDir mirrors skill.Discover exclusions: dev artifacts never ship.
func skipCopyDir(name string) bool {
	switch name {
	case ".git", "node_modules", "__pycache__", "__pypackages__":
		return true
	default:
		return false
	}
}

func skipCopyFile(name string) bool {
	return name == "metadata.json"
}

type dirCopier struct {
	src string

	srcReal string

	dst string

	files int
}

func (c *dirCopier) walk(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return fmt.Errorf("read %s: %w", srcDir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			err := c.copyDirEntry(srcDir, dstDir, name)
			if err != nil {
				return err
			}

			continue
		}

		err = c.copyFileEntry(srcDir, dstDir, name)
		if err != nil {
			return err
		}
	}

	return nil
}

func (c *dirCopier) copyDirEntry(srcDir, dstDir, name string) error {
	if skipCopyDir(name) {
		return nil
	}

	dstChild := filepath.Join(dstDir, name)

	mkdirErr := os.MkdirAll(dstChild, atomicfile.DirPerm)
	if mkdirErr != nil {
		return fmt.Errorf("create directory: %w", mkdirErr)
	}

	srcChild := filepath.Join(srcDir, name)

	info, statErr := os.Lstat(srcChild)
	if statErr != nil {
		return nil //nolint:nilerr // unreadable entries are skipped
	}

	if info.Mode()&fs.ModeSymlink != 0 {
		return c.copyLinkedDir(srcChild, dstChild)
	}

	return c.walk(srcChild, dstChild)
}

func (c *dirCopier) copyLinkedDir(srcPath, dstPath string) error {
	resolved, evalErr := filepath.EvalSymlinks(srcPath)
	if evalErr != nil {
		return nil //nolint:nilerr // broken symlink
	}

	resolved = filepath.Clean(resolved)

	if !c.insideSrc(resolved) || containsGitComponent(resolved) {
		return nil
	}

	mkdirErr := os.MkdirAll(dstPath, atomicfile.DirPerm)
	if mkdirErr != nil {
		return fmt.Errorf("create directory: %w", mkdirErr)
	}

	return c.walk(resolved, dstPath)
}

func (c *dirCopier) copyFileEntry(srcDir, dstDir, name string) error {
	if skipCopyFile(name) {
		return nil
	}

	srcPath := filepath.Join(srcDir, name)

	info, statErr := os.Lstat(srcPath)
	if statErr != nil {
		return nil //nolint:nilerr // unreadable entries are skipped
	}

	if info.Mode()&fs.ModeSymlink != 0 {
		return c.copyLinkedFile(srcPath, filepath.Join(dstDir, name))
	}

	return copyFile(srcPath, filepath.Join(dstDir, name), info.Mode().Perm())
}

func (c *dirCopier) copyLinkedFile(srcPath, dstPath string) error {
	resolved, evalErr := filepath.EvalSymlinks(srcPath)
	if evalErr != nil {
		return nil //nolint:nilerr // broken symlink
	}

	resolved = filepath.Clean(resolved)

	if !c.insideSrc(resolved) || containsGitComponent(resolved) {
		return nil
	}

	resolvedInfo, statErr := os.Stat(resolved)
	if statErr != nil {
		return nil //nolint:nilerr
	}

	if resolvedInfo.IsDir() {
		return nil
	}

	return copyFile(resolved, dstPath, resolvedInfo.Mode().Perm())
}

func containsGitComponent(path string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(path), "/"), ".git")
}

func (c *dirCopier) insideSrc(abs string) bool {
	return abs == c.srcReal || strings.HasPrefix(abs, c.srcReal+string(filepath.Separator))
}

func copyFile(src, dst string, mode fs.FileMode) error {
	srcFile, openErr := os.Open(src)
	if openErr != nil {
		return fmt.Errorf("open %s: %w", src, openErr)
	}

	defer func() { _ = srcFile.Close() }()

	if mode == 0 {
		mode = atomicfile.FilePerm
	}

	dstFile, createErr := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if createErr != nil {
		return fmt.Errorf("create %s: %w", dst, createErr)
	}

	defer func() { _ = dstFile.Close() }()

	_, copyErr := io.Copy(dstFile, srcFile)
	if copyErr != nil {
		return fmt.Errorf("copy %s: %w", src, copyErr)
	}

	syncErr := dstFile.Sync()
	if syncErr != nil {
		return fmt.Errorf("sync %s: %w", dst, syncErr)
	}

	return nil
}

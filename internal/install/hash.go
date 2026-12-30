package install

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ContentHash computes a SHA-256 over every file in a skill folder using the
// same algorithm as vercel-labs/skills `skills-lock.json` computedHash, so
// hashes stay comparable across both tools:
//
//  1. Collect files, skipping metadata.json (any type), .git, __pycache__ and
//     __pypackages__ directories; follow symlinks; skip broken ones, cycles,
//     links into .git, and links outside the skill folder.
//  2. Normalize paths relative to the folder with '/' separators.
//  3. Replace CRLF with LF in text files (no NUL byte); leave binary files.
//  4. Sort files by raw UTF-8 path bytes.
//  5. Feed path, NUL, decimal byte length, NUL, content into one SHA-256.
func ContentHash(dir string) (string, error) {
	rootReal, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", dir, err)
	}

	rootReal = filepath.Clean(rootReal)

	collector := &hashCollector{rootReal: rootReal}
	collector.walk(dir, rootReal, "", map[string]bool{})
	files := collector.files
	sort.Slice(files, func(i, j int) bool {
		return strings.Compare(files[i].rel, files[j].rel) < 0
	})

	digest := sha256.New()
	for _, file := range files {
		digest.Write([]byte(file.rel))
		digest.Write([]byte{0})
		digest.Write([]byte(strconv.Itoa(len(file.content))))
		digest.Write([]byte{0})
		digest.Write(file.content)
	}

	return hex.EncodeToString(digest.Sum(nil)), nil
}

const hashExcludedFile = "metadata.json"

func hashExcludedDir(name string) bool {
	switch name {
	case ".git", "__pycache__", "__pypackages__":
		return true
	default:
		return false
	}
}

func hashExcluded(name string, isDirectory bool) bool {
	return name == hashExcludedFile || (isDirectory && hashExcludedDir(name))
}

type hashFile struct {
	rel     string
	content []byte
}

type hashCollector struct {
	rootReal string
	files    []hashFile
}

// symlinkTarget holds a resolved symlink target and its file info.
type symlinkTarget struct {
	path string
	info fs.FileInfo
}

var errNotAllowedTarget = errors.New("symlink target outside the skill root or inside .git")

// followSymlink resolves a symlink and validates that its target stays inside
// the skill root and outside any .git directory, matching vercel's
// isAllowedLinkTarget.
func (c *hashCollector) followSymlink(child string) (symlinkTarget, error) {
	targetReal, err := filepath.EvalSymlinks(child)
	if err != nil {
		return symlinkTarget{}, fmt.Errorf("resolve symlink %s: %w", child, err)
	}

	targetReal = filepath.Clean(targetReal)
	if !c.allowedTarget(targetReal) {
		return symlinkTarget{}, errNotAllowedTarget
	}

	target, err := os.Stat(targetReal)
	if err != nil {
		return symlinkTarget{}, fmt.Errorf("stat %s: %w", child, err)
	}

	return symlinkTarget{path: targetReal, info: target}, nil
}

// allowedTarget reports whether a symlink target stays inside the root and
// outside any .git directory, matching vercel's isAllowedLinkTarget.
func (c *hashCollector) allowedTarget(targetReal string) bool {
	if targetReal != c.rootReal && !strings.HasPrefix(targetReal, c.rootReal+string(filepath.Separator)) {
		return false
	}

	relToRoot, err := filepath.Rel(c.rootReal, targetReal)
	if err != nil {
		return false
	}

	for part := range strings.SplitSeq(filepath.ToSlash(relToRoot), "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}

	return true
}

// walk mirrors vercel-labs/skills collectFiles: ancestors holds the realpath
// set of directories on the current branch, so diamonds are hashed per path
// while cycles terminate.
func (c *hashCollector) walk(dir, realDir, rel string, ancestors map[string]bool) {
	if ancestors[realDir] {
		return
	}

	branch := make(map[string]bool, len(ancestors)+1)
	for k := range ancestors {
		branch[k] = true
	}

	branch[realDir] = true

	entries, err := os.ReadDir(dir)
	if err != nil {
		return // unreadable directories contribute nothing
	}

	for _, entry := range entries {
		c.processEntry(dir, realDir, rel, entry, branch)
	}
}

// processEntry handles a single directory entry, mirroring one iteration of
// vercel-labs/skills collectFiles: recurse into directories, add regular
// files, and skip everything else.
func (c *hashCollector) processEntry(dir, realDir, rel string, entry fs.DirEntry, branch map[string]bool) {
	name := entry.Name()
	child := filepath.Join(dir, name)

	info, err := os.Lstat(child)
	if err != nil {
		return
	}

	isDir := info.IsDir()

	var childReal string

	if info.Mode()&fs.ModeSymlink != 0 {
		resolved, ok := c.resolveSymlink(child, name)
		if !ok {
			return
		}

		childReal = resolved.path
		isDir = resolved.info.IsDir()
	} else if !isDir && !info.Mode().IsRegular() {
		return // sockets, fifos, devices
	}

	if hashExcluded(name, isDir) {
		return
	}

	childRel := rel + name

	if isDir {
		if childReal == "" {
			childReal = filepath.Join(realDir, name)
		}

		c.walk(child, childReal, childRel+"/", branch)

		return
	}

	c.addFile(child, childRel)
}

// resolveSymlink resolves a symlink and applies the same skip rules as a
// directory traversal: broken links, links outside the root, links into
// .git, and links to excluded directories are dropped.
func (c *hashCollector) resolveSymlink(child, name string) (symlinkTarget, bool) {
	resolved, err := c.followSymlink(child)
	if err != nil {
		return symlinkTarget{}, false
	}

	if resolved.info.IsDir() && hashExcluded(name, true) {
		return symlinkTarget{}, false
	}

	return resolved, true
}

func (c *hashCollector) addFile(path, rel string) {
	content, err := os.ReadFile(path)
	if err != nil {
		return
	}

	if !bytes.ContainsRune(content, 0) {
		content = bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	}

	c.files = append(c.files, hashFile{rel: rel, content: content})
}

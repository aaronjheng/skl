package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aaronjheng/skl/internal/atomicfile"
	"github.com/aaronjheng/skl/internal/layout"
)

var errNotSymlink = errors.New("path exists and is not a symlink")

// SkillDir returns the canonical directory of an installed skill.
func SkillDir(layout layout.Layout, name string) string {
	return filepath.Join(layout.CanonicalDir, name)
}

// LinkPath returns the link path of an installed skill.
func LinkPath(layout layout.Layout, name string) string {
	return filepath.Join(layout.AgentDir, name)
}

// IsInstalled reports whether the canonical copy of a skill exists.
func IsInstalled(layout layout.Layout, name string) bool {
	info, err := os.Stat(SkillDir(layout, name))

	return err == nil && info.IsDir()
}

// LinkOK reports whether the agent link exists, is a symlink, and points at
// the canonical copy of the skill.
func LinkOK(layout layout.Layout, name string) bool {
	want, err := relativeTarget(layout, SkillDir(layout, name))
	if err != nil {
		return false
	}

	target, err := os.Readlink(LinkPath(layout, name))

	return err == nil && target == want
}

// EnsureLink points <agentDir>/<name> at the canonical copy, creating or
// replacing the entry as needed. It reports whether a previous entry was
// replaced.
func EnsureLink(layout layout.Layout, name string) (bool, error) {
	canonical := SkillDir(layout, name)
	link := LinkPath(layout, name)

	merr := os.MkdirAll(layout.AgentDir, atomicfile.DirPerm)
	if merr != nil {
		return false, fmt.Errorf("create %s: %w", layout.AgentDir, merr)
	}

	target, err := relativeTarget(layout, canonical)
	if err != nil {
		return false, err
	}

	replaced := false

	existing, lerr := os.Lstat(link)
	if lerr == nil {
		replaced = true

		if existing.Mode()&os.ModeSymlink == 0 {
			// Never delete a real directory or file that skl did not
			// create; it may not be ours to remove.
			return false, fmt.Errorf("%w: %s", errNotSymlink, link)
		}

		current, rerr := os.Readlink(link)
		if rerr == nil && current == target {
			return false, nil // already correct
		}

		rmerr := os.Remove(link)
		if rmerr != nil {
			return false, fmt.Errorf("replace %s: %w", link, rmerr)
		}
	}

	serr := os.Symlink(target, link)
	if serr != nil {
		return false, fmt.Errorf("link %s: %w", link, serr)
	}

	return replaced, nil
}

// relativeTarget computes the link target relative to the directory that
// contains the link (the agent skills dir itself).
func relativeTarget(layout layout.Layout, canonical string) (string, error) {
	agentReal, err := filepath.Abs(layout.AgentDir)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", layout.AgentDir, err)
	}

	canonicalReal, err := filepath.Abs(canonical)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", canonical, err)
	}

	rel, rerr := filepath.Rel(agentReal, canonicalReal)
	if rerr != nil {
		return canonicalReal, nil //nolint:nilerr // fall back to the absolute path when Rel fails
	}

	return rel, nil
}

// RemoveSkill deletes the canonical copy and the link of a skill. It fails
// rather than delete a real directory or file sitting at the link path; it
// may not belong to skl. It reports whether anything was removed.
func RemoveSkill(layout layout.Layout, name string) (bool, error) {
	removed := false

	_, serr := os.Lstat(SkillDir(layout, name))
	if serr == nil {
		rmerr := os.RemoveAll(SkillDir(layout, name))
		if rmerr != nil {
			return false, fmt.Errorf("remove %s: %w", SkillDir(layout, name), rmerr)
		}

		removed = true
	}

	_, lerr := os.Lstat(LinkPath(layout, name))
	if lerr == nil {
		info, serr := os.Lstat(LinkPath(layout, name))
		if serr == nil && info.Mode()&os.ModeSymlink == 0 {
			return removed, fmt.Errorf("%w: %s", errNotSymlink, LinkPath(layout, name))
		}

		rerr := os.Remove(LinkPath(layout, name))
		if rerr != nil {
			return false, fmt.Errorf("remove %s: %w", LinkPath(layout, name), rerr)
		}

		removed = true
	}

	return removed, nil
}

package engine

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/aaronjheng/skl/internal/install"
	"github.com/aaronjheng/skl/internal/layout"
	"github.com/aaronjheng/skl/internal/lockfile"
	"github.com/aaronjheng/skl/internal/manifest"
	"github.com/aaronjheng/skl/internal/skill"
	"github.com/aaronjheng/skl/internal/source"
	"github.com/aaronjheng/skl/internal/ui"
)

var errEmptyFolder = errors.New("sanitizes to an empty folder name")

// Place copies a selected skill into the canonical directory, links it, and records the lock entry.
func Place(
	dirs layout.Layout,
	lock *lockfile.Lock,
	name string,
	entry *manifest.SkillEntry,
	parsed source.Parsed,
	fetchDir, commit string,
	selected *skill.Skill,
) (bool, bool, bool, error) {
	key := fetchKey{srcType: parsed.Type, url: parsed.URL, ref: parsed.Ref, subpath: entry.Subpath}
	folder := manifest.SanitizeName(name)

	if folder == "" {
		return false, false, false, fmt.Errorf("skill %q %w", name, errEmptyFolder)
	}

	rel, err := locateSkill(fetchDir, selected)
	if err != nil {
		return false, false, false, err
	}

	if folder != name {
		ui.Warnf("skill %q installs as folder %q", name, folder)
	}

	changed, existed, replacedLink, err := materialize(
		dirs, lock, name, folder, entry, parsed, key, rel, commit, selected)
	if err != nil {
		return false, false, false, err
	}

	return changed, existed, replacedLink, nil
}

func locateSkill(fetchDir string, selected *skill.Skill) (string, error) {
	rel, err := filepath.Rel(fetchDir, selected.Dir)
	if err != nil {
		return "", fmt.Errorf("locate %q: %w", selected.Name, err)
	}

	return filepath.ToSlash(rel), nil
}

func materialize(
	dirs layout.Layout,
	lock *lockfile.Lock,
	name, folder string,
	entry *manifest.SkillEntry,
	parsed source.Parsed,
	key fetchKey,
	rel, commit string,
	selected *skill.Skill,
) (bool, bool, bool, error) {
	_, err := install.CopySkill(selected.Dir, install.SkillDir(dirs, folder))
	if err != nil {
		return false, false, false, fmt.Errorf("install %s: %w", name, err)
	}

	replacedLink, err := install.EnsureLink(dirs, folder)
	if err != nil {
		return false, false, false, fmt.Errorf("link %s: %w", name, err)
	}

	hash, err := install.ContentHash(install.SkillDir(dirs, folder))
	if err != nil {
		return false, false, false, fmt.Errorf("hash %s: %w", name, err)
	}

	lockEntry := &lockfile.Entry{
		Source:    entry.Source,
		Ref:       entry.Ref,
		Skill:     entry.Skill,
		Subpath:   entry.Subpath,
		SkillPath: rel,
		Hash:      hash,
	}

	switch key.srcType {
	case source.TypeGit, source.TypeGitHub, source.TypeGitLab:
		lockEntry.URL = parsed.URL
		lockEntry.Commit = commit
	case source.TypeLocal:
		lockEntry.LocalPath = entry.Source
	case source.TypeDownload:
		lockEntry.URL = parsed.URL
	}

	previous, existed := lock.Entry(name)
	changed := !existed || previous.Hash != hash || previous.Commit != lockEntry.Commit

	lock.Set(name, lockEntry)

	return changed, existed, replacedLink, nil
}

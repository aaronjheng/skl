// Package engine orchestrates skill resolution and installation: it brings
// manifest entries onto disk and keeps the lock file in sync.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aaronjheng/skl/internal/install"
	"github.com/aaronjheng/skl/internal/layout"
	"github.com/aaronjheng/skl/internal/lockfile"
	"github.com/aaronjheng/skl/internal/manifest"
	"github.com/aaronjheng/skl/internal/skill"
	"github.com/aaronjheng/skl/internal/source"
	"github.com/aaronjheng/skl/internal/ui"
)

const shortCommitLen = 10

var (
	errNotInManifest = errors.New("not in the manifest")
	errFrozenLock    = errors.New("missing from or changed in the lock file (frozen lockfile)")
	errPatternMulti  = errors.New("matches multiple skills")
	errSkillNotFound = errors.New("no skill found")
)

// Fetched is the result of materializing a source: a temporary directory with
// the discovered skills, plus a cleanup function.
type Fetched struct {
	Parsed  source.Parsed
	Dir     string
	Commit  string
	Skills  []*skill.Skill
	Cleanup func()
}

// Load resolves the global layout and reads the manifest and lock.
func Load() (layout.Layout, *manifest.Manifest, *lockfile.Lock, error) {
	dirs, err := layout.Resolve()
	if err != nil {
		return layout.Layout{}, nil, nil, fmt.Errorf("resolve dirs: %w", err)
	}

	man, err := manifest.Load(dirs.ManifestFile)
	if err != nil {
		return layout.Layout{}, nil, nil, fmt.Errorf("load manifest: %w", err)
	}

	lock, err := lockfile.Load(dirs.LockFile)
	if err != nil {
		return layout.Layout{}, nil, nil, fmt.Errorf("load lock: %w", err)
	}

	return dirs, man, lock, nil
}

// Options controls an install run.
type Options struct {
	// Frozen fails instead of resolving entries missing from the lock.
	Frozen bool
	// UpdateRefs re-resolves git sources even when the lock is current.
	UpdateRefs bool
	// DryRun reports what would happen without touching disk.
	DryRun bool
	// Prune removes lock entries (and their installs) absent from the
	// manifest.
	Prune bool
}

// Summary reports what an install run did.
type Summary struct {
	Added     int
	Updated   int
	Repaired  int
	Unchanged int
	Pruned    []string
}

// task is one manifest entry to install.
type task struct {
	name     string // manifest key
	folder   string // sanitized folder name
	entry    *manifest.SkillEntry
	locked   *lockfile.Entry
	resolved bool // re-resolve the source instead of using the pinned commit
	done     bool // installed copy already satisfies the lock
}

// fetchKey groups tasks that can share one fetch.
type fetchKey struct {
	srcType source.Type
	url     string
	ref     string
	subpath string
}

func compareFetchKey(left, right fetchKey) int {
	cmp := strings.Compare(left.url, right.url)
	if cmp != 0 {
		return cmp
	}

	cmp = strings.Compare(left.ref, right.ref)
	if cmp != 0 {
		return cmp
	}

	return strings.Compare(left.subpath, right.subpath)
}

// Install brings every requested manifest entry onto disk and updates the
// lock. When names is empty all manifest entries are processed.
func Install(
	ctx context.Context,
	dirs layout.Layout,
	man *manifest.Manifest,
	lock *lockfile.Lock,
	opts Options,
	names []string,
) (Summary, error) {
	var summary Summary

	tasks, err := buildTasks(dirs, man, lock, opts, names)
	if err != nil {
		return summary, err
	}

	groups := groupTasks(tasks)

	keys := make([]fetchKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}

	slices.SortFunc(keys, compareFetchKey)

	for _, key := range keys {
		err := runGroup(ctx, dirs, lock, opts, key, groups[key], &summary)
		if err != nil {
			return summary, err
		}
	}

	err = pruneRemoved(dirs, lock, opts, tasks, &summary)
	if err != nil {
		return summary, err
	}

	return summary, nil
}

// pruneRemoved drops lock entries absent from the manifest along with their
// installed copies.
func pruneRemoved(
	dirs layout.Layout,
	lock *lockfile.Lock,
	opts Options,
	tasks []task,
	summary *Summary,
) error {
	if !opts.Prune {
		return nil
	}

	keep := make(map[string]struct{}, len(tasks))
	for _, item := range tasks {
		keep[item.name] = struct{}{}
	}

	summary.Pruned = lock.Prune(keep)

	for _, name := range summary.Pruned {
		if opts.DryRun {
			continue
		}

		_, err := install.RemoveSkill(dirs, manifest.SanitizeName(name))
		if err != nil {
			return fmt.Errorf("prune %s: %w", name, err)
		}
	}

	return nil
}

func buildTasks(
	dirs layout.Layout,
	man *manifest.Manifest,
	lock *lockfile.Lock,
	opts Options,
	names []string,
) ([]task, error) {
	for _, name := range names {
		if _, ok := man.Skills[name]; !ok {
			return nil, fmt.Errorf("%q %w", name, errNotInManifest)
		}
	}

	taskNames := man.Names()
	if len(names) > 0 {
		taskNames = slices.Clone(names)
		slices.Sort(taskNames)
	}

	tasks := make([]task, 0, len(taskNames))
	for _, name := range taskNames {
		entry := man.Skills[name]
		locked, hasLock := lock.Entry(name)
		resolved := !hasLock || specChanged(locked, entry)

		if resolved && opts.Frozen {
			return nil, fmt.Errorf("skill %q %w", name, errFrozenLock)
		}

		item := task{
			name:     name,
			folder:   manifest.SanitizeName(name),
			entry:    entry,
			locked:   locked,
			resolved: resolved || opts.UpdateRefs,
		}
		item.done = taskDone(dirs, item)
		tasks = append(tasks, item)
	}

	return tasks, nil
}

// specChanged reports whether a lock entry no longer matches the manifest.
func specChanged(locked *lockfile.Entry, entry *manifest.SkillEntry) bool {
	if locked == nil {
		return true
	}

	match := locked.Source == entry.Source &&
		locked.Ref == entry.Ref &&
		locked.Skill == entry.Skill &&
		locked.Subpath == entry.Subpath

	return !match
}

func groupTasks(tasks []task) map[fetchKey][]task {
	groups := make(map[fetchKey][]task, len(tasks))
	for _, item := range tasks {
		key, err := item.fetchKey()
		if err != nil {
			ui.Warnf("%v", err)

			continue
		}

		groups[key] = append(groups[key], item)
	}

	return groups
}

func (t task) fetchKey() (fetchKey, error) {
	parsed, err := source.Parse(t.entry.Source)
	if err != nil {
		return fetchKey{}, fmt.Errorf("skill %q source: %w", t.name, err)
	}

	key := fetchKey{
		srcType: parsed.Type,
		url:     parsed.URL,
		subpath: t.entry.Subpath,
	}
	switch {
	case t.resolved:
		key.ref = parsed.Ref
	case isGitType(parsed.Type):
		// Pin to the locked commit; fall back to the manifest ref when the
		// lock predates commit pinning.
		key.ref = t.locked.Commit
		if key.ref == "" {
			key.ref = t.locked.Ref
		}
	default:
		key.ref = parsed.Ref
	}

	return key, nil
}

func isGitType(srcType source.Type) bool {
	return srcType == source.TypeGit || srcType == source.TypeGitHub || srcType == source.TypeGitLab
}

// Fetch materializes a manifest source and discovers its skills. It backs
// both `skl add` and the install loop.
func Fetch(ctx context.Context, src string) (Fetched, error) {
	var fetched Fetched

	parsed, err := source.Parse(src)
	if err != nil {
		return fetched, fmt.Errorf("parse %s: %w", src, err)
	}

	fetched.Parsed = parsed

	dir, cleanup, err := source.Prepare(ctx, parsed)
	if err != nil {
		return fetched, fmt.Errorf("fetch %s: %w", src, err)
	}

	fetched.Dir = dir
	fetched.Cleanup = cleanup

	if isGitType(parsed.Type) {
		commit, err := source.ResolveCommit(ctx, dir)
		if err != nil {
			cleanup()

			return fetched, fmt.Errorf("resolve %s: %w", src, err)
		}

		fetched.Commit = commit
	}

	skills, err := skill.Discover(dir, parsed.Subpath)
	if err != nil {
		cleanup()

		return fetched, fmt.Errorf("discover skills in %s: %w", src, err)
	}

	fetched.Skills = skills

	return fetched, nil
}

func runGroup(
	ctx context.Context,
	dirs layout.Layout,
	lock *lockfile.Lock,
	opts Options,
	key fetchKey,
	tasks []task,
	summary *Summary,
) error {
	pending := countUnchanged(tasks, summary)
	if len(pending) == 0 {
		return nil
	}

	if opts.DryRun {
		for _, item := range pending {
			ui.Printf("would install %s from %s", ui.Cyan(item.name), item.entry.Source)
		}

		summary.Added += len(pending)

		return nil
	}

	parsed := source.Parsed{Type: key.srcType, URL: key.url, Ref: key.ref, Subpath: key.subpath}

	dir, cleanup, err := source.Prepare(ctx, parsed)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", key.url, err)
	}
	defer cleanup()

	commit, skills, err := resolveGroup(ctx, key, dir)
	if err != nil {
		return err
	}

	err = placePending(dirs, lock, key, parsed, dir, commit, skills, pending, summary)
	if err != nil {
		return err
	}

	return nil
}

// countUnchanged returns the tasks whose installed copies still satisfy the
// lock, bumping the unchanged counter for the rest.
func countUnchanged(tasks []task, summary *Summary) []task {
	pending := make([]task, 0, len(tasks))
	for _, item := range tasks {
		if item.done {
			summary.Unchanged++

			continue
		}

		pending = append(pending, item)
	}

	return pending
}

// resolveGroup resolves the commit for a fetched group and discovers its
// skills.
func resolveGroup(ctx context.Context, key fetchKey, dir string) (string, []*skill.Skill, error) {
	commit := ""

	if isGitType(key.srcType) {
		resolved, err := source.ResolveCommit(ctx, dir)
		if err != nil {
			return "", nil, fmt.Errorf("resolve %s: %w", key.url, err)
		}

		commit = resolved
	}

	skills, err := skill.Discover(dir, key.subpath)
	if err != nil {
		return commit, nil, fmt.Errorf("discover skills in %s: %w", key.url, err)
	}

	return commit, skills, nil
}

func placePending(
	dirs layout.Layout,
	lock *lockfile.Lock,
	key fetchKey,
	parsed source.Parsed,
	dir, commit string,
	skills []*skill.Skill,
	pending []task,
	summary *Summary,
) error {
	for _, item := range pending {
		selected, err := Select(skills, item.entry.Skill, item.name)
		if err != nil {
			return fmt.Errorf("skill %q in %s: %w", item.name, key.url, err)
		}

		changed, existed, replacedLink, err := Place(
			dirs, lock, item.name, item.entry, parsed, dir, commit, selected)
		if err != nil {
			return err
		}

		recordInstall(summary, item, key, commit, changed, existed, replacedLink, dirs)
	}

	return nil
}

func recordInstall(
	summary *Summary,
	item task,
	key fetchKey,
	commit string,
	changed, existed, replacedLink bool,
	dirs layout.Layout,
) {
	switch {
	case !existed:
		summary.Added++

		ui.Successf("added %s (%s)", ui.Cyan(item.name), Label(key, commit))
	case changed:
		summary.Updated++

		ui.Successf("updated %s (%s)", ui.Cyan(item.name), Label(key, commit))
	case !item.done:
		// The refetch produced identical content; the installed copy was
		// repaired back to the locked state.
		summary.Repaired++

		ui.Successf("repaired %s (%s)", ui.Cyan(item.name), Label(key, commit))
	default:
		summary.Unchanged++
	}

	if replacedLink {
		ui.Warnf("replaced existing %s", install.LinkPath(dirs, item.folder))
	}
}

// taskDone reports whether an installed copy already satisfies the lock.
func taskDone(dirs layout.Layout, item task) bool {
	if item.resolved || item.locked == nil || item.locked.Hash == "" {
		return false
	}

	if !install.IsInstalled(dirs, item.folder) {
		return false
	}

	hash, err := install.ContentHash(install.SkillDir(dirs, item.folder))
	if err != nil || hash != item.locked.Hash {
		return false
	}

	_, err = os.Lstat(install.LinkPath(dirs, item.folder))

	return err == nil
}

// Place copies a selected skill into the canonical directory, links it for
// Claude Code, and records the lock entry.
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

// Label renders a fetch key for humans.
func Label(key fetchKey, commit string) string {
	label := key.url
	if key.ref != "" && key.ref != commit {
		label += "#" + key.ref
	}

	if commit != "" {
		label += " @ " + ShortCommit(commit)
	}

	return label
}

// ShortCommit renders a commit for display.
func ShortCommit(commit string) string {
	if len(commit) > shortCommitLen {
		return commit[:shortCommitLen]
	}

	return commit
}

// Select picks the skill an entry refers to: an explicit filter (with glob
// support) or an exact name match.
func Select(skills []*skill.Skill, filter, fallback string) (*skill.Skill, error) {
	wanted := filter
	if wanted == "" {
		wanted = fallback
	}

	matches := matchSkills(skills, wanted)
	switch {
	case len(matches) == 1:
		return matches[0], nil
	case len(matches) > 1:
		return nil, fmt.Errorf("%q %w: %s", wanted, errPatternMulti, strings.Join(Names(matches), ", "))
	default:
		return nil, fmt.Errorf("%w: %q (found: %s)", errSkillNotFound, wanted, orNone(Names(skills)))
	}
}

func matchSkills(skills []*skill.Skill, wanted string) []*skill.Skill {
	var matches []*skill.Skill

	isGlob := strings.ContainsAny(wanted, "*?[")

	for _, cand := range skills {
		if isGlob {
			matched, err := path.Match(wanted, cand.Name)

			if err == nil && matched {
				matches = append(matches, cand)
			}

			continue
		}

		if cand.Name == wanted {
			return []*skill.Skill{cand}
		}
	}

	return matches
}

// Names returns sorted skill names.
func Names(skills []*skill.Skill) []string {
	names := make([]string, 0, len(skills))
	for _, cand := range skills {
		names = append(names, cand.Name)
	}

	slices.Sort(names)

	return names
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}

	return strings.Join(names, ", ")
}

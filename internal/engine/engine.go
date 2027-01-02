// Package engine orchestrates skill resolution and installation: it brings
// manifest entries onto disk and keeps the lock file in sync.
package engine

import (
	"context"
	"errors"
	"fmt"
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
)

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

	groups, err := groupTasks(tasks)
	if err != nil {
		return summary, err
	}

	keys := make([]fetchKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}

	slices.SortFunc(keys, compareFetchKey)

	// Decide which groups need fetching without side effects, preserving the
	// sorted group order in the results.
	works := pendingWork(keys, groups, &summary, opts)

	results := fetchGroups(ctx, workKeys(works))

	runErr := placeFetched(dirs, lock, works, results, &summary)
	if runErr != nil {
		return summary, runErr
	}

	err = pruneRemoved(dirs, man, lock, opts, &summary)
	if err != nil {
		return summary, err
	}

	return summary, nil
}

// groupWork is one fetch group together with the tasks still pending in it.
type groupWork struct {
	key     fetchKey
	pending []task
}

// pendingWork selects the groups that still need fetching, preserving the
// sorted group order in the results.
func pendingWork(keys []fetchKey, groups map[fetchKey][]task, summary *Summary, opts Options) []groupWork {
	works := make([]groupWork, 0, len(keys))

	for _, key := range keys {
		pending := pendingTasks(groups[key], summary, opts)
		if len(pending) == 0 {
			continue
		}

		works = append(works, groupWork{key: key, pending: pending})
	}

	return works
}

func workKeys(works []groupWork) []fetchKey {
	keys := make([]fetchKey, 0, len(works))
	for _, work := range works {
		keys = append(keys, work.key)
	}

	return keys
}

// placeFetched places the pending tasks of every group in order, keeping
// output deterministic. On a group failure the remaining groups are
// discarded without placing anything.
func placeFetched(
	dirs layout.Layout,
	lock *lockfile.Lock,
	works []groupWork,
	results []fetchResult,
	summary *Summary,
) error {
	var runErr error

	for i, work := range works {
		result := results[i]

		if runErr != nil {
			result.cleanup()

			continue
		}

		if result.err != nil {
			runErr = result.err

			result.cleanup()

			continue
		}

		runErr = placePending(
			dirs, lock, work.key, result.parsed, result.dir, result.commit,
			result.skills, work.pending, summary)

		result.cleanup()
	}

	return runErr
}

// pruneRemoved drops lock entries absent from the manifest along with their
// installed copies. When a subset of names was requested the manifest as a
// whole still defines what should stay, so unrelated entries are never
// touched.
func pruneRemoved(
	dirs layout.Layout,
	man *manifest.Manifest,
	lock *lockfile.Lock,
	opts Options,
	summary *Summary,
) error {
	if !opts.Prune {
		return nil
	}

	keep := make(map[string]struct{}, len(man.Skills))
	for name := range man.Skills {
		keep[name] = struct{}{}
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

		taskNames = slices.Compact(taskNames)
	}

	tasks := make([]task, 0, len(taskNames))

	for _, name := range taskNames {
		entry := man.Skills[name]
		folder := manifest.SanitizeName(name)

		if folder == "" {
			return nil, fmt.Errorf("skill %q %w", name, errEmptyFolderName)
		}

		locked, hasLock := lock.Entry(name)
		resolved := !hasLock || specChanged(locked, entry)

		if resolved && opts.Frozen {
			return nil, fmt.Errorf("skill %q %w", name, errFrozenLock)
		}

		item := task{
			name:     name,
			folder:   folder,
			entry:    entry,
			locked:   locked,
			resolved: resolved || opts.UpdateRefs,
		}
		item.done = taskDone(dirs, item)
		tasks = append(tasks, item)
	}

	return tasks, nil
}

var errEmptyFolderName = errors.New("sanitizes to an empty folder name")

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

func groupTasks(tasks []task) (map[fetchKey][]task, error) {
	groups := make(map[fetchKey][]task, len(tasks))

	for _, item := range tasks {
		key, err := item.fetchKey()
		if err != nil {
			return nil, err
		}

		groups[key] = append(groups[key], item)
	}

	return groups, nil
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
		// Re-resolve against the manifest ref, not the stored source URL:
		// the manifest stores the ref separately, so the URL never carries
		// a fragment to fall back on.
		key.ref = t.entry.Ref
		if key.ref == "" {
			key.ref = parsed.Ref
		}
	case source.IsGitType(parsed.Type):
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

// pendingTasks returns the tasks whose installed copy no longer satisfies the
// lock, bumping the unchanged counter for the rest. In dry-run mode it only
// reports what would be installed.
func pendingTasks(tasks []task, summary *Summary, opts Options) []task {
	pending := make([]task, 0, len(tasks))

	for _, item := range tasks {
		if item.done {
			summary.Unchanged++

			continue
		}

		if opts.DryRun {
			ui.Printf("would install %s from %s", ui.Cyan(item.name), item.entry.Source)

			summary.Added++

			continue
		}

		pending = append(pending, item)
	}

	return pending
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

// taskDone reports whether an installed copy already satisfies the lock,
// including that the agent link points at the canonical copy.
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

	return install.LinkOK(dirs, item.folder)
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

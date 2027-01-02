package main

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/spf13/cobra"

	"github.com/aaronjheng/skl/internal/engine"
	"github.com/aaronjheng/skl/internal/layout"
	"github.com/aaronjheng/skl/internal/lockfile"
	"github.com/aaronjheng/skl/internal/manifest"
	"github.com/aaronjheng/skl/internal/skill"
	"github.com/aaronjheng/skl/internal/source"
	"github.com/aaronjheng/skl/internal/ui"
)

var (
	errRefGivenTwice  = errors.New("ref given twice")
	errDuplicateSkill = errors.New("skill already in manifest with different options")
	errNoSkillsFound  = errors.New("no skills found (add one with --skill)")
	errNoSkillMatches = errors.New("no skill matches")
)

func newAddCmd() *cobra.Command {
	var skillFilters []string

	var ref string

	var force bool

	var dryRun bool

	cmd := &cobra.Command{
		Use:   "add <source>...",
		Short: "Add skills to the manifest and install them",
		Long: `Add skills to the manifest and install them.

Sources follow the vercel-labs/skills formats:

  owner/repo                     GitHub shorthand
  owner/repo@skill               pick one skill
  owner/repo@v1.2.3              pin a semver tag or commit SHA
  owner/repo/subpath             restrict to a subdirectory
  owner/repo#branch@skill        branch or tag with a skill selector
  https://github.com/o/r.git     any git URL
  git@github.com:o/r.git         SSH git URL
  ./path/to/skill                local skill directory

Repeat --skill to pick multiple skills; omit it to add every skill found.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAdd(cmd.Context(), args, addOptions{
				skillFilters: skillFilters,
				ref:          ref,
				force:        force,
				dryRun:       dryRun,
			})
		},
	}

	cmd.Flags().StringArrayVarP(&skillFilters, "skill", "s", nil, "Skill name or glob to add (repeatable)")
	cmd.Flags().StringVarP(&ref, "ref", "r", "", "Branch, tag, or commit to pin")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite entries that already exist with different options")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be added without writing")

	return cmd
}

type addOptions struct {
	skillFilters []string
	ref          string
	force        bool
	dryRun       bool
}

type addPlan struct {
	name     string
	entry    *manifest.SkillEntry
	parsed   source.Parsed
	dir      string
	commit   string
	selected *skill.Skill
}

func runAdd(ctx context.Context, sources []string, opts addOptions) error {
	dirs, man, lock, err := engine.Load()
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}

	var cleanups []func()
	defer func() {
		for _, cleanup := range cleanups {
			cleanup()
		}
	}()

	var plans []addPlan

	var existing []string // already in the manifest; ensure they are installed

	for _, src := range sources {
		sourcePlans, sourceCleanups, newExisting, err := planSource(ctx, man, src, opts)
		if err != nil {
			return err
		}

		cleanups = append(cleanups, sourceCleanups...)
		plans = append(plans, sourcePlans...)
		existing = append(existing, newExisting...)
	}

	err = installPlans(ctx, dirs, lock, man, plans, opts, existing)
	if err != nil {
		return err
	}

	return nil
}

func planSource(
	ctx context.Context,
	man *manifest.Manifest,
	src string,
	opts addOptions,
) ([]addPlan, []func(), []string, error) {
	fetched, err := engine.Fetch(ctx, src)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("fetch %s: %w", src, err)
	}

	selected, err := selectForAdd(fetched.Skills, opts.skillFilters, fetched.Parsed.SkillFilter)
	if err != nil {
		fetched.Cleanup()

		return nil, nil, nil, fmt.Errorf("source %q: %w", src, err)
	}

	ref, err := resolveRef(fetched.Parsed, opts.ref)
	if err != nil {
		fetched.Cleanup()

		return nil, nil, nil, err
	}

	var plans []addPlan

	var existing []string

	for _, found := range selected {
		entry := buildEntry(fetched, ref, opts)

		decision, err := decideExisting(man, found, entry, opts.force)
		if err != nil {
			fetched.Cleanup()

			return nil, nil, nil, err
		}

		if decision == decisionAlreadyPresent {
			existing = append(existing, found.Name)

			continue
		}

		plans = append(plans, addPlan{
			name:     found.Name,
			entry:    entry,
			parsed:   fetched.Parsed,
			dir:      fetched.Dir,
			commit:   fetched.Commit,
			selected: found,
		})
	}

	return plans, []func(){fetched.Cleanup}, existing, nil
}

// buildEntry renders the manifest entry for a discovered skill. Source is
// stored as the resolved full URL/path, not the shorthand the user typed, so
// the manifest is self-contained and portable.
func buildEntry(fetched engine.Fetched, ref string, _ addOptions) *manifest.SkillEntry {
	entry := &manifest.SkillEntry{Source: fetched.Parsed.URL}
	gitLike := source.IsGitType(fetched.Parsed.Type)

	if ref != "" && gitLike {
		entry.Ref = ref
	}

	if fetched.Parsed.Subpath != "" && gitLike {
		entry.Subpath = fetched.Parsed.Subpath
	}

	return entry
}

type existingDecision int

const (
	decisionNewEntry existingDecision = iota
	decisionAlreadyPresent
)

// decideExisting reports how an entry interacts with the current manifest:
// already present (identical, reuse it), overwritten (differs, --force), or a
// fatal conflict.
func decideExisting(
	man *manifest.Manifest,
	found *skill.Skill,
	entry *manifest.SkillEntry,
	force bool,
) (existingDecision, error) {
	existingEntry, ok := man.Skills[found.Name]
	if !ok {
		return decisionNewEntry, nil
	}

	if sameEntry(existingEntry, entry) {
		return decisionAlreadyPresent, nil
	}

	if !force {
		return decisionNewEntry, fmt.Errorf("skill %q: %w", found.Name, errDuplicateSkill)
	}

	return decisionNewEntry, nil
}

func resolveRef(parsed source.Parsed, flagRef string) (string, error) {
	ref := parsed.Ref

	if flagRef == "" {
		return ref, nil
	}

	if ref != "" && ref != flagRef {
		return "", fmt.Errorf("%w: fragment %q and --ref %q", errRefGivenTwice, ref, flagRef)
	}

	return flagRef, nil
}

func installPlans(
	ctx context.Context,
	dirs layout.Layout,
	lock *lockfile.Lock,
	man *manifest.Manifest,
	plans []addPlan,
	opts addOptions,
	existing []string,
) error {
	if opts.dryRun {
		return dryRunPlans(ctx, dirs, lock, man, plans, opts, existing)
	}

	for _, plan := range plans {
		changed, _, replacedLink, err := engine.Place(dirs, lock, plan.name, plan.entry,
			plan.parsed, plan.dir, plan.commit, plan.selected)
		if err != nil {
			return fmt.Errorf("install %s: %w", plan.name, err)
		}

		man.Skills[plan.name] = plan.entry

		if replacedLink {
			ui.Warnf("replaced existing link for %s", plan.name)
		}

		verb := "added"

		if !changed {
			verb = "refreshed"
		}

		ui.Successf("%s %s (%s)", verb, ui.Cyan(plan.name), addLabel(plan))
	}

	err := saveManifestAndLock(man, lock, opts)
	if err != nil {
		return err
	}

	if len(existing) > 0 {
		summary, err := engine.Install(ctx, dirs, man, lock, engine.Options{DryRun: opts.dryRun}, existing)
		if err != nil {
			return fmt.Errorf("install: %w", err)
		}

		printSummary(summary, opts.dryRun)
	}

	return nil
}

// dryRunPlans reports what add would do without touching the disk, the
// manifest, or the lock.
func dryRunPlans(
	ctx context.Context,
	dirs layout.Layout,
	lock *lockfile.Lock,
	man *manifest.Manifest,
	plans []addPlan,
	_ addOptions,
	existing []string,
) error {
	for _, plan := range plans {
		ui.Printf("would add %s (%s)", ui.Cyan(plan.name), addLabel(plan))
	}

	if len(existing) == 0 {
		return nil
	}

	summary, err := engine.Install(ctx, dirs, man, lock, engine.Options{DryRun: true}, existing)
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}

	printSummary(summary, true)

	return nil
}

func saveManifestAndLock(man *manifest.Manifest, lock *lockfile.Lock, _ addOptions) error {
	err := man.Save()
	if err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}

	err = lock.Save()
	if err != nil {
		return fmt.Errorf("write lock: %w", err)
	}

	return nil
}

func addLabel(plan addPlan) string {
	label := plan.entry.Source
	if plan.entry.Ref != "" {
		label += "#" + plan.entry.Ref
	}

	if plan.commit != "" {
		label += " @ " + engine.ShortCommit(plan.commit)
	}

	return label
}

func sameEntry(a, b *manifest.SkillEntry) bool {
	return a.Source == b.Source && a.Ref == b.Ref && a.Subpath == b.Subpath && a.Skill == b.Skill
}

// selectForAdd expands the requested filters into concrete skills. An empty
// filter list selects every discovered skill; globs expand to all matches.
func selectForAdd(skills []*skill.Skill, filters []string, parsedFilter string) ([]*skill.Skill, error) {
	wanted := append([]string{}, filters...)
	if parsedFilter != "" {
		wanted = append(wanted, parsedFilter)
	}

	if len(wanted) == 0 {
		if len(skills) == 0 {
			return nil, errNoSkillsFound
		}

		out := append([]*skill.Skill(nil), skills...)
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

		return out, nil
	}

	var out []*skill.Skill

	seen := make(map[string]bool)

	for _, filter := range wanted {
		matches := engine.MatchSkills(skills, filter)
		if len(matches) == 0 {
			return nil, fmt.Errorf("%w: %q (found: %s)", errNoSkillMatches, filter, engine.OrNone(engine.Names(skills)))
		}

		for _, m := range matches {
			if !seen[m.Name] {
				seen[m.Name] = true
				out = append(out, m)
			}
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, nil
}

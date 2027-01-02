package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/aaronjheng/skl/internal/engine"
	"github.com/aaronjheng/skl/internal/install"
	"github.com/aaronjheng/skl/internal/layout"
	"github.com/aaronjheng/skl/internal/lockfile"
	"github.com/aaronjheng/skl/internal/manifest"
	"github.com/aaronjheng/skl/internal/ui"
)

// status is the install state of one skill.
type status string

const (
	statusOK      status = "ok"
	statusDrift   status = "drift"
	statusMissing status = "missing"
	statusStale   status = "stale"  // in the manifest, not yet resolved in the lock
	statusOrphan  status = "orphan" // in the lock, absent from the manifest
)

var errCheckFailed = errors.New("check failed")

type row struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
	Status status `json:"status"`
}

func newListCmd() *cobra.Command {
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List manifest skills and their install state",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			dirs, man, lock, err := engine.Load()
			if err != nil {
				return fmt.Errorf("load: %w", err)
			}

			rows := collectRows(dirs, man, lock)
			if asJSON {
				if rows == nil {
					rows = []row{}
				}

				encoder := json.NewEncoder(out())
				encoder.SetIndent("", "  ")

				return encoder.Encode(rows)
			}

			if len(rows) == 0 {
				ui.Printf("no skills in %s", dirs.ManifestFile)

				return nil
			}

			width := 0

			for _, item := range rows {
				if len(item.Name) > width {
					width = len(item.Name)
				}
			}

			for _, item := range rows {
				source := displayRowSource(item)
				ui.Printf("%-*s  %-9s  %s", width, item.Name, item.Status, source)
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&asJSON, "json", false, "Output JSON")

	return cmd
}

func displayRowSource(item row) string {
	text := item.Source
	if item.Ref != "" {
		text += "#" + item.Ref
	}

	if item.Commit != "" {
		text += " @ " + engine.ShortCommit(item.Commit)
	}

	return text
}

func collectRows(dirs layout.Layout, man *manifest.Manifest, lock *lockfile.Lock) []row {
	var rows []row

	for _, name := range man.Names() {
		entry := man.Skills[name]
		item := row{Name: name, Source: entry.Source, Ref: entry.Ref}

		locked, ok := lock.Entry(name)
		if !ok {
			item.Status = statusStale
			rows = append(rows, item)

			continue
		}

		item.Commit = locked.Commit

		if locked.Ref != "" && item.Ref == "" {
			item.Ref = locked.Ref
		}

		item.Status = diskStatus(dirs, manifest.SanitizeName(name), locked.Hash)
		rows = append(rows, item)
	}

	for _, name := range lock.Names() {
		if _, ok := man.Skills[name]; ok {
			continue
		}

		locked, _ := lock.Entry(name)
		rows = append(rows, row{
			Name:   name,
			Source: locked.Source,
			Ref:    locked.Ref,
			Commit: locked.Commit,
			Status: statusOrphan,
		})
	}

	return rows
}

func diskStatus(dirs layout.Layout, folder, hash string) status {
	if !install.IsInstalled(dirs, folder) {
		return statusMissing
	}

	actual, err := install.ContentHash(install.SkillDir(dirs, folder))
	if err != nil || actual != hash {
		return statusDrift
	}

	if !install.LinkOK(dirs, folder) {
		return statusDrift
	}

	return statusOK
}

func newCheckCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Verify manifest, lock, and disk agree",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			dirs, man, lock, err := engine.Load()
			if err != nil {
				return fmt.Errorf("load: %w", err)
			}

			rows := collectRows(dirs, man, lock)

			var problems []string

			for _, item := range rows {
				switch item.Status {
				case statusOK:
					ui.Successf("%s ok (%s)", item.Name, displayRowSource(item))
				case statusStale:
					problems = append(problems, item.Name+": not in the lock file (run `skl install`)")
				case statusMissing:
					problems = append(problems, item.Name+": not installed (run `skl install`)")
				case statusDrift:
					problems = append(problems, item.Name+": installed copy differs from the lock (run `skl update`)")
				case statusOrphan:
					problems = append(problems, item.Name+": in the lock but not the manifest (run `skl install` to prune)")
				}
			}

			if len(problems) > 0 {
				for _, problem := range problems {
					ui.Errorf("%s", problem)
				}

				return errCheckFailed
			}

			ui.Successf("%d skill(s) verified", len(rows))

			return nil
		},
	}

	return cmd
}

func printSummary(summary engine.Summary, dryRun bool) {
	var parts []string

	if summary.Added > 0 {
		parts = append(parts, fmt.Sprintf("%d added", summary.Added))
	}

	if summary.Updated > 0 {
		parts = append(parts, fmt.Sprintf("%d updated", summary.Updated))
	}

	if summary.Repaired > 0 {
		parts = append(parts, fmt.Sprintf("%d repaired", summary.Repaired))
	}

	if summary.Unchanged > 0 {
		parts = append(parts, fmt.Sprintf("%d unchanged", summary.Unchanged))
	}

	for _, name := range summary.Pruned {
		if dryRun {
			ui.Warnf("would prune %s (not in the manifest)", name)
		} else {
			ui.Warnf("pruned %s (not in the manifest)", name)
		}
	}

	if len(parts) == 0 {
		ui.Printf("nothing to do")

		return
	}

	ui.Successf("%s", strings.Join(parts, ", "))
}

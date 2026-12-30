package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/aaronjheng/skl/internal/engine"
	"github.com/aaronjheng/skl/internal/install"
	"github.com/aaronjheng/skl/internal/manifest"
	"github.com/aaronjheng/skl/internal/ui"
)

var (
	errNoSkillsManifest = errors.New("no skills in the manifest (add some with `skl add`)")
	errNotInManifest    = errors.New("not in the manifest")
)

func newInstallCmd() *cobra.Command {
	var frozen bool

	var dryRun bool

	cmd := &cobra.Command{
		Use:   "install [skills...]",
		Short: "Install every skill in the manifest, honoring the lock",
		Long: `Install every skill in the manifest, honoring the lock.

Skills already installed and unchanged are left alone. Entries missing from
the lock are resolved against their source. Entries removed from the manifest
are pruned from the lock and disk.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, man, lock, err := engine.Load()
			if err != nil {
				return fmt.Errorf("load: %w", err)
			}

			if len(man.Skills) == 0 {
				return fmt.Errorf("%w (%s)", errNoSkillsManifest, dirs.ManifestFile)
			}

			summary, err := engine.Install(cmd.Context(), dirs, man, lock, engine.Options{
				Frozen: frozen,
				DryRun: dryRun,
				Prune:  true,
			}, args)
			if err != nil {
				return fmt.Errorf("install: %w", err)
			}

			printSummary(summary)

			if !dryRun {
				serr := lock.Save()
				if serr != nil {
					return fmt.Errorf("write lock: %w", serr)
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&frozen, "frozen-lockfile", false,
		"Fail instead of resolving entries missing from the lock")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be installed without writing")

	cmd.ValidArgsFunction = skillCompleter

	return cmd
}

func newUpdateCmd() *cobra.Command {
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "update [skills...]",
		Short: "Re-resolve skills to their latest ref and reinstall",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, man, lock, err := engine.Load()
			if err != nil {
				return fmt.Errorf("load: %w", err)
			}

			if len(man.Skills) == 0 {
				return fmt.Errorf("%w (%s)", errNoSkillsManifest, dirs.ManifestFile)
			}

			summary, err := engine.Install(cmd.Context(), dirs, man, lock, engine.Options{
				UpdateRefs: true,
				DryRun:     dryRun,
			}, args)
			if err != nil {
				return fmt.Errorf("update: %w", err)
			}

			printSummary(summary)

			if !dryRun {
				serr := lock.Save()
				if serr != nil {
					return fmt.Errorf("write lock: %w", serr)
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be updated without writing")

	cmd.ValidArgsFunction = skillCompleter

	return cmd
}

func newRemoveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove <skills...>",
		Short: "Remove skills from the manifest, lock, and disk",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			dirs, man, lock, err := engine.Load()
			if err != nil {
				return fmt.Errorf("load: %w", err)
			}

			var missing []string

			for _, name := range args {
				if _, ok := man.Skills[name]; !ok {
					missing = append(missing, name)
				}
			}

			if len(missing) > 0 {
				return fmt.Errorf("%w: %s", errNotInManifest, strings.Join(missing, ", "))
			}

			for _, name := range args {
				removed, rerr := install.RemoveSkill(dirs, manifest.SanitizeName(name))
				if rerr != nil {
					return fmt.Errorf("remove %s: %w", name, rerr)
				}

				if removed {
					ui.Successf("removed %s", name)
				} else {
					ui.Printf("%s was not installed", name)
				}

				delete(man.Skills, name)
				lock.Remove(name)
			}

			serr := man.Save()
			if serr != nil {
				return fmt.Errorf("write manifest: %w", serr)
			}

			lerr := lock.Save()
			if lerr != nil {
				return fmt.Errorf("write lock: %w", lerr)
			}

			return nil
		},
	}

	cmd.ValidArgsFunction = skillCompleter

	return cmd
}

func out() *os.File { return os.Stdout }

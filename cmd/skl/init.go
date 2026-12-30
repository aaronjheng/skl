package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/aaronjheng/skl/internal/atomicfile"
	"github.com/aaronjheng/skl/internal/engine"
	"github.com/aaronjheng/skl/internal/ui"
)

const manifestTemplate = `# skl manifest — the skills installed by this machine.
# Add entries with "skl add <source>" or by hand, then run "skl install".
#
#   skills:
#     web-design-guidelines:
#       source: vercel-labs/agent-skills
#       ref: main                # optional branch, tag, or commit
#       skill: web-design-guidelines
#

skills: {}
`

func newInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Create the manifest if it does not exist",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			dirs, _, _, err := engine.Load()
			if err != nil {
				return fmt.Errorf("load: %w", err)
			}

			_, serr := os.Stat(dirs.ManifestFile)
			if serr == nil {
				ui.Printf("manifest already exists: %s", dirs.ManifestFile)

				return nil
			}

			werr := atomicfile.Write(dirs.ManifestFile, []byte(manifestTemplate))
			if werr != nil {
				return fmt.Errorf("write %s: %w", dirs.ManifestFile, werr)
			}

			ui.Successf("created %s", dirs.ManifestFile)

			return nil
		},
	}
}

package main

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/aaronjheng/skl/internal/layout"
	"github.com/aaronjheng/skl/internal/manifest"
	"github.com/aaronjheng/skl/internal/ui"
)

// version and commit are set at build time via -ldflags.
var (
	version = "dev"
	commit  = "none" //nolint:gochecknoglobals // set via -ldflags
)

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:                "skl",
		Short:              "Manage agent skills with a manifest and lock file",
		SilenceUsage:       true,
		SilenceErrors:      true,
		DisableSuggestions: true,
		CompletionOptions:  cobra.CompletionOptions{HiddenDefaultCmd: true},
	}

	root.SetHelpCommand(&cobra.Command{Hidden: true})
	root.Flags().SortFlags = false
	root.PersistentFlags().SortFlags = false

	root.AddCommand(
		newAddCmd(),
		newInstallCmd(),
		newUpdateCmd(),
		newRemoveCmd(),
		newListCmd(),
		newCheckCmd(),
		newInitCmd(),
		newCompletionCmd(),
		newVersionCmd(),
	)

	return root
}

func newCompletionCmd() *cobra.Command {
	return &cobra.Command{
		Use:       "completion [bash|zsh|fish|powershell]",
		Short:     "Generate shell completion",
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
		RunE: func(cmd *cobra.Command, args []string) error {
			switch args[0] {
			case "bash":
				return cmd.Root().GenBashCompletionV2(out(), true)
			case "zsh":
				return cmd.Root().GenZshCompletion(out())
			case "fish":
				return cmd.Root().GenFishCompletion(out(), true)
			default:
				return cmd.Root().GenPowerShellCompletionWithDesc(out())
			}
		},
	}
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version",
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			ui.Printf("skl %s (%s)", version, commit)
		},
	}
}

// skillCompleter offers manifest skill names as shell completions for the
// positional arguments of remove/install/update. It tolerates a missing or
// unreadable manifest by completing nothing; the lock is not read, so
// completion stays fast even with a large manifest.
func skillCompleter(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	dirs, err := layout.Resolve()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}

	man, err := manifest.Load(dirs.ManifestFile)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}

	var out []string

	for _, name := range man.Names() {
		if strings.HasPrefix(name, toComplete) {
			out = append(out, name)
		}
	}

	return out, cobra.ShellCompDirectiveNoFileComp | cobra.ShellCompDirectiveNoSpace
}

// Command skl manages Claude Code agent skills with a manifest and lock
// file.
package main

import (
	"os"

	"github.com/aaronjheng/skl/internal/ui"
)

func main() {
	err := newRootCmd().Execute()
	if err != nil {
		ui.Errorf("%v", err)
		os.Exit(1)
	}
}

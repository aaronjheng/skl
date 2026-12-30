// Package layout resolves the global file layout: the manifest, the lock,
// and the canonical skill copies all live under ~/.agents.
package layout

import (
	"errors"
	"path/filepath"
)

var errNoHome = errors.New("cannot determine home directory")

// Layout holds every location the CLI needs.
type Layout struct {
	// Root is the user home directory.
	Root string
	// ManifestFile is the global skills.yaml path (next to the canonical
	// skill directory).
	ManifestFile string
	// LockFile is the global skills.lock path (next to the manifest).
	LockFile string
	// CanonicalDir is where skill copies are stored (~/.agents/skills).
	CanonicalDir string
	// AgentDir is the Claude Code global skills directory
	// ($CLAUDE_CONFIG_DIR/skills or ~/.claude/skills).
	AgentDir string
}

// Resolve returns the global layout.
func Resolve() (Layout, error) {
	home, err := homeDir()
	if err != nil {
		return Layout{}, err
	}

	agentDir := configEnv("CLAUDE_CONFIG_DIR")
	if agentDir == "" {
		agentDir = filepath.Join(home, ".claude")
	}

	return Layout{
		Root:         home,
		ManifestFile: filepath.Join(home, ".agents", "skills.yaml"),
		LockFile:     filepath.Join(home, ".agents", "skills.lock"),
		CanonicalDir: filepath.Join(home, ".agents", "skills"),
		AgentDir:     filepath.Join(agentDir, "skills"),
	}, nil
}

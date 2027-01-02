// Package skill discovers and parses SKILL.md files.
package skill

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/aaronjheng/skl/internal/ui"
)

// ErrNotFound reports that no SKILL.md exists in a directory.
var ErrNotFound = errors.New("no SKILL.md found")

var (
	errFrontmatterRequired = errors.New("frontmatter requires non-empty name and description")
	errNotDirectory        = errors.New("not a directory")
)

// Skill is one discovered skill directory.
type Skill struct {
	// Name from the frontmatter.
	Name string
	// Description from the frontmatter.
	Description string
	// Dir is the directory containing SKILL.md.
	Dir string
	// File is the SKILL.md file name as found (case may differ).
	File string
}

// Parse reads and validates the SKILL.md file at path.
func Parse(path string) (*Skill, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	data, err := frontmatter(string(content))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	name, _ := data["name"].(string)
	description, _ := data["description"].(string)

	if strings.TrimSpace(name) == "" || strings.TrimSpace(description) == "" {
		return nil, fmt.Errorf("%s: %w", path, errFrontmatterRequired)
	}

	return &Skill{
		Name:        strings.TrimSpace(name),
		Description: strings.TrimSpace(description),
		Dir:         filepath.Dir(path),
		File:        filepath.Base(path),
	}, nil
}

// Discover walks root (or root/subpath when subpath is set) and returns every
// skill directory found. Directories that cannot be traversed are skipped.
func Discover(root, subpath string) ([]*Skill, error) {
	base := root
	if subpath != "" {
		base = filepath.Join(root, filepath.FromSlash(subpath))
	}

	info, err := os.Stat(base)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", base, err)
	}

	if !info.IsDir() {
		return nil, fmt.Errorf("%s: %w", base, errNotDirectory)
	}

	skills, err := walkSkills(base)
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", base, err)
	}

	return skills, nil
}

// walkSkills collects every parseable SKILL.md under base. Unreadable
// directories are skipped; unparseable files warn without aborting.
func walkSkills(base string) ([]*Skill, error) {
	var skills []*Skill

	err := filepath.WalkDir(base, func(path string, dirEntry fs.DirEntry, err error) error {
		if err != nil {
			if dirEntry != nil && dirEntry.IsDir() {
				return fs.SkipDir
			}

			return nil
		}

		if dirEntry.IsDir() {
			if path != base && isSkippedDir(dirEntry.Name()) {
				return fs.SkipDir
			}

			return nil
		}

		if !strings.EqualFold(dirEntry.Name(), "SKILL.md") {
			return nil
		}

		found, parseErr := Parse(path)
		if parseErr != nil {
			ui.Warnf("%v", parseErr)

			return nil
		}

		skills = append(skills, found)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("collect: %w", err)
	}

	return skills, nil
}

func isSkippedDir(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", "node_modules", "__pycache__", ".venv", "venv":
		return true
	default:
		return strings.HasPrefix(name, ".")
	}
}

// frontmatter extracts YAML frontmatter fields from a SKILL.md body.
func frontmatter(content string) (map[string]any, error) {
	body, ok := splitFrontmatter(content)
	if !ok {
		return map[string]any{}, nil
	}

	data := map[string]any{}

	err := yaml.Unmarshal([]byte(body), &data)
	if err != nil {
		return nil, fmt.Errorf("frontmatter: %w", err)
	}

	return data, nil
}

func splitFrontmatter(content string) (string, bool) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", false
	}

	rest := normalized[4:]

	body, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return "", false
	}

	return body, true
}

package engine

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/aaronjheng/skl/internal/skill"
)

var (
	errPatternMulti  = errors.New("matches multiple skills")
	errSkillNotFound = errors.New("no skill found")
)

// Select picks the skill an entry refers to: an explicit filter (with glob
// support) or an exact name match.
func Select(skills []*skill.Skill, filter, fallback string) (*skill.Skill, error) {
	wanted := filter
	if wanted == "" {
		wanted = fallback
	}

	matches := MatchSkills(skills, wanted)

	switch {
	case len(matches) == 1:
		return matches[0], nil
	case len(matches) > 1:
		return nil, fmt.Errorf("%q %w: %s", wanted, errPatternMulti, strings.Join(Names(matches), ", "))
	default:
		return nil, fmt.Errorf("%w: %q (found: %s)", errSkillNotFound, wanted, OrNone(Names(skills)))
	}
}

// MatchSkills returns the skills whose names match wanted. Glob patterns
// (containing *, ? or [) match with path.Match semantics; anything else
// matches exactly one skill by name.
func MatchSkills(skills []*skill.Skill, wanted string) []*skill.Skill {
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

// OrNone renders names joined by ", ", falling back to "(none)" when empty.
func OrNone(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}

	return strings.Join(names, ", ")
}

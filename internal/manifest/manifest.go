// Package manifest reads and writes the skills.yaml file that declares which
// skills a scope installs.
package manifest

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/aaronjheng/skl/internal/atomicfile"
)

// CurrentVersion is the manifest schema version written by this CLI.
const CurrentVersion = 1

// FileName is the manifest file name.
const FileName = "skills.yaml"

var (
	errNameCollision  = errors.New("skill names collide after sanitization")
	errEmptyName      = errors.New("skill name has no usable characters")
	errUnsupportedVer = errors.New("unsupported manifest version")
	errEmptyEntry     = errors.New("empty skill entry")
	errSourceRequired = errors.New("skill source is required")
	errEncodeYAML     = errors.New("encode manifest")
)

// SkillEntry declares one installed skill.
type SkillEntry struct {
	// Source is the resolved full URL or path of the skill source.
	Source string `yaml:"source"`
	// Skills lists multiple skill names when one source installs several
	// skills at once. Empty for a single-skill entry.
	Skills []string `yaml:"skills,omitempty"`
	// Ref optionally pins a branch, tag, or commit.
	Ref string `yaml:"ref,omitempty"`
	// Skill optionally names the source-side skill when it differs from the
	// installed name.
	Skill string `yaml:"skill,omitempty"`
	// Subpath optionally restricts discovery to a subdirectory.
	Subpath string `yaml:"subpath,omitempty"`
}

// Manifest is the parsed skills.yaml.
type Manifest struct {
	Version int
	Skills  map[string]*SkillEntry

	path string
}

// Load reads the manifest at path. A missing file yields an empty manifest
// with IsNew reporting true.
func Load(path string) (*Manifest, error) {
	man := &Manifest{Skills: map[string]*SkillEntry{}, path: path}

	content, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return man, nil
		}

		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	err = yaml.Unmarshal(content, man)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	if man.Skills == nil {
		man.Skills = map[string]*SkillEntry{}
	}

	// Expand multi-skill entries into individual skill entries so the rest of
	// the CLI sees one entry per skill name. Entry keys on disk are source
	// names (e.g. dingtalk-workspace-cli), not skill names.
	expanded := make(map[string]*SkillEntry, len(man.Skills))
	for key, entry := range man.Skills {
		if len(entry.Skills) > 0 {
			for _, skillName := range entry.Skills {
				expanded[skillName] = &SkillEntry{
					Source:  entry.Source,
					Ref:     entry.Ref,
					Skill:   entry.Skill,
					Subpath: entry.Subpath,
				}
			}
		} else {
			expanded[key] = entry
		}
	}

	man.Skills = expanded

	err = man.Validate()
	if err != nil {
		return nil, fmt.Errorf("validate %s: %w", path, err)
	}

	return man, nil
}

// Validate checks version and entry constraints.
func (man *Manifest) Validate() error {
	if man.Version != 0 && man.Version != CurrentVersion {
		return fmt.Errorf("%w: %d (want %d)", errUnsupportedVer, man.Version, CurrentVersion)
	}

	for name, entry := range man.Skills {
		if entry == nil {
			return fmt.Errorf("skill %q: %w", name, errEmptyEntry)
		}

		if SanitizeName(name) == "" {
			return fmt.Errorf("skill %q: %w", name, errEmptyName)
		}

		if strings.TrimSpace(entry.Source) == "" {
			return fmt.Errorf("skill %q: %w", name, errSourceRequired)
		}
	}

	err := checkCollisions(man.Skills)
	if err != nil {
		return err
	}

	return nil
}

func checkCollisions(skills map[string]*SkillEntry) error {
	folders := map[string]string{}

	names := make([]string, 0, len(skills))
	for name := range skills {
		names = append(names, name)
	}

	slices.Sort(names)

	for _, name := range names {
		folder := SanitizeName(name)

		first, ok := folders[folder]
		if ok {
			return fmt.Errorf("%w: %q and %q both map to %q", errNameCollision, first, name, folder)
		}

		folders[folder] = name
	}

	return nil
}

// Names returns sorted skill names.
func (man *Manifest) Names() []string {
	names := make([]string, 0, len(man.Skills))
	for name := range man.Skills {
		names = append(names, name)
	}

	slices.Sort(names)

	return names
}

// Save writes the manifest atomically with sorted keys and a trailing newline.
func (man *Manifest) Save() error {
	if man.Version == 0 {
		man.Version = CurrentVersion
	}

	err := checkCollisions(man.Skills)
	if err != nil {
		return err
	}

	content, err := encodeYAML(man)
	if err != nil {
		return fmt.Errorf("%w: %w", errEncodeYAML, err)
	}

	err = atomicfile.Write(man.path, content)
	if err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}

	return nil
}

// encodeYAML renders v as YAML (v4 defaults: two-space indentation).
func encodeYAML(v any) ([]byte, error) {
	content, err := yaml.Dump(v)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errEncodeYAML, err)
	}

	return content, nil
}

// Path returns the manifest file path.
func (man *Manifest) Path() string { return man.path }

// IsNew reports whether the manifest was loaded from a missing file.
func (man *Manifest) IsNew() bool {
	_, err := os.Stat(man.path)

	return errors.Is(err, os.ErrNotExist)
}

// MarshalYAML renders a deterministic document: sorted skill keys, stable
// field order, no timestamps. Skills from the same source are grouped into a
// single entry whose key is the source name (e.g. dingtalk-workspace-cli),
// with the individual skill names listed under skills: so the source line
// isn't repeated.
func (man *Manifest) MarshalYAML() (any, error) {
	root := &yaml.Node{Kind: yaml.MappingNode}

	appendInt(root, "version", CurrentVersion)

	groups := groupBySource(man)

	skills := &yaml.Node{Kind: yaml.MappingNode}

	used := make(map[string]int, len(groups))

	for _, group := range orderedGroups(groups) {
		entryKey := uniqueEntryKey(group.base, used)

		entry := man.Skills[group.names[0]]

		writeMergedEntry(skills, entryKey, group.key.source, group.names, entry)
	}

	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: "skills"}, skills)

	return root, nil
}

// groupKey identifies a set of skills that share one source line in the
// manifest: entries with the same source but different ref, skill filter or
// subpath must stay in separate groups or their fields would be silently
// dropped when the manifest is written.
type groupKey struct {
	source, ref, skill, subpath string
}

// groupBySource groups skill names by their full source entry.
func groupBySource(man *Manifest) map[groupKey][]string {
	groups := make(map[groupKey][]string)

	for _, name := range man.Names() {
		entry := man.Skills[name]
		key := groupKey{entry.Source, entry.Ref, entry.Skill, entry.Subpath}
		groups[key] = append(groups[key], name)
	}

	return groups
}

// orderedGroups flattens the groups into a deterministic order: by source
// ref key, then ref, skill and subpath.
func orderedGroups(groups map[groupKey][]string) []namedGroup {
	ordered := make([]namedGroup, 0, len(groups))

	for key, names := range groups {
		sort.Strings(names)
		ordered = append(ordered, namedGroup{key: key, names: names, base: sourceRef(key.source)})
	}

	sort.Slice(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]

		if left.base != right.base {
			return left.base < right.base
		}

		if left.key.ref != right.key.ref {
			return left.key.ref < right.key.ref
		}

		if left.key.skill != right.key.skill {
			return left.key.skill < right.key.skill
		}

		return left.key.subpath < right.key.subpath
	})

	return ordered
}

type namedGroup struct {
	key   groupKey
	names []string
	base  string
}

// uniqueEntryKey derives a manifest key for one source group that does not
// collide with any other group in this save.
func uniqueEntryKey(base string, used map[string]int) string {
	entryKey := base

	for used[entryKey] > 0 {
		used[base]++

		entryKey = base + "#" + strconv.Itoa(used[base])
	}

	used[entryKey] = 1

	return entryKey
}

// writeMergedEntry writes one entry whose key is the source ref and whose
// skills list holds all the skill names that share one source.
func writeMergedEntry(skills *yaml.Node, key, source string, names []string, entry *SkillEntry) {
	entryNode := &yaml.Node{Kind: yaml.MappingNode}

	appendString(entryNode, "source", source)

	skillsList := &yaml.Node{Kind: yaml.SequenceNode}
	for _, n := range names {
		skillsList.Content = append(skillsList.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: n})
	}

	entryNode.Content = append(entryNode.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: "skills"}, skillsList)

	if entry.Ref != "" {
		appendString(entryNode, "ref", entry.Ref)
	}

	if entry.Skill != "" {
		appendString(entryNode, "skill", entry.Skill)
	}

	if entry.Subpath != "" {
		appendString(entryNode, "subpath", entry.Subpath)
	}

	skills.Content = append(skills.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key}, entryNode)
}

// sourceRef derives a source-ref entry key from a resolved source: it strips
// the scheme and .git suffix so https://github.com/o/r.git becomes o/r.
func sourceRef(source string) string {
	cleaned := strings.TrimSuffix(source, ".git")

	prefixes := []string{
		"https://github.com/",
		"https://gitlab.com/",
		"git@github.com:",
		"git@gitlab.com:",
	}
	for _, prefix := range prefixes {
		if stripped, ok := strings.CutPrefix(cleaned, prefix); ok {
			return stripped
		}
	}

	return cleaned
}

func appendString(parent *yaml.Node, key, value string) {
	parent.Content = append(parent.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Value: value, Style: yaml.DoubleQuotedStyle},
	)
}

func appendInt(parent *yaml.Node, key string, value int) {
	parent.Content = append(parent.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(value)},
	)
}

var namePattern = regexp.MustCompile(`[^a-z0-9-]+`)

// SanitizeName normalizes a skill name into a safe folder name: lowercase,
// invalid characters collapsed to '-', trimmed separators. The result may be
// empty when the input holds no usable characters.
func SanitizeName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	cleaned := namePattern.ReplaceAllString(lower, "-")

	return strings.Trim(cleaned, "-")
}

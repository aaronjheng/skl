// Package lockfile reads and writes skills.lock, the resolved and pinned
// counterpart of skills.yaml.
package lockfile

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"

	"go.yaml.in/yaml/v4"

	"github.com/aaronjheng/skl/internal/atomicfile"
)

// CurrentVersion is the lock schema version written by this CLI.
const CurrentVersion = 1

// FileName is the lock file name.
const FileName = "skills.lock"

var errUnsupportedVersion = errors.New("unsupported lock version")

// Entry is one resolved skill: what was installed, from where, and the
// content hash of the installed copy.
type Entry struct {
	// Source mirrors the manifest source string.
	Source string `yaml:"source"`
	// URL is the resolved clone or download URL (git and download sources).
	URL string `yaml:"url,omitempty"`
	// Ref mirrors the manifest ref.
	Ref string `yaml:"ref,omitempty"`
	// Commit is the installed git commit (git sources only).
	Commit string `yaml:"commit,omitempty"`
	// Skill is the source-side skill name filter.
	Skill string `yaml:"skill,omitempty"`
	// Subpath mirrors the manifest subpath.
	Subpath string `yaml:"subpath,omitempty"`
	// SkillPath is the discovered skill directory inside the source.
	SkillPath string `yaml:"skillPath,omitempty"`
	// LocalPath records local sources as written in the manifest.
	LocalPath string `yaml:"localPath,omitempty"`
	// Hash is the SHA-256 content hash of the installed skill folder.
	Hash string `yaml:"hash,omitempty"`
}

// Lock is the parsed skills.lock.
type Lock struct {
	Version int
	Skills  map[string]*Entry

	path string
}

// Load reads the lock at path. A missing file yields an empty lock.
func Load(path string) (*Lock, error) {
	lock := &Lock{Skills: map[string]*Entry{}, path: path}

	content, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return lock, nil
		}

		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	err = yaml.Unmarshal(content, lock)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	if lock.Skills == nil {
		lock.Skills = map[string]*Entry{}
	}

	if lock.Version != 0 && lock.Version != CurrentVersion {
		return nil, fmt.Errorf("%w: %s has version %d (want %d)",
			errUnsupportedVersion, path, lock.Version, CurrentVersion)
	}

	return lock, nil
}

// Names returns sorted skill names.
func (lock *Lock) Names() []string {
	names := make([]string, 0, len(lock.Skills))
	for name := range lock.Skills {
		names = append(names, name)
	}

	slices.Sort(names)

	return names
}

// Entry returns the entry for name.
func (lock *Lock) Entry(name string) (*Entry, bool) {
	entry, ok := lock.Skills[name]

	return entry, ok
}

// Set stores an entry.
func (lock *Lock) Set(name string, entry *Entry) {
	if lock.Skills == nil {
		lock.Skills = map[string]*Entry{}
	}

	lock.Skills[name] = entry
}

// Remove deletes entries whose names are not in keep.
func (lock *Lock) Remove(names ...string) {
	for _, name := range names {
		delete(lock.Skills, name)
	}
}

// Prune drops entries absent from keep and returns the removed names.
func (lock *Lock) Prune(keep map[string]struct{}) []string {
	var removed []string

	for name := range lock.Skills {
		if _, ok := keep[name]; !ok {
			delete(lock.Skills, name)

			removed = append(removed, name)
		}
	}

	slices.Sort(removed)

	return removed
}

// Save writes the lock atomically with sorted keys and a trailing newline.
func (lock *Lock) Save() error {
	lock.Version = CurrentVersion

	content, err := yaml.Dump(lock)
	if err != nil {
		return fmt.Errorf("encode lock: %w", err)
	}

	err = atomicfile.Write(lock.path, content)
	if err != nil {
		return fmt.Errorf("write lock: %w", err)
	}

	return nil
}

// MarshalYAML renders a deterministic document with sorted skill keys.
func (lock *Lock) MarshalYAML() (any, error) {
	root := &yaml.Node{Kind: yaml.MappingNode}

	appendInt(root, "version", CurrentVersion)

	skills := &yaml.Node{Kind: yaml.MappingNode}

	for _, name := range lock.Names() {
		entry := lock.Skills[name]

		entryNode := &yaml.Node{Kind: yaml.MappingNode}

		appendScalar(entryNode, "source", entry.Source)
		appendScalar(entryNode, "url", entry.URL)
		appendScalar(entryNode, "ref", entry.Ref)
		appendScalar(entryNode, "commit", entry.Commit)
		appendScalar(entryNode, "skill", entry.Skill)
		appendScalar(entryNode, "subpath", entry.Subpath)
		appendScalar(entryNode, "skillPath", entry.SkillPath)
		appendScalar(entryNode, "localPath", entry.LocalPath)
		appendScalar(entryNode, "hash", entry.Hash)

		skills.Content = append(skills.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: name}, entryNode)
	}

	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: "skills"}, skills)

	return root, nil
}

func appendScalar(parent *yaml.Node, key, value string) {
	valueNode := &yaml.Node{Kind: yaml.ScalarNode, Value: value}
	if value != "" {
		valueNode.Style = yaml.DoubleQuotedStyle
	}

	parent.Content = append(parent.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key}, valueNode)
}

func appendInt(parent *yaml.Node, key string, value int) {
	parent.Content = append(parent.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(value)},
	)
}

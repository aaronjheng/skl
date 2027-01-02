package engine

import (
	"context"
	"fmt"
	"sync"

	"github.com/aaronjheng/skl/internal/skill"
	"github.com/aaronjheng/skl/internal/source"
)

// fetchConcurrency bounds how many sources are cloned or downloaded in
// parallel. Disk writes stay sequential so output order is deterministic.
const fetchConcurrency = 4

// fetchResult is one materialized fetch group. The directory cleanup is
// always non-nil; it is a no-op after an error already cleaned up.
type fetchResult struct {
	parsed  source.Parsed
	dir     string
	cleanup func()
	commit  string
	skills  []*skill.Skill
	err     error
}

func noCleanup() {}

// Fetched is the result of materializing a source: a temporary directory with
// the discovered skills, plus a cleanup function.
type Fetched struct {
	Parsed  source.Parsed
	Dir     string
	Commit  string
	Skills  []*skill.Skill
	Cleanup func()
}

// Fetch materializes a manifest source and discovers its skills. It backs
// both `skl add` and the install loop.
func Fetch(ctx context.Context, src string) (Fetched, error) {
	var fetched Fetched

	parsed, err := source.Parse(src)
	if err != nil {
		return fetched, fmt.Errorf("parse %s: %w", src, err)
	}

	fetched.Parsed = parsed

	dir, cleanup, err := source.Prepare(ctx, parsed)
	if err != nil {
		return fetched, fmt.Errorf("fetch %s: %w", src, err)
	}

	fetched.Dir = dir
	fetched.Cleanup = cleanup

	if source.IsGitType(parsed.Type) {
		commit, err := source.ResolveCommit(ctx, dir)
		if err != nil {
			cleanup()

			return fetched, fmt.Errorf("resolve %s: %w", src, err)
		}

		fetched.Commit = commit
	}

	skills, err := skill.Discover(dir, parsed.Subpath)
	if err != nil {
		cleanup()

		return fetched, fmt.Errorf("discover skills in %s: %w", src, err)
	}

	fetched.Skills = skills

	return fetched, nil
}

// fetchGroups materializes every key concurrently and returns the results
// in the same order as keys. Directories are cleaned up by the caller.
func fetchGroups(ctx context.Context, keys []fetchKey) []fetchResult {
	results := make([]fetchResult, len(keys))

	sem := make(chan struct{}, fetchConcurrency)

	var waitGroup sync.WaitGroup

	for i, key := range keys {
		waitGroup.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()

			results[i] = fetchGroup(ctx, key)
		})
	}

	waitGroup.Wait()

	return results
}

// fetchGroup materializes one fetch key: prepare the source, resolve the
// commit for git sources, and discover skills.
func fetchGroup(ctx context.Context, key fetchKey) fetchResult {
	parsed := source.Parsed{Type: key.srcType, URL: key.url, Ref: key.ref, Subpath: key.subpath}

	result := fetchResult{parsed: parsed, cleanup: noCleanup}

	dir, cleanup, err := source.Prepare(ctx, parsed)
	if err != nil {
		result.err = fmt.Errorf("fetch %s: %w", key.url, err)

		return result
	}

	result.dir = dir
	result.cleanup = cleanup

	if source.IsGitType(key.srcType) {
		commit, err := source.ResolveCommit(ctx, dir)
		if err != nil {
			cleanup()

			result.err = fmt.Errorf("resolve %s: %w", key.url, err)
			result.cleanup = noCleanup

			return result
		}

		result.commit = commit
	}

	skills, err := skill.Discover(dir, key.subpath)
	if err != nil {
		cleanup()

		result.err = fmt.Errorf("discover skills in %s: %w", key.url, err)
		result.cleanup = noCleanup

		return result
	}

	result.skills = skills

	return result
}

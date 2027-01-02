package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitCmd runs git in repo with a deterministic identity and no signing.
func gitCmd(t *testing.T, repo string, args ...string) {
	t.Helper()

	full := append([]string{
		"-c", "commit.gpgsign=false",
		"-c", "user.email=skl@e2e.test",
		"-c", "user.name=skl",
		"-C", repo,
	}, args...)

	out, err := exec.CommandContext(context.Background(), "git", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func TestInstallSubsetDoesNotDeleteOtherSkills(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := t.TempDir()
	env.writeSkill(src, "skill-a", "")
	env.writeSkill(src, "skill-b", "")

	env.mustRun("init")
	env.mustRun("add", filepath.Join(src, "skill-a"))
	env.mustRun("add", filepath.Join(src, "skill-b"))

	env.mustRun("install", "skill-a")

	// Regression: `skl install <name>` used to prune every other skill from
	// the lock and from disk.
	for _, name := range []string{"skill-a", "skill-b"} {
		if !env.installed(name) {
			t.Fatalf("%s missing from disk after `skl install skill-a`", name)
		}

		_, err := os.Lstat(env.linkPath(name))
		if err != nil {
			t.Fatalf("%s link missing after `skl install skill-a`", name)
		}
	}

	lock := env.readFile(env.lockPath())
	for _, name := range []string{"skill-a", "skill-b"} {
		if !strings.Contains(lock, name) {
			t.Fatalf("%s missing from the lock after `skl install skill-a`:\n%s", name, lock)
		}
	}
}

func TestInstallPrunesEntriesRemovedFromManifest(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := t.TempDir()
	env.writeSkill(src, "skill-a", "")
	env.writeSkill(src, "skill-b", "")

	env.mustRun("init")
	env.mustRun("add", filepath.Join(src, "skill-a"))
	env.mustRun("add", filepath.Join(src, "skill-b"))

	// Remove skill-b from the manifest by hand, then run install: the lock
	// entry and the installed copy must be pruned.
	onlyA := fmt.Sprintf("version: 1\nskills:\n  skill-a:\n    source: %q\n", filepath.Join(src, "skill-a"))

	err := os.WriteFile(env.manifestPath(), []byte(onlyA), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	env.mustRun("install")

	lock := env.readFile(env.lockPath())
	if strings.Contains(lock, "skill-b") {
		t.Fatalf("skill-b was not pruned from the lock:\n%s", lock)
	}

	if env.installed("skill-b") {
		t.Fatal("skill-b still on disk after prune")
	}

	if !env.installed("skill-a") {
		t.Fatal("skill-a was removed by prune")
	}
}

func TestInstallEmptyManifestIsANoOp(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	env.mustRun("init")

	stdout := env.mustRun("install")

	if !strings.Contains(stdout, "nothing to do") {
		t.Fatalf("expected nothing-to-do output, got:\n%s", stdout)
	}

	env.mustRun("check")
}

func TestInstallFrozenLockfile(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	// Remove the lock so install would have to re-resolve; --frozen-lockfile
	// must fail instead.
	err := os.Remove(env.lockPath())
	if err != nil {
		t.Fatal(err)
	}

	_, stderr := env.mustFail("install", "--frozen-lockfile")
	if !strings.Contains(stderr, "frozen lockfile") {
		t.Fatalf("expected frozen lockfile error, got:\n%s", stderr)
	}

	// A frozen install must not destroy what is on disk.
	if !env.installed("my-skill") {
		t.Fatal("frozen install removed the installed skill")
	}
}

func TestInstallRepairsDriftedCopy(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	drifted := filepath.Join(env.skillsDir(), "my-skill", "SKILL.md")

	err := os.WriteFile(drifted, []byte("tampered\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, stderr := env.mustFail("check")
	if !strings.Contains(stderr, "my-skill") {
		t.Fatalf("check did not report the drifted skill:\n%s", stderr)
	}

	env.mustRun("install")

	if got := env.readFile(drifted); got == "tampered\n" {
		t.Fatal("install did not repair the drifted copy")
	}

	env.mustRun("check")
}

func TestInstallReinstallsMissingCopy(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	// Remove the canonical copy behind the tool's back.
	err := os.RemoveAll(filepath.Join(env.skillsDir(), "my-skill"))
	if err != nil {
		t.Fatal(err)
	}

	_, _ = env.mustFail("check")

	env.mustRun("install")
	env.mustRun("check")
}

func TestCheckDetectsMissingLink(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	// Remove only the link; the canonical copy is intact.
	err := os.Remove(env.linkPath("my-skill"))
	if err != nil {
		t.Fatal(err)
	}

	_, _ = env.mustFail("check")

	// install must repair the missing link.
	env.mustRun("install")

	_, lerr := os.Lstat(env.linkPath("my-skill"))
	if lerr != nil {
		t.Fatalf("install did not restore the link: %v", lerr)
	}
}

func TestUpdateMovesUnpinnedBranchRef(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	repo := t.TempDir()
	env.writeSkill(filepath.Join(repo, "skills"), "alpha", "")

	commit := env.gitRepo(repo)
	first := gitCommit(t, repo)

	env.mustRun("init")
	env.mustRun("add", "file://"+repo)

	commit("second")

	second := gitCommit(t, repo)

	env.mustRun("update")

	lock := env.readFile(env.lockPath())
	if !strings.Contains(lock, second) {
		t.Fatalf("update did not move to the new HEAD %s:\n%s", second, lock)
	}

	if strings.Contains(lock, first) {
		t.Fatalf("lock still references the old commit %s:\n%s", first, lock)
	}
}

func TestUpdateKeepsPinnedTagRef(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	repo := t.TempDir()
	env.writeSkill(filepath.Join(repo, "skills"), "alpha", "")

	env.gitRepo(repo)

	tagCommit := gitCommit(t, repo)

	gitCmd(t, repo, "tag", "v1.0.0")

	env.mustRun("init")
	env.mustRun("add", "file://"+repo+"#v1.0.0")

	gitCmd(t, repo, "commit", "-qm", "second", "--allow-empty")

	second := gitCommit(t, repo)

	env.mustRun("update")

	lock := env.readFile(env.lockPath())
	if !strings.Contains(lock, tagCommit) {
		t.Fatalf("update moved a pinned tag ref; want commit %s:\n%s", tagCommit, lock)
	}

	if second == tagCommit {
		t.Fatal("test setup: expected different commits")
	}
}

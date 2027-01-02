package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitCreatesManifestAndIsIdempotent(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	env.mustRun("init")

	manifest := env.readFile(env.manifestPath())
	if !strings.Contains(manifest, "skills: {}") {
		t.Fatalf("unexpected manifest template:\n%s", manifest)
	}

	stdout := env.mustRun("init")
	if !strings.Contains(stdout, "already exists") {
		t.Fatalf("init did not report the existing manifest:\n%s", stdout)
	}
}

func TestVersion(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	stdout := env.mustRun("version")
	if !strings.Contains(stdout, "skl") {
		t.Fatalf("unexpected version output:\n%s", stdout)
	}
}

func TestCompletionScripts(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	want := map[string]string{
		"bash":       "complete",
		"zsh":        "#compdef",
		"fish":       "complete -c skl",
		"powershell": "skl",
	}

	for shell, marker := range want {
		stdout := env.mustRun("completion", shell)
		if !strings.Contains(stdout, marker) {
			t.Errorf("completion %s missing %q:\n%s", shell, marker, stdout)
		}
	}

	env.mustFail("completion", "elvish")
}

func TestCompletionMergesManifestSkillNames(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "skill-xyz", "")

	env.mustRun("init")
	env.mustRun("add", src)

	// cobra's hidden __complete command prints the candidates for the prefix.
	stdout, _, err := env.run("__complete", "remove", "skill-")
	if err != nil {
		t.Fatalf("__complete failed: %v\n%s", err, stdout)
	}

	if !strings.Contains(stdout, "skill-xyz") {
		t.Fatalf("skill-name completion missing skill-xyz:\n%s", stdout)
	}
}

func TestListJSONAndPlainOutput(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := t.TempDir()
	env.writeSkill(src, "skill-a", "")
	env.writeSkill(src, "skill-b", "")

	env.mustRun("init")
	env.mustRun("add", filepath.Join(src, "skill-a"))
	env.mustRun("add", filepath.Join(src, "skill-b"))

	plain := env.mustRun("list")
	if !strings.Contains(plain, "skill-a") || !strings.Contains(plain, "skill-b") {
		t.Fatalf("list output missing skills:\n%s", plain)
	}

	stdout := env.mustRun("list", "--json")

	var rows []jsonRow

	err := json.Unmarshal([]byte(stdout), &rows)
	if err != nil {
		t.Fatalf("list --json did not parse: %v\n%s", err, stdout)
	}

	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d:\n%s", len(rows), stdout)
	}

	for _, row := range rows {
		if row.Status != "ok" {
			t.Errorf("skill %s status = %q, want ok", row.Name, row.Status)
		}

		if row.Commit != "" {
			t.Errorf("skill %s has a commit but a local source: %s", row.Name, row.Commit)
		}
	}
}

func TestListEmptyManifest(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	env.mustRun("init")

	stdout := env.mustRun("list")
	if !strings.Contains(stdout, "no skills") {
		t.Fatalf("unexpected list output:\n%s", stdout)
	}

	stdout = env.mustRun("list", "--json")
	if strings.TrimSpace(stdout) != "[]" {
		t.Fatalf("list --json on an empty manifest should print [], got:\n%s", stdout)
	}
}

func TestRemoveSkill(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	env.mustRun("remove", "my-skill")

	if env.installed("my-skill") {
		t.Fatal("canonical copy still on disk after remove")
	}

	_, err := os.Lstat(env.linkPath("my-skill"))

	if !os.IsNotExist(err) {
		t.Fatal("link still present after remove")
	}

	if manifest := env.readFile(env.manifestPath()); strings.Contains(manifest, "my-skill") {
		t.Fatalf("manifest still references the removed skill:\n%s", manifest)
	}

	if lock := env.readFile(env.lockPath()); strings.Contains(lock, "my-skill") {
		t.Fatalf("lock still references the removed skill:\n%s", lock)
	}

	env.mustFail("remove", "my-skill")
}

func TestCheckOrphanAfterManifestEdit(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	// Drop the manifest entry by hand; the lock and the install remain.
	err := os.WriteFile(env.manifestPath(), []byte("version: 1\nskills: {}\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	env.mustFail("check")

	// install prunes the orphaned lock entry and its install.
	env.mustRun("install")

	lock := env.readFile(env.lockPath())
	if strings.Contains(lock, "my-skill") {
		t.Fatalf("orphan was not pruned:\n%s", lock)
	}
}

func TestCLAUDEConfigDirDeterminesLinkLocation(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	_, err := os.Lstat(filepath.Join(env.claude, "skills", "my-skill"))
	if err != nil {
		t.Fatalf("link not in CLAUDE_CONFIG_DIR: %v", err)
	}

	// HOME is isolated, so ~/.claude must not have been used.
	_, err = os.Lstat(filepath.Join(env.home, ".claude"))

	if !os.IsNotExist(err) {
		t.Fatal("skl used ~/.claude instead of CLAUDE_CONFIG_DIR")
	}
}

func TestUnreadableManifestFails(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	err := os.MkdirAll(filepath.Dir(env.manifestPath()), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(env.manifestPath(), []byte("version: 2\nskills: {}\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, stderr := env.mustFail("list")
	if !strings.Contains(stderr, "version") {
		t.Fatalf("expected an unsupported-version error, got:\n%s", stderr)
	}
}

func TestEmptySanitizedNameInManifestFails(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	manifest := fmt.Sprintf("version: 1\nskills:\n  \"!!!\":\n    source: %q\n", src)

	err := os.WriteFile(env.manifestPath(), []byte(manifest), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, stderr := env.mustFail("install")

	if !strings.Contains(stderr, "!!!") {
		t.Fatalf("expected an error naming the bad skill, got:\n%s", stderr)
	}

	if !env.installed("my-skill") {
		t.Fatal("failed install removed the installed skill")
	}
}

func TestFrozenLockfileRoundTripFromScratch(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	// A frozen install against a complete, up-to-date manifest+lock succeeds.
	env.mustRun("install", "--frozen-lockfile")
	env.mustRun("check")
}

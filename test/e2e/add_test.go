package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddLocalSkill(t *testing.T) {
	t.Parallel()
	env := newEnv(t)
	src := env.writeSkill(t.TempDir(), "my-skill", "")

	env.mustRun("init")
	env.mustRun("add", src)

	if !env.installed("my-skill") {
		t.Fatal("canonical copy missing")
	}

	_, err := os.Lstat(env.linkPath("my-skill"))
	if err != nil {
		t.Fatalf("link missing: %v", err)
	}

	manifest := env.readFile(env.manifestPath())
	if !strings.Contains(manifest, src) {
		t.Fatalf("manifest does not record the source:\n%s", manifest)
	}

	lock := env.readFile(env.lockPath())
	for _, want := range []string{"my-skill", "hash:", "skillPath:"} {
		if !strings.Contains(lock, want) {
			t.Fatalf("lock missing %q:\n%s", want, lock)
		}
	}

	env.mustRun("check")
}

func TestAddSubpathRestrictsDiscovery(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	repo := t.TempDir()
	env.writeSkill(filepath.Join(repo, "skills"), "alpha", "")
	env.writeSkill(filepath.Join(repo, "other"), "beta", "")

	err := os.MkdirAll(filepath.Dir(env.manifestPath()), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	manifest := fmt.Sprintf("version: 1\nskills:\n  alpha:\n    source: %q\n    subpath: skills\n", repo)

	err = os.WriteFile(env.manifestPath(), []byte(manifest), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	env.mustRun("install")

	if !env.installed("alpha") {
		t.Fatal("alpha not installed")
	}

	if env.installed("beta") {
		t.Fatal("beta should be excluded by subpath")
	}
}

func TestAddGitRepoDryRunInstallsNothing(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	repo := t.TempDir()
	env.writeSkill(filepath.Join(repo, "skills"), "alpha", "")
	env.writeSkill(filepath.Join(repo, "skills"), "beta", "")
	env.gitRepo(repo)

	env.mustRun("init")

	stdout := env.mustRun("add", "--dry-run", "file://"+repo)

	if !strings.Contains(stdout, "would add") {
		t.Fatalf("dry-run should print would add, got:\n%s", stdout)
	}

	if strings.Contains(env.readFile(env.manifestPath()), "alpha") {
		t.Fatal("dry-run wrote the manifest")
	}

	_, err := os.Stat(env.lockPath())

	if !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the lock")
	}

	entries, err := os.ReadDir(env.skillsDir())

	if err == nil && len(entries) > 0 {
		t.Fatalf("dry-run installed skills: %v", entries)
	}
}

func TestAddHostedZipDownload(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	server := serveZip(t, map[string]string{
		"skills/alpha/SKILL.md": "---\nname: alpha\ndescription: alpha skill\n---\nA\n",
		"skills/beta/SKILL.md":  "---\nname: beta\ndescription: beta skill\n---\nB\n",
	})

	env.mustRun("init")
	env.mustRun("add", server.URL+"/bundle.zip")

	for _, name := range []string{"alpha", "beta"} {
		if !env.installed(name) {
			t.Fatalf("%s not installed", name)
		}
	}

	env.mustRun("check")
}

func TestAddHostedRawSkillMarkdown(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	server := serveRaw(t, "---\nname: raw-skill\ndescription: raw hosted skill\n---\n# Raw\n")

	env.mustRun("init")
	env.mustRun("add", server.URL+"/SKILL.md")

	if !env.installed("raw-skill") {
		t.Fatal("raw-skill not installed")
	}

	got := env.readFile(filepath.Join(env.skillsDir(), "raw-skill", "SKILL.md"))

	if !strings.Contains(got, "name: raw-skill") {
		t.Fatalf("installed content mismatch:\n%s", got)
	}
}

func TestAddHostedArchiveNotFound(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))

	t.Cleanup(server.Close)

	env.mustRun("init")
	env.mustFail("add", server.URL+"/bundle.zip")
}

func TestAddGlobSelection(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := t.TempDir()
	env.writeSkill(src, "org-alpha", "")
	env.writeSkill(src, "org-beta", "")
	env.writeSkill(src, "other", "")

	env.mustRun("init")
	env.mustRun("add", src, "--skill", "org-*")

	for _, name := range []string{"org-alpha", "org-beta"} {
		if !env.installed(name) {
			t.Fatalf("%s not installed", name)
		}
	}

	if env.installed("other") {
		t.Fatal("glob org-* installed a non-matching skill")
	}
}

func TestAddGlobNoMatchFails(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := t.TempDir()
	env.writeSkill(src, "alpha", "")

	env.mustRun("init")

	_, stderr := env.mustFail("add", src, "--skill", "zzz*")
	if !strings.Contains(stderr, "no skill matches") {
		t.Fatalf("unexpected error output:\n%s", stderr)
	}
}

func TestAddConflictingNameRequiresForce(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	first := env.writeSkill(t.TempDir(), "my-skill", "")
	second := env.writeSkill(t.TempDir(), "my-skill", "---\nname: my-skill\ndescription: other\n---\nOther\n")

	env.mustRun("init")
	env.mustRun("add", first)

	_, stderr := env.mustFail("add", second)
	if !strings.Contains(stderr, "already in manifest") {
		t.Fatalf("expected duplicate entry error, got:\n%s", stderr)
	}

	env.mustRun("add", second, "--force")

	manifest := env.readFile(env.manifestPath())
	if !strings.Contains(manifest, second) {
		t.Fatalf("--force did not overwrite the source:\n%s", manifest)
	}
}

func TestSameSourceDifferentRefsRoundtrip(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	repo := t.TempDir()
	env.writeSkill(filepath.Join(repo, "skills"), "alpha", "")
	env.writeSkill(filepath.Join(repo, "skills"), "beta", "")

	commit := env.gitRepo(repo)
	tagCommit := gitCommit(t, repo)

	commit("second")

	mainCommit := gitCommit(t, repo)

	out, err := exec.CommandContext(context.Background(), "git", "-C", repo, "tag", "v1.0.0", tagCommit).CombinedOutput()
	if err != nil {
		t.Fatalf("git tag: %v: %s", err, out)
	}

	env.mustRun("init")
	env.mustRun("add", "file://"+repo+"#main", "--skill", "alpha")
	env.mustRun("add", "file://"+repo+"#v1.0.0", "--skill", "beta")

	// Before the fix, both entries merged into one source group on save and
	// one of the refs was dropped.
	manifest := env.readFile(env.manifestPath())

	if !strings.Contains(manifest, "main") || !strings.Contains(manifest, "v1.0.0") {
		t.Fatalf("manifest lost a ref when merging source groups:\n%s", manifest)
	}

	// Roundtrip: copy the manifest into a fresh environment and reinstall;
	// each skill must resolve at its own ref.
	otherEnv := newEnv(t)

	err = os.MkdirAll(filepath.Dir(otherEnv.manifestPath()), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(otherEnv.manifestPath(), []byte(manifest), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	otherEnv.mustRun("install")

	lock := otherEnv.readFile(otherEnv.lockPath())

	for _, short := range []string{mainCommit[:7], tagCommit[:7]} {
		if !strings.Contains(lock, short) {
			t.Fatalf("lock does not pin commit %s:\n%s", short, lock)
		}
	}
}

func TestAddSkillNameThatSanitizesToEmptyFails(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	src := t.TempDir()
	env.writeSkill(src, "good-skill", "")
	env.writeSkill(src, "bad", "---\nname: !!!\ndescription: bad name\n---\nBad\n")

	env.mustRun("init")
	env.mustRun("add", filepath.Join(src, "good-skill"))

	env.mustFail("add", filepath.Join(src, "bad"))

	// The failed add must not touch the existing installation.
	if !env.installed("good-skill") {
		t.Fatal("existing skill was removed by the failed add")
	}

	_, err := os.Lstat(env.linkPath("good-skill"))
	if err != nil {
		t.Fatal("existing link was removed by the failed add")
	}
}

// gitCommit returns the full commit SHA of HEAD in repo.
func gitCommit(t *testing.T, repo string) string {
	t.Helper()

	out, err := exec.CommandContext(
		context.Background(), "git", "-C", repo, "rev-parse", "HEAD",
	).Output()
	if err != nil {
		t.Fatal(err)
	}

	return strings.TrimSpace(string(out))
}

// jsonRow mirrors the --json list output.
type jsonRow struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
	Status string `json:"status"`
}

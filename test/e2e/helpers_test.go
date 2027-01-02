// Package e2e exercises the skl binary end to end: every test runs the real
// CLI as a subprocess against an isolated HOME and CLAUDE_CONFIG_DIR, so no
// test touches the developer's actual ~/.agents or ~/.claude directories.
// Everything runs offline: git sources point at local repositories and
// hosted artifacts are served by httptest servers.
package e2e

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

//nolint:gochecknoglobals // set once in TestMain before any test reads it.
var sklBin string

func TestMain(m *testing.M) {
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "locate repo root:", err)
		os.Exit(1)
	}

	bin, err := buildBinary(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "build skl:", err)
		os.Exit(1)
	}

	sklBin = bin

	code := m.Run()

	_ = os.Remove(bin)

	os.Exit(code)
}

func repoRoot() (string, error) {
	// Tests run with the working directory set to the test/e2e package directory.
	rel, err := filepath.Abs("../..")
	if err != nil {
		return "", fmt.Errorf("abs repo root: %w", err)
	}

	return rel, nil
}

func buildBinary(root string) (string, error) {
	bin, err := os.CreateTemp("", "skl-e2e-*")
	if err != nil {
		return "", fmt.Errorf("create temp binary path: %w", err)
	}

	_ = bin.Close()

	cmd := exec.CommandContext( //nolint:gosec // build the repo's own CLI to a temp path.
		context.Background(), "go", "build", "-o", bin.Name(), "./cmd/skl",
	)
	cmd.Dir = root
	cmd.Stderr = os.Stderr

	err = cmd.Run()
	if err != nil {
		return "", fmt.Errorf("build skl binary: %w", err)
	}

	return bin.Name(), nil
}

// env is an isolated installation context for one test.
type env struct {
	t      *testing.T
	root   string
	home   string
	claude string
}

func newEnv(t *testing.T) *env {
	t.Helper()

	root := t.TempDir()

	testEnv := &env{
		t:      t,
		root:   root,
		home:   filepath.Join(root, "home"),
		claude: filepath.Join(root, "claude"),
	}

	for _, dir := range []string{testEnv.home, testEnv.claude} {
		err := os.MkdirAll(dir, 0o755)
		if err != nil {
			t.Fatal(err)
		}
	}

	return testEnv
}

// run executes skl with the isolated environment.
func (e *env) run(args ...string) (string, string, error) {
	cmd := exec.CommandContext(context.Background(), sklBin, args...)

	cmd.Env = append(os.Environ(), "HOME="+e.home, "CLAUDE_CONFIG_DIR="+e.claude)
	cmd.Dir = e.root

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	return stdout.String(), stderr.String(), err
}

// mustRun executes skl and fails the test on a non-zero exit.
func (e *env) mustRun(args ...string) string {
	e.t.Helper()

	stdout, stderr, err := e.run(args...)
	if err != nil {
		e.t.Fatalf("skl %s: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, stdout, stderr)
	}

	return stdout
}

// mustFail executes skl and fails the test on a zero exit.
func (e *env) mustFail(args ...string) (string, string) {
	e.t.Helper()

	stdout, stderr, err := e.run(args...)
	if err == nil {
		e.t.Fatalf("skl %s: expected failure, got success\nstdout:\n%s", strings.Join(args, " "), stdout)
	}

	return stdout, stderr
}

func (e *env) manifestPath() string { return filepath.Join(e.home, ".agents", "skills.yaml") }
func (e *env) lockPath() string     { return filepath.Join(e.home, ".agents", "skills.lock") }
func (e *env) skillsDir() string    { return filepath.Join(e.home, ".agents", "skills") }

func (e *env) linkPath(name string) string {
	return filepath.Join(e.claude, "skills", name)
}

func (e *env) readFile(path string) string {
	e.t.Helper()

	content, err := os.ReadFile(path)
	if err != nil {
		e.t.Fatal(err)
	}

	return string(content)
}

func (e *env) installed(name string) bool {
	e.t.Helper()

	info, err := os.Stat(filepath.Join(e.skillsDir(), name))

	return err == nil && info.IsDir()
}

// writeSkill creates a local skill directory with a valid SKILL.md.
func (e *env) writeSkill(parent, name, markdown string) string {
	e.t.Helper()

	dir := filepath.Join(parent, name)

	err := os.MkdirAll(dir, 0o755)
	if err != nil {
		e.t.Fatal(err)
	}

	if markdown == "" {
		markdown = fmt.Sprintf("---\nname: %s\ndescription: %s skill\n---\n# %s\n", name, name, name)
	}

	err = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(markdown), 0o600)
	if err != nil {
		e.t.Fatal(err)
	}

	return dir
}

// gitRepo initializes a git repository at dir with an initial commit and
// returns a function to commit more changes.
func (e *env) gitRepo(dir string) func(message string) {
	e.t.Helper()

	run := func(args ...string) {
		e.t.Helper()

		full := append([]string{
			"-c", "commit.gpgsign=false",
			"-c", "user.email=skl@e2e.test",
			"-c", "user.name=skl",
			"-C", dir,
		}, args...)

		cmd := exec.CommandContext(context.Background(), "git", full...)

		out, err := cmd.CombinedOutput()
		if err != nil {
			e.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}

	run("init", "-q", "-b", "main")
	run("add", ".")
	run("commit", "-qm", "initial")

	return func(message string) {
		run("commit", "-qm", message, "--allow-empty")
	}
}

// serveZip serves a zip archive of the given files under a single top-level
// "bundle/" directory, mirroring GitHub archive downloads.
func serveZip(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()

	var buf bytes.Buffer

	zipWriter := zip.NewWriter(&buf)

	for name, content := range files {
		w, err := zipWriter.Create("bundle/" + name)
		if err != nil {
			t.Fatal(err)
		}

		_, err = io.WriteString(w, content)
		if err != nil {
			t.Fatal(err)
		}
	}

	err := zipWriter.Close()
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(buf.Bytes())
	}))

	t.Cleanup(server.Close)

	return server
}

// serveRaw serves a single raw file body (e.g. a hosted SKILL.md).
func serveRaw(t *testing.T, body string) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = w.Write([]byte(body))
	}))

	t.Cleanup(server.Close)

	return server
}

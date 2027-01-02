package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	gitTimeout       = 10 * time.Minute
	flagQuiet        = "--quiet"
	flagDepthShallow = "1"
	maxArchiveBytes  = 100 << 20 // download size cap
	maxUnpackedBytes = 50 << 20  // vercel-labs/skills parity
	maxArchiveFiles  = 1000
	stderrLinesKept  = 3
)

var (
	errNotDirectory = errors.New("local source is not a directory")
	errSourceType   = errors.New("unsupported source type")
	errDownload     = errors.New("download failed")
	errArchiveFmt   = errors.New("unsupported archive format")
)

// Prepare materializes a parsed source into a directory and returns it along
// with a cleanup function. Local sources are returned in place with a no-op
// cleanup; git sources are cloned into a temporary directory; download
// sources are fetched and extracted into a temporary directory.
func Prepare(ctx context.Context, parsed Parsed) (string, func(), error) {
	switch parsed.Type {
	case TypeLocal:
		return prepareLocal(parsed)
	case TypeGitHub, TypeGitLab, TypeGit:
		return prepareGit(ctx, parsed)
	case TypeDownload:
		return prepareDownload(ctx, parsed)
	default:
		return "", func() {}, fmt.Errorf("%w: %q", errSourceType, parsed.Type)
	}
}

// httpClient is used for hosted-artifact downloads. It carries an explicit
// timeout so a stalled server fails instead of hanging forever.
//
//nolint:gochecknoglobals // one shared client reuses keep-alive connections
var httpClient = &http.Client{Timeout: gitTimeout}

func prepareLocal(parsed Parsed) (string, func(), error) {
	info, err := os.Stat(parsed.URL)
	if err != nil {
		return "", func() {}, fmt.Errorf("local source %s: %w", parsed.URL, err)
	}

	if !info.IsDir() {
		return "", func() {}, fmt.Errorf("%w: %s", errNotDirectory, parsed.URL)
	}

	return parsed.URL, func() {}, nil
}

func prepareGit(ctx context.Context, parsed Parsed) (string, func(), error) {
	tmp, err := os.MkdirTemp("", "skl-src-")
	if err != nil {
		return "", func() {}, fmt.Errorf("create temp directory: %w", err)
	}

	cleanup := func() { _ = os.RemoveAll(tmp) }

	if parsed.Ref != "" && IsCommitSha(parsed.Ref) {
		err = fetchCommit(ctx, parsed.URL, parsed.Ref, tmp)
		if err != nil {
			cleanup()

			return "", func() {}, err
		}

		return tmp, cleanup, nil
	}

	err = clone(ctx, parsed.URL, parsed.Ref, tmp)
	if err != nil {
		cleanup()

		return "", func() {}, err
	}

	return tmp, cleanup, nil
}

func clone(ctx context.Context, repoURL, ref, dir string) error {
	shallow := []string{"clone", flagQuiet, "--depth", flagDepthShallow}

	if ref != "" {
		shallow = append(shallow, "--branch", ref)
	}

	shallow = append(shallow, "--", repoURL, dir)

	_, err := runGit(ctx, shallow)
	if err == nil {
		return nil
	}

	if ref == "" {
		return fmt.Errorf("clone %s: %w", repoURL, err)
	}

	// The shallow checkout can fail when ref is unreachable from a shallow
	// fetch (e.g. an old tag or a short SHA); retry with a full clone.

	_ = os.RemoveAll(dir)

	full := []string{"clone", flagQuiet, "--", repoURL, dir}

	_, err = runGit(ctx, full)
	if err != nil {
		return fmt.Errorf("clone %s: %w", repoURL, err)
	}

	_, err = runGit(ctx, []string{"-C", dir, "checkout", flagQuiet, "--detach", ref})
	if err != nil {
		return fmt.Errorf("ref %q not found in %s: %w", ref, repoURL, err)
	}

	return nil
}

func fetchCommit(ctx context.Context, repoURL, sha, dir string) error {
	_, err := runGit(ctx, []string{"init", flagQuiet, dir})
	if err != nil {
		return fmt.Errorf("init %s: %w", dir, err)
	}

	_, err = runGit(ctx, []string{"-C", dir, "remote", "add", "origin", "--", repoURL})
	if err != nil {
		return fmt.Errorf("add remote %s: %w", repoURL, err)
	}

	_, err = runGit(ctx, []string{"-C", dir, "fetch", flagQuiet, "--depth", flagDepthShallow, "origin", sha})
	if err != nil {
		return fmt.Errorf("fetch %s from %s: %w", sha, repoURL, err)
	}

	_, err = runGit(ctx, []string{"-C", dir, "checkout", flagQuiet, "--detach", "FETCH_HEAD"})
	if err != nil {
		return fmt.Errorf("checkout %s from %s: %w", sha, repoURL, err)
	}

	return nil
}

// ResolveCommit returns the HEAD commit of a git working tree.
func ResolveCommit(ctx context.Context, dir string) (string, error) {
	out, err := runGit(ctx, []string{"-C", dir, "rev-parse", "HEAD"})
	if err != nil {
		return "", fmt.Errorf("resolve commit in %s: %w", dir, err)
	}

	return strings.TrimSpace(out), nil
}

func runGit(ctx context.Context, args []string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "git", args...)

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout

	cmd.Stderr = &stderr

	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")

	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())

		if msg == "" {
			return "", fmt.Errorf("run git %s: %w", args[0], err)
		}

		return "", fmt.Errorf("%w: %s", err, firstLines(msg, stderrLinesKept))
	}

	return stdout.String(), nil
}

func firstLines(text string, count int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > count {
		lines = lines[:count]
	}

	return strings.Join(lines, "; ")
}

func prepareDownload(ctx context.Context, parsed Parsed) (string, func(), error) {
	tmp, err := os.MkdirTemp("", "skl-dl-")
	if err != nil {
		return "", func() {}, fmt.Errorf("create temp directory: %w", err)
	}

	cleanup := func() { _ = os.RemoveAll(tmp) }

	err = downloadAndExtract(ctx, parsed, tmp)
	if err != nil {
		cleanup()

		return "", func() {}, err
	}

	return stripSingleRoot(tmp), cleanup, nil
}

func downloadAndExtract(ctx context.Context, parsed Parsed, dir string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.URL, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", parsed.URL, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: %s (%s)", errDownload, resp.Status, parsed.URL)
	}

	format := archiveFormat(parsed.URL, resp.Header.Get("Content-Type"))
	switch format {
	case "zip":
		err = extractZip(resp.Body, resp.ContentLength, dir)
	case "tar":
		err = extractTar(resp.Body, dir)
	case "raw":
		err = writeRawSkill(resp.Body, resp.ContentLength, dir)
	default:
		err = fmt.Errorf("%w: %s", errArchiveFmt, parsed.URL)
	}

	if err != nil {
		return err
	}

	return nil
}

func archiveFormat(rawURL, contentType string) string {
	parsed, err := url.Parse(rawURL)

	archivePath := ""
	if err == nil {
		archivePath = strings.ToLower(parsed.Path)
	}

	switch {
	case strings.HasSuffix(archivePath, ".zip"):
		return "zip"
	case strings.HasSuffix(archivePath, ".tar.gz"), strings.HasSuffix(archivePath, ".tgz"),
		strings.HasSuffix(archivePath, ".tar"):
		return "tar"
	case strings.HasSuffix(archivePath, ".md"), strings.Contains(strings.ToLower(contentType), "markdown"):
		return "raw"
	case strings.Contains(contentType, "zip"):
		return "zip"
	case strings.Contains(contentType, "gzip"), strings.Contains(contentType, "tar"):
		return "tar"
	default:
		return ""
	}
}

// stripSingleRoot removes a single top-level directory (as produced by
// GitHub/GitLab archive downloads) by moving its children into dir.
func stripSingleRoot(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return dir
	}

	inner := filepath.Join(dir, entries[0].Name())

	children, err := os.ReadDir(inner)
	if err != nil {
		return dir
	}

	for _, child := range children {
		err := os.Rename(filepath.Join(inner, child.Name()), filepath.Join(dir, child.Name()))
		if err != nil {
			return dir
		}
	}

	err = os.Remove(inner)
	if err != nil {
		return dir
	}

	return dir
}

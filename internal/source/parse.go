// Package source parses skill source references and fetches them onto disk.
//
// The parser follows the source formats of vercel-labs/skills: local paths,
// GitHub/GitLab shorthands and web URLs, git@ SSH URLs (including /tree/
// paths), hosted archive URLs, and generic git URLs. Fragments carry
// #ref and #ref@skill selectors.
package source

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Type is the resolved source kind.
type Type string

const (
	TypeGitHub   Type = "github"
	TypeGitLab   Type = "gitlab"
	TypeGit      Type = "git"
	TypeLocal    Type = "local"
	TypeDownload Type = "download"
)

const (
	minRepoSegments  = 2
	gitlabTreeOffset = 2
)

var (
	errUnsafeSubpath = errors.New("unsafe subpath")
	errInvalidRepo   = errors.New("invalid repository")
)

// Parsed is a parsed source reference.
type Parsed struct {
	Type Type
	// URL is the clone/download URL, or the local path for TypeLocal.
	URL string
	// Ref is an optional branch, tag, or commit pin.
	Ref string
	// Subpath restricts discovery to a subdirectory.
	Subpath string
	// SkillFilter selects one skill by name.
	SkillFilter string
	// LocalPath records local sources as written by the user.
	LocalPath string
}

// String renders the source back to a canonical form.
func (parsed Parsed) String() string {
	rendered := parsed.URL
	if parsed.Ref != "" {
		rendered += "#" + parsed.Ref
	}

	if parsed.SkillFilter != "" {
		rendered += "@" + parsed.SkillFilter
	}

	return rendered
}

// Display renders the source for a manifest: shorthands stay shorthand,
// everything else uses its URL or path.
func (parsed Parsed) Display() string {
	switch parsed.Type {
	case TypeGitHub:
		return shorthand(parsed.URL, "https://github.com/")
	case TypeGitLab:
		return shorthand(parsed.URL, "https://gitlab.com/")
	case TypeGit:
		return gitDisplay(parsed.URL)
	case TypeLocal, TypeDownload:
		return parsed.URL
	default:
		return parsed.URL
	}
}

func gitDisplay(rawURL string) string {
	short := shorthand(rawURL, "https://github.com/")
	if short != rawURL {
		return short
	}

	return rawURL
}

func shorthand(rawURL, prefix string) string {
	rest, ok := strings.CutPrefix(rawURL, prefix)
	if !ok {
		return rawURL
	}

	return strings.TrimSuffix(rest, ".git")
}

// githubFullName matches a GitHub owner/repo pair.
var githubFullName = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

// versionPin matches semver tags (v1.2, 1.2.3-beta) and full commit SHAs;
// shorter values after @ are treated as skill names.
var versionPin = regexp.MustCompile(`^v?\d+(?:\.\d+)+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

var commitSha = regexp.MustCompile(`^[0-9a-f]{40}$`)

// IsCommitSha reports whether ref is a full 40-hex commit SHA.
func IsCommitSha(ref string) bool { return commitSha.MatchString(ref) }

// IsGitType reports whether the source is cloned and pinned to a commit
// (git, GitHub or GitLab), as opposed to a local path or a downloaded
// artifact.
func IsGitType(srcType Type) bool {
	return srcType == TypeGit || srcType == TypeGitHub || srcType == TypeGitLab
}

type webURL struct {
	origin   string
	host     string
	hostname string
	segments []string
}

var webURLPattern = regexp.MustCompile(`^(?:(https?)://)?([^/?#]*)([^?#]*)`)

func splitWebURL(input string, requireScheme bool) *webURL {
	matches := webURLPattern.FindStringSubmatch(input)
	if matches == nil {
		return nil
	}

	authority, rawPath := matches[2], matches[3]
	if authority == "" || (requireScheme && matches[1] == "") {
		return nil
	}

	host := strings.ToLower(stripUserinfo(authority))
	origin := webOrigin(matches[1], authority)

	return &webURL{
		origin:   origin,
		host:     host,
		hostname: strings.TrimSuffix(host, portSuffix(host)),
		segments: strings.FieldsFunc(rawPath, func(r rune) bool { return r == '/' }),
	}
}

func stripUserinfo(authority string) string {
	host := authority
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}

	return host
}

func webOrigin(scheme, authority string) string {
	if scheme == "" {
		return "https://" + authority
	}

	return strings.ToLower(scheme) + "://" + authority
}

func portSuffix(host string) string {
	if idx := strings.LastIndex(host, ":"); idx >= 0 {
		return host[idx:]
	}

	return ""
}

func hostIs(host, want string) bool {
	return host == want || host == "www."+want
}

// onHost reports whether the input points at host (or www.host).
func onHost(input, host string) *webURL {
	parsed := splitWebURL(input, false)
	if parsed == nil || !hostIs(parsed.hostname, host) {
		return nil
	}

	return parsed
}

func isLocalPath(input string) bool {
	if filepath.IsAbs(input) {
		return true
	}

	if strings.HasPrefix(input, "~") {
		return true
	}

	return strings.HasPrefix(input, "./") || strings.HasPrefix(input, "../") ||
		input == "." || input == ".."
}

// parseFragmentRef splits a trailing #ref or #ref@skill from git-like inputs
// and GitHub shorthands.
func parseFragmentRef(input string) (string, string, string) {
	rest, fragment, found := strings.Cut(input, "#")
	if !found || fragment == "" || !acceptsFragment(rest) {
		return input, "", ""
	}

	ref, skillFilter, hasSkill := strings.Cut(fragment, "@")
	if hasSkill {
		return rest, decodePercent(ref), decodePercent(skillFilter)
	}

	return rest, decodePercent(ref), ""
}

// acceptsFragment reports whether a # fragment on this input can only mean a
// ref selector: git-like sources and bare shorthands.
func acceptsFragment(input string) bool {
	if looksLikeGitSource(input) {
		return true
	}

	// owner/repo shorthand: no scheme, no colon, exactly one slash before
	// the fragment.
	if strings.ContainsAny(input, ":") || strings.HasPrefix(input, "/") || strings.HasPrefix(input, ".") {
		return false
	}

	slash := strings.Index(input, "/")

	return slash > 0 && slash < len(input)-1 && !strings.Contains(input[slash+1:], "/")
}

var gitLikePrefix = regexp.MustCompile(`^(?:github:|gitlab:|git@|ssh://|git://|file://|https?://.+\.git(?:$|[/?]))`)

var (
	githubWebPath = regexp.MustCompile(`^/[^/]+/[^/]+(?:\.git)?(?:/tree/[^/]+(?:/.*)?)?/?$`)
	gitlabWebPath = regexp.MustCompile(`^/.+?/[^/]+(?:\.git)?(?:/-/tree/[^/]+(?:/.*)?)?/?$`)
)

func looksLikeGitSource(input string) bool {
	if gitLikePrefix.MatchString(input) {
		return true
	}

	// scp-like SSH with any user, e.g. org-123@github.com:owner/repo.git.
	if scpLike.MatchString(input) {
		return true
	}

	if !strings.HasPrefix(input, "http://") && !strings.HasPrefix(input, "https://") {
		return false
	}

	parsed, err := url.Parse(input)
	if err != nil {
		return false
	}

	if hostIs(parsed.Hostname(), "github.com") {
		return githubWebPath.MatchString(parsed.Path)
	}

	if hostIs(parsed.Hostname(), "gitlab.com") {
		return gitlabWebPath.MatchString(parsed.Path)
	}

	return false
}

var scpLike = regexp.MustCompile(`^[^@/:]+@[^/:]+:`)

func decodePercent(value string) string {
	decoded, err := url.PathUnescape(value)
	if err != nil {
		return value
	}

	return decoded
}

func encodePercent(value string) string {
	return url.PathEscape(value)
}

func sanitizeSubpath(subpath string) (string, error) {
	normalized := strings.ReplaceAll(subpath, `\`, "/")

	for part := range strings.SplitSeq(normalized, "/") {
		if part == ".." {
			return "", fmt.Errorf("%w: %q", errUnsafeSubpath, subpath)
		}
	}

	return subpath, nil
}

func buildParsed(srcType Type, rawURL, ref, subpath, skillFilter string) (Parsed, error) {
	parsed := Parsed{Type: srcType, URL: rawURL}

	if subpath != "" {
		clean, err := sanitizeSubpath(subpath)
		if err != nil {
			return Parsed{}, err
		}

		parsed.Subpath = clean
	}

	if ref != "" {
		parsed.Ref = decodePercent(ref)
	}

	if skillFilter != "" {
		parsed.SkillFilter = decodePercent(skillFilter)
	}

	return parsed, nil
}

var hostPrefix = regexp.MustCompile(`^(github|gitlab):(.+)$`)

// Parse parses a source reference.
func Parse(input string) (Parsed, error) {
	if isLocalPath(input) {
		return localParsed(input)
	}

	rest, fragmentRef, fragmentSkill := parseFragmentRef(input)

	if expanded, ok := expandHostPrefix(rest, fragmentRef, fragmentSkill); ok {
		return Parse(expanded)
	}

	parsed, ok, err := parseRemote(rest, fragmentRef, fragmentSkill)
	switch {
	case err != nil:
		return Parsed{}, err
	case ok:
		return parsed, nil
	}

	return buildParsed(TypeGit, rest, fragmentRef, "", fragmentSkill)
}

// expandHostPrefix rewrites github:/gitlab: shorthands into full URLs and
// re-attaches any parsed fragment.
func expandHostPrefix(input, fragmentRef, fragmentSkill string) (string, bool) {
	matches := hostPrefix.FindStringSubmatch(input)
	if matches == nil {
		return "", false
	}

	host := "github.com"
	if matches[1] == "gitlab" {
		host = "gitlab.com"
	}

	expanded := "https://" + host + "/" + matches[2]

	if fragmentRef != "" || fragmentSkill != "" {
		fragment := "#" + encodePercent(fragmentRef)
		if fragmentSkill != "" {
			fragment += "@" + encodePercent(fragmentSkill)
		}

		expanded += fragment
	}

	return expanded, true
}

// parseRemote resolves non-local, non-prefixed inputs: hosted artifacts, SSH
// tree URLs, GitHub/GitLab web URLs, and GitHub shorthands.
func parseRemote(input, fragmentRef, fragmentSkill string) (Parsed, bool, error) {
	if hostedArtifactRe.MatchString(input) {
		parsed, err := buildParsed(TypeDownload, input, fragmentRef, "", fragmentSkill)

		return parsed, true, err
	}

	if genericArchiveRe.MatchString(input) || rawSkillRe.MatchString(input) {
		parsed, err := buildParsed(TypeDownload, input, fragmentRef, "", fragmentSkill)

		return parsed, true, err
	}

	if parsed, ok := parseSSHTree(input, fragmentSkill); ok {
		return parsed, true, nil
	}

	webParsed, webOK, webErr := parseWebURL(input, fragmentRef, fragmentSkill)
	if webOK || webErr != nil {
		return webParsed, webOK, webErr
	}

	return parseShorthand(input, fragmentRef, fragmentSkill)
}

func parseWebURL(input, fragmentRef, fragmentSkill string) (Parsed, bool, error) {
	parsed, ok, err := parseGitHubWeb(input, fragmentRef, fragmentSkill)
	if ok || err != nil {
		return parsed, ok, err
	}

	return parseGitLabWeb(input, fragmentRef, fragmentSkill)
}

func parseGitHubWeb(input, fragmentRef, fragmentSkill string) (Parsed, bool, error) {
	parsedURL := onHost(input, "github.com")
	if parsedURL == nil {
		return Parsed{}, false, nil
	}

	result, ok, err := parseRepoWebURL(parsedURL, "https://github.com", fragmentRef, fragmentSkill)
	if !ok || err != nil {
		return Parsed{}, ok, err
	}

	return result, true, nil
}

func parseGitLabWeb(input, fragmentRef, fragmentSkill string) (Parsed, bool, error) {
	parsedURL := onHost(input, "gitlab.com")
	if parsedURL == nil {
		return Parsed{}, false, nil
	}

	result, ok, err := parseGitLabWebURL(parsedURL, fragmentRef, fragmentSkill)
	if !ok || err != nil {
		return Parsed{}, ok, err
	}

	return result, true, nil
}

var (
	shorthandWithPin = regexp.MustCompile(`^([^/]+)/([^/@]+?)(?:\.git)?@(.+)$`)
	shorthandPlain   = regexp.MustCompile(`^([^/]+)/([^/]+?)(?:\.git)?(?:/(.+?))?/?$`)
)

// parseShorthand matches owner/repo forms: owner/repo, owner/repo@skill,
// owner/repo@v1.2.3, owner/repo/subpath — no scheme, colon, or leading path.
func parseShorthand(input, fragmentRef, fragmentSkill string) (Parsed, bool, error) {
	if strings.Contains(input, ":") || strings.HasPrefix(input, "/") || strings.HasPrefix(input, ".") {
		return Parsed{}, false, nil
	}

	host := githubHost()

	if matches := shorthandWithPin.FindStringSubmatch(input); matches != nil {
		parsed, err := parseShorthandPin(host, matches, fragmentRef, fragmentSkill)

		return parsed, true, err
	}

	matches := shorthandPlain.FindStringSubmatch(input)
	if matches == nil {
		return Parsed{}, false, nil
	}

	repo := matches[1] + "/" + matches[2]
	if !githubFullName.MatchString(repo) {
		return Parsed{}, true, fmt.Errorf("%w: %q", errInvalidRepo, repo)
	}

	rawURL := fmt.Sprintf("https://%s/%s.git", host, repo)
	parsed, err := buildParsed(TypeGit, rawURL, fragmentRef, matches[3], fragmentSkill)

	return parsed, true, err
}

func parseShorthandPin(host string, matches []string, fragmentRef, fragmentSkill string) (Parsed, error) {
	rawURL := fmt.Sprintf("https://%s/%s/%s.git", host, matches[1], matches[2])
	pin := matches[3]

	if fragmentRef == "" && fragmentSkill == "" && (versionPin.MatchString(pin) || commitSha.MatchString(pin)) {
		return buildParsed(TypeGit, rawURL, pin, "", "")
	}

	filter := fragmentSkill
	if filter == "" {
		filter = pin
	}

	return buildParsed(TypeGit, rawURL, fragmentRef, "", filter)
}

// hostedArtifactRe matches raw files and release archives that should be
// downloaded instead of cloned: raw.githubusercontent.com, codeload,
// /archive/, /raw/, /releases/download/, and GitLab /-/archive|raw/.
var hostedArtifactRe = regexp.MustCompile(
	`^https?://(?:raw\.githubusercontent\.com|codeload\.github\.com|objects\.githubusercontent\.com)/` +
		`|^https?://(?:www\.)?github\.com/[^/]+/[^/]+/(?:archive/|raw/|releases/(?:download/|latest/download/))` +
		`|^https?://(?:www\.)?gitlab\.com/.+/-/(?:archive|raw)/`)

// genericArchiveRe matches archive URLs served by arbitrary hosts; those are
// downloaded and unpacked instead of cloned.
var genericArchiveRe = regexp.MustCompile(`(?i)\.(?:zip|tar\.gz|tgz|tar)(?:\?.*)?$`)

// rawSkillRe matches a raw SKILL.md file served by any host.
var rawSkillRe = regexp.MustCompile(`(?i)(?:^|/)SKILL\.md(?:\?.*)?$`)

var sshTreeRe = regexp.MustCompile(`^git@([^:]+):([^/]+)/([^/]+?)(?:\.git)?/tree/([^/].*)$`)

func parseSSHTree(input string, fragmentSkill string) (Parsed, bool) {
	matches := sshTreeRe.FindStringSubmatch(input)
	if matches == nil {
		return Parsed{}, false
	}

	ref, subpath := treeRefAndSubpath(matches[4])

	cloneURL := fmt.Sprintf("git@%s:%s/%s.git", matches[1], matches[2], matches[3])

	parsed, err := buildParsed(TypeGit, cloneURL, ref, subpath, fragmentSkill)
	if err != nil {
		return Parsed{}, false
	}

	return parsed, true
}

func treeRefAndSubpath(rest string) (string, string) {
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '/' })
	if len(parts) == 0 {
		return "", ""
	}

	ref := decodePercent(parts[0])
	subpath := ""

	if len(parts) > 1 {
		subpath = strings.Join(parts[1:], "/")
	}

	return ref, subpath
}

func parseRepoWebURL(parsedURL *webURL, origin, fragmentRef, fragmentSkill string) (Parsed, bool, error) {
	if len(parsedURL.segments) < minRepoSegments {
		return Parsed{}, false, nil
	}

	owner := parsedURL.segments[0]
	repo := strings.TrimSuffix(parsedURL.segments[1], ".git")

	if owner == "" || repo == "" || !githubFullName.MatchString(owner+"/"+repo) {
		return Parsed{}, false, nil
	}

	ref, subpath := webTreeRef(parsedURL.segments, "tree")
	if ref == "" {
		ref = fragmentRef
	}

	parsed, err := buildParsed(TypeGitHub, fmt.Sprintf("%s/%s/%s.git", origin, owner, repo), ref, subpath, fragmentSkill)
	if err != nil {
		return Parsed{}, false, err
	}

	return parsed, true, nil
}

// webTreeRef extracts ref and subpath from /tree/<ref>/<subpath> segments
// following the marker segment.
func webTreeRef(segments []string, marker string) (string, string) {
	if len(segments) <= minRepoSegments || segments[minRepoSegments] != marker || len(segments) <= minRepoSegments+1 {
		return "", ""
	}

	return treeRefAndSubpath(strings.Join(segments[minRepoSegments+1:], "/"))
}

func parseGitLabWebURL(parsedURL *webURL, fragmentRef, fragmentSkill string) (Parsed, bool, error) {
	dash := slices.Index(parsedURL.segments, "-")

	repoSegments, treeSegments := splitGitLabSegments(parsedURL.segments, dash)
	if repoSegments == nil {
		return Parsed{}, false, nil
	}

	if len(repoSegments) < minRepoSegments {
		return Parsed{}, false, nil
	}

	repoPath := strings.TrimSuffix(strings.Join(repoSegments, "/"), ".git")

	ref, subpath := "", ""
	if len(treeSegments) > 0 {
		ref, subpath = treeRefAndSubpath(strings.Join(treeSegments, "/"))
	}

	if ref == "" {
		ref = fragmentRef
	}

	repoURL := fmt.Sprintf("%s/%s.git", parsedURL.origin, repoPath)

	parsed, err := buildParsed(TypeGitLab, repoURL, ref, subpath, fragmentSkill)
	if err != nil {
		return Parsed{}, false, err
	}

	return parsed, true, nil
}

// splitGitLabSegments separates the repository path from an optional
// -/tree/<ref> suffix. repoSegments is nil when the URL is not a supported
// GitLab repository URL.
func splitGitLabSegments(segments []string, dash int) ([]string, []string) {
	if dash < 0 {
		return segments, nil
	}

	if dash == 0 {
		return nil, nil
	}

	isTree := dash+gitlabTreeOffset-1 < len(segments) && segments[dash+1] == "tree"
	if !isTree {
		return nil, nil
	}

	return segments[:dash], segments[dash+gitlabTreeOffset:]
}

// githubHost returns the GitHub host, honoring GH_HOST.
func githubHost() string {
	host := os.Getenv("GH_HOST")
	if host == "" {
		return "github.com"
	}

	host = strings.TrimPrefix(host, "https://")

	return strings.TrimPrefix(host, "http://")
}

func localParsed(input string) (Parsed, error) {
	expanded := input
	if strings.HasPrefix(expanded, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return Parsed{}, fmt.Errorf("expand ~: %w", err)
		}

		expanded = filepath.Join(home, strings.TrimPrefix(expanded, "~"))
	}

	abs, err := filepath.Abs(expanded)
	if err != nil {
		return Parsed{}, fmt.Errorf("resolve %s: %w", input, err)
	}

	return Parsed{Type: TypeLocal, URL: abs, LocalPath: input}, nil
}

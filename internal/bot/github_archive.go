package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const maxArchiveSize = 20 << 20

var githubPathPartRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
var githubSHARe = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

func downloadGitHubArchive(ctx context.Context, rawURL string, githubTokens ...string) ([]byte, error) {
	token := firstGitHubToken(githubTokens)
	archiveURL, err := resolveGitHubArchiveURL(ctx, rawURL, token)
	if err != nil {
		return nil, err
	}

	client := &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects while downloading archive")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") || !allowedGitHubHost(req.URL.Hostname()) ||
				(req.URL.Port() != "" && req.URL.Port() != "443") {
				return fmt.Errorf("GitHub archive redirected to an unsupported host")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "heroku-controller-bot")
	setGitHubAuthorization(req, token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GitHub archive download failed: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxArchiveSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxArchiveSize {
		return nil, fmt.Errorf("archive must be 20 MB or smaller")
	}
	return data, nil
}

func resolveGitHubArchiveURL(ctx context.Context, rawURL string, githubTokens ...string) (string, error) {
	token := firstGitHubToken(githubTokens)
	rawURL = strings.TrimRight(strings.TrimSpace(rawURL), ".,)")
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Fragment != "" {
		return "", fmt.Errorf("send a valid HTTPS GitHub repository or archive URL")
	}
	host := strings.ToLower(parsed.Hostname())
	if !allowedGitHubHost(host) || parsed.RawQuery != "" || (parsed.Port() != "" && parsed.Port() != "443") {
		return "", fmt.Errorf("only HTTPS GitHub repository and archive links are supported")
	}

	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 {
		return "", fmt.Errorf("GitHub link must include an owner and repository")
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	if !githubPathPartRe.MatchString(owner) || !githubPathPartRe.MatchString(repo) {
		return "", fmt.Errorf("invalid GitHub owner or repository name")
	}

	if host == "codeload.github.com" && len(parts) >= 5 && parts[2] == "zip" {
		if token != "" {
			ref := strings.Join(parts[3:], "/")
			return githubArchiveAPIURL(owner, repo, ref), nil
		}
		return parsed.String(), nil
	}
	if strings.HasSuffix(strings.ToLower(parsed.Path), ".zip") ||
		strings.HasSuffix(strings.ToLower(parsed.Path), ".tar.gz") ||
		strings.HasSuffix(strings.ToLower(parsed.Path), ".tgz") {
		if token != "" && host == "github.com" && len(parts) >= 4 && parts[2] == "archive" {
			ref := strings.TrimSuffix(strings.Join(parts[3:], "/"), pathExtension(parsed.Path))
			return githubArchiveAPIURL(owner, repo, ref), nil
		}
		return parsed.String(), nil
	}

	if host == "codeload.github.com" {
		return "", fmt.Errorf("codeload link must point directly to an archive file")
	}
	if len(parts) >= 4 && parts[2] == "tree" {
		ref := strings.Join(parts[3:], "/")
		if ref == "" {
			return "", fmt.Errorf("GitHub branch or tag is missing")
		}
		if token != "" {
			return githubArchiveAPIURL(owner, repo, ref), nil
		}
		if githubSHARe.MatchString(ref) {
			return fmt.Sprintf("https://codeload.github.com/%s/%s/zip/%s", owner, repo, ref), nil
		}
		return fmt.Sprintf("https://codeload.github.com/%s/%s/zip/refs/heads/%s", owner, repo, escapePath(ref)), nil
	}
	if len(parts) != 2 {
		return "", fmt.Errorf("use a GitHub repository link, branch link, or archive link")
	}

	requestURL := fmt.Sprintf("https://api.github.com/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return "", err
	}
	setGitHubAPIHeaders(req, token)
	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("could not read GitHub repository: HTTP %d", resp.StatusCode)
	}
	var repoInfo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&repoInfo); err != nil {
		return "", err
	}
	if repoInfo.DefaultBranch == "" {
		return "", fmt.Errorf("GitHub repository has no default branch")
	}
	if token != "" {
		return githubArchiveAPIURL(owner, repo, repoInfo.DefaultBranch), nil
	}
	return fmt.Sprintf("https://codeload.github.com/%s/%s/zip/refs/heads/%s", owner, repo, escapePath(repoInfo.DefaultBranch)), nil
}

func GitHubAccount(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return "", err
	}
	setGitHubAPIHeaders(req, token)
	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("GitHub rejected the token: HTTP %d", resp.StatusCode)
	}
	var user struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&user); err != nil {
		return "", err
	}
	if user.Login == "" {
		return "", fmt.Errorf("GitHub response did not include an account name")
	}
	return user.Login, nil
}

func githubLatestCommit(ctx context.Context, rawURL, token string) (string, error) {
	rawURL = strings.TrimRight(strings.TrimSpace(rawURL), ".,)")
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Fragment != "" ||
		parsed.RawQuery != "" || !allowedGitHubHost(parsed.Hostname()) ||
		(parsed.Port() != "" && parsed.Port() != "443") {
		return "", fmt.Errorf("send a valid HTTPS GitHub repository or branch URL")
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 {
		return "", fmt.Errorf("GitHub link must include an owner and repository")
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	if !githubPathPartRe.MatchString(owner) || !githubPathPartRe.MatchString(repo) {
		return "", fmt.Errorf("invalid GitHub owner or repository name")
	}
	ref := ""
	switch {
	case len(parts) == 2:
		repoURL := fmt.Sprintf("https://api.github.com/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, repoURL, nil)
		if err != nil {
			return "", err
		}
		setGitHubAPIHeaders(req, token)
		resp, err := githubHTTPClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", fmt.Errorf("could not read GitHub repository: HTTP %d", resp.StatusCode)
		}
		var repoInfo struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&repoInfo); err != nil {
			return "", err
		}
		ref = repoInfo.DefaultBranch
	case len(parts) >= 4 && parts[2] == "tree":
		ref = strings.Join(parts[3:], "/")
	case len(parts) >= 4 && parts[2] == "archive":
		ref = strings.TrimSuffix(strings.Join(parts[3:], "/"), pathExtension(parsed.Path))
	case len(parts) >= 5 && parts[2] == "zip" && strings.EqualFold(parsed.Hostname(), "codeload.github.com"):
		ref = strings.Join(parts[3:], "/")
	default:
		return "", fmt.Errorf("update checks require a GitHub repository, branch, or archive URL")
	}
	if ref == "" {
		return "", fmt.Errorf("GitHub repository has no default branch or commit reference")
	}
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/tags/")
	commitURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/commits/%s",
		url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(ref))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, commitURL, nil)
	if err != nil {
		return "", err
	}
	setGitHubAPIHeaders(req, token)
	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("could not read the latest GitHub commit: HTTP %d", resp.StatusCode)
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&commit); err != nil {
		return "", err
	}
	if !githubSHARe.MatchString(commit.SHA) {
		return "", fmt.Errorf("GitHub response did not include a valid commit SHA")
	}
	return commit.SHA, nil
}

func githubSourceAtCommit(rawURL, sha string) (string, error) {
	if !githubSHARe.MatchString(sha) {
		return "", fmt.Errorf("invalid GitHub commit SHA")
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Fragment != "" ||
		parsed.RawQuery != "" || !allowedGitHubHost(parsed.Hostname()) ||
		(parsed.Port() != "" && parsed.Port() != "443") {
		return "", fmt.Errorf("invalid GitHub source URL")
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 {
		return "", fmt.Errorf("GitHub link must include an owner and repository")
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	if !githubPathPartRe.MatchString(owner) || !githubPathPartRe.MatchString(repo) {
		return "", fmt.Errorf("invalid GitHub owner or repository name")
	}
	return fmt.Sprintf("https://github.com/%s/%s/tree/%s", owner, repo, url.PathEscape(sha)), nil
}

func githubArchiveAPIURL(owner, repo, ref string) string {
	return fmt.Sprintf("https://api.github.com/repos/%s/%s/zipball/%s", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(ref))
}

var githubHTTPClient = &http.Client{
	Timeout: 20 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if !strings.EqualFold(req.URL.Scheme, "https") ||
			!strings.EqualFold(req.URL.Hostname(), "api.github.com") ||
			(req.URL.Port() != "" && req.URL.Port() != "443") {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

func setGitHubAPIHeaders(req *http.Request, token string) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "heroku-controller-bot")
	setGitHubAuthorization(req, token)
}

func pathExtension(p string) string {
	lower := strings.ToLower(p)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return p[len(p)-len(".tar.gz"):]
	case strings.HasSuffix(lower, ".tgz"):
		return p[len(p)-len(".tgz"):]
	default:
		return p[len(p)-len(".zip"):]
	}
}

func setGitHubAuthorization(req *http.Request, token string) {
	if token != "" && strings.EqualFold(req.URL.Scheme, "https") &&
		strings.EqualFold(req.URL.Hostname(), "api.github.com") &&
		(req.URL.Port() == "" || req.URL.Port() == "443") {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

func firstGitHubToken(tokens []string) string {
	if len(tokens) == 0 {
		return ""
	}
	return strings.TrimSpace(tokens[0])
}

func escapePath(value string) string {
	parts := strings.Split(value, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func allowedGitHubHost(host string) bool {
	switch strings.ToLower(host) {
	case "github.com", "www.github.com", "api.github.com", "codeload.github.com",
		"objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	default:
		return false
	}
}

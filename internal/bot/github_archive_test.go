package bot

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"herokubot/internal/heroku"
	"herokubot/internal/telegram"
)

func TestResolveGitHubArchiveURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{
			name: "repository branch URL",
			url:  "https://github.com/acme/widget/tree/main",
			want: "https://codeload.github.com/acme/widget/zip/refs/heads/main",
		},
		{
			name: "GitHub archive URL",
			url:  "https://github.com/acme/widget/archive/refs/heads/main.zip",
			want: "https://github.com/acme/widget/archive/refs/heads/main.zip",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveGitHubArchiveURL(context.Background(), tt.url)
			if err != nil {
				t.Fatalf("resolveGitHubArchiveURL() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("resolveGitHubArchiveURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveGitHubArchiveURLRejectsOtherHosts(t *testing.T) {
	_, err := resolveGitHubArchiveURL(context.Background(), "https://example.com/archive.zip")
	if err == nil {
		t.Fatal("expected unsupported host to be rejected")
	}
}

func TestResolveGitHubArchiveURLUsesAPIForPrivateBranch(t *testing.T) {
	got, err := resolveGitHubArchiveURL(context.Background(),
		"https://github.com/acme/private-widget/tree/feature/new-ui", "github-token")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://api.github.com/repos/acme/private-widget/zipball/feature%2Fnew-ui"
	if got != want {
		t.Fatalf("resolveGitHubArchiveURL() = %q, want %q", got, want)
	}
}

func TestResolveGitHubArchiveURLPinsPublicCommitSHA(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	got, err := resolveGitHubArchiveURL(context.Background(),
		"https://github.com/acme/widget/tree/"+sha)
	if err != nil {
		t.Fatal(err)
	}
	want := "https://codeload.github.com/acme/widget/zip/" + sha
	if got != want {
		t.Fatalf("resolveGitHubArchiveURL() = %q, want %q", got, want)
	}
}

func TestGitHubAuthorizationIsRestrictedToAPIHost(t *testing.T) {
	for _, host := range []struct {
		name       string
		url        string
		wantHeader string
	}{
		{name: "api", url: "https://api.github.com/user", wantHeader: "Bearer secret"},
		{name: "github site", url: "https://github.com/acme/repo", wantHeader: ""},
		{name: "archive CDN", url: "https://codeload.github.com/acme/repo/zip/main", wantHeader: ""},
	} {
		t.Run(host.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, host.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			setGitHubAuthorization(req, "secret")
			if got := req.Header.Get("Authorization"); got != host.wantHeader {
				t.Fatalf("Authorization = %q, want %q", got, host.wantHeader)
			}
		})
	}
}

func TestGitHubAccountValidatesToken(t *testing.T) {
	originalClient := githubHTTPClient
	t.Cleanup(func() { githubHTTPClient = originalClient })
	githubHTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/user" {
			t.Errorf("request path = %q, want /user", req.URL.Path)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q, want bearer token", got)
		}
		return jsonResponse(http.StatusOK, `{"login":"octocat"}`), nil
	})}

	account, err := GitHubAccount(context.Background(), "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if account != "octocat" {
		t.Fatalf("GitHubAccount() = %q, want octocat", account)
	}
}

func TestGitHubLatestCommitUsesReadTokenAndBranch(t *testing.T) {
	originalClient := githubHTTPClient
	t.Cleanup(func() { githubHTTPClient = originalClient })
	githubHTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/repos/acme/private-widget/commits/feature/new-ui" {
			t.Errorf("request path = %q", req.URL.Path)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer read-only-token" {
			t.Errorf("Authorization = %q, want bearer token", got)
		}
		return jsonResponse(http.StatusOK, `{"sha":"0123456789abcdef0123456789abcdef01234567"}`), nil
	})}

	sha, err := githubLatestCommit(context.Background(),
		"https://github.com/acme/private-widget/tree/feature/new-ui", "read-only-token")
	if err != nil {
		t.Fatal(err)
	}
	if sha != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("githubLatestCommit() = %q", sha)
	}
}

func TestGitHubSourceAtCommitPinsTheSourceURL(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	got, err := githubSourceAtCommit("https://github.com/acme/widget/tree/main", sha)
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://github.com/acme/widget/tree/"+sha {
		t.Fatalf("githubSourceAtCommit() = %q", got)
	}
}

func TestRenderBuildTerminalShowsLatestOutput(t *testing.T) {
	got := renderBuildTerminal("my-app", "build-id", "pending", "-----> Building\n-----> Launching")
	for _, want := range []string{"my-app", "build-id", "pending", "-----> Building", "-----> Launching"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered terminal does not contain %q: %q", want, got)
		}
	}
}

func TestRenderBuildTerminalStripsANSIControlCodes(t *testing.T) {
	raw := "\x1b[1;33mwarning\x1b[0m\r\n\x1b[31mfailed\x1b[0m"
	got := renderBuildTerminal("my-app", "build-id", "failed", raw)
	for _, want := range []string{"warning", "failed"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered terminal does not contain %q: %q", want, got)
		}
	}
	for _, unwanted := range []string{"[1;33m", "[0m", "[31m", "\x1b"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("rendered terminal contains ANSI sequence %q: %q", unwanted, got)
		}
	}
}

func TestTerminalHTMLUsesQuoteModeAndEscapesText(t *testing.T) {
	got := terminalHTML("$ build <app> & deploy")
	if !strings.HasPrefix(got, "<blockquote>") || !strings.HasSuffix(got, "</blockquote>") {
		t.Fatalf("terminalHTML() = %q, want a quoted block", got)
	}
	for _, escaped := range []string{"&lt;app&gt;", "&amp;"} {
		if !strings.Contains(got, escaped) {
			t.Errorf("terminalHTML() = %q, does not contain %q", got, escaped)
		}
	}
}

func TestHomeMenuHasPrimaryActions(t *testing.T) {
	markup := homeMenu()
	var callbacks []string
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			callbacks = append(callbacks, button.CallbackData)
		}
	}
	for _, want := range []string{"menu|apps", "menu|create", "menu|deploy", "menu|login", "menu|github", "menu|help"} {
		found := false
		for _, callback := range callbacks {
			if callback == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("home menu is missing callback %q", want)
		}
	}
}

func TestMenuButtonLabelsUseRequestedStyle(t *testing.T) {
	tests := []struct {
		name   string
		markup *telegram.InlineKeyboardMarkup
		want   map[string]string
	}{
		{
			name:   "home",
			markup: homeMenu(),
			want: map[string]string{
				"menu|apps":   "▣ ᴀᴘᴘs",
				"menu|deploy": "⌘ ᴅᴇᴘʟᴏʏ",
			},
		},
		{
			name:   "app",
			markup: appMenu("sample-app"),
			want: map[string]string{
				"restart|sample-app":   "⟳ ʀᴇsᴛᴀʀᴛ",
				"logs|sample-app":      "▤ ʟᴏɢs",
				"deploy_to|sample-app": "⌘ ᴅᴇᴘʟᴏʏ",
				"config|sample-app":    "⚙ ᴄᴏɴғɪɢ",
				"menu_apps|sample-app": "▣ ᴀᴘᴘs",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := make(map[string]string)
			for _, row := range tt.markup.InlineKeyboard {
				for _, button := range row {
					got[button.CallbackData] = button.Text
				}
			}
			for callback, wantLabel := range tt.want {
				if got[callback] != wantLabel {
					t.Errorf("button %q label = %q, want %q", callback, got[callback], wantLabel)
				}
			}
		})
	}
}

func TestAppListMenuUsesTwoColumnsAndDeployAction(t *testing.T) {
	markup := appListMenu([]heroku.App{{Name: "first-app"}, {Name: "second-app"}, {Name: "third-app"}}, "deploy_to")
	if len(markup.InlineKeyboard) != 3 {
		t.Fatalf("app list has %d rows, want two app rows plus home row", len(markup.InlineKeyboard))
	}
	if len(markup.InlineKeyboard[0]) != 2 || len(markup.InlineKeyboard[1]) != 1 {
		t.Fatalf("app rows have unexpected column counts")
	}
	if got := markup.InlineKeyboard[1][0].CallbackData; got != "deploy_to|third-app" {
		t.Fatalf("third app callback = %q", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

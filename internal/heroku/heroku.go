package heroku

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const baseURL = "https://api.heroku.com"

// APIError represents a Heroku API error response.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Heroku error %d: %s", e.Status, e.Message)
}

type Account struct {
	ID       string `json:"id"`
	Email    string `json:"email"`
	Verified bool   `json:"verified"`
}

type App struct {
	Name string `json:"name"`
}

type Dyno struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Size  string `json:"size"`
}

type Source struct {
	SourceBlob struct {
		GetURL string `json:"get_url"`
		PutURL string `json:"put_url"`
	} `json:"source_blob"`
}

type Build struct {
	ID              string `json:"id"`
	Status          string `json:"status"`
	OutputStreamURL string `json:"output_stream_url"`
	Release         struct {
		ID string `json:"id"`
	} `json:"release"`
}

// Client is the Heroku Platform API client. Each call supplies its own API key,
// so one client can serve multiple users.
type Client struct {
	http *http.Client
}

func NewClient() *Client {
	return &Client{http: &http.Client{Timeout: 30 * time.Second}}
}

func (c *Client) do(ctx context.Context, key, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.heroku+json; version=3")
	req.Header.Set("Authorization", "Bearer "+key)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(data))
		}
		return &APIError{Status: resp.StatusCode, Message: e.Message}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func appPath(app string) string {
	return "/apps/" + url.PathEscape(app)
}

func (c *Client) Account(ctx context.Context, key string) (*Account, error) {
	var a Account
	if err := c.do(ctx, key, http.MethodGet, "/account", nil, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (c *Client) Apps(ctx context.Context, key string) ([]App, error) {
	var apps []App
	err := c.do(ctx, key, http.MethodGet, "/apps", nil, &apps)
	return apps, err
}

func (c *Client) GetApp(ctx context.Context, key, name string) (*App, error) {
	var app App
	if err := c.do(ctx, key, http.MethodGet, appPath(name), nil, &app); err != nil {
		return nil, err
	}
	return &app, nil
}

func (c *Client) CreateApp(ctx context.Context, key, name string) (*App, error) {
	payload := map[string]string{}
	if name != "" {
		payload["name"] = name
	}
	var app App
	if err := c.do(ctx, key, http.MethodPost, "/apps", payload, &app); err != nil {
		return nil, err
	}
	return &app, nil
}

func (c *Client) DeleteApp(ctx context.Context, key, name string) error {
	return c.do(ctx, key, http.MethodDelete, appPath(name), nil, nil)
}

func (c *Client) Dynos(ctx context.Context, key, app string) ([]Dyno, error) {
	var d []Dyno
	err := c.do(ctx, key, http.MethodGet, appPath(app)+"/dynos", nil, &d)
	return d, err
}

// RestartAll restarts all dynos for an app.
func (c *Client) RestartAll(ctx context.Context, key, app string) error {
	return c.do(ctx, key, http.MethodDelete, appPath(app)+"/dynos", nil, nil)
}

// Scale sets the quantity for a process type (web, worker, etc.).
func (c *Client) Scale(ctx context.Context, key, app, procType string, qty int) error {
	return c.do(ctx, key, http.MethodPatch,
		appPath(app)+"/formation/"+url.PathEscape(procType),
		map[string]int{"quantity": qty}, nil)
}

func (c *Client) SetMaintenance(ctx context.Context, key, app string, on bool) error {
	return c.do(ctx, key, http.MethodPatch, appPath(app), map[string]bool{"maintenance": on}, nil)
}

func (c *Client) ConfigVars(ctx context.Context, key, app string) (map[string]string, error) {
	vars := map[string]string{}
	err := c.do(ctx, key, http.MethodGet, appPath(app)+"/config-vars", nil, &vars)
	return vars, err
}

// SetConfigVar sets a value; a nil value deletes the variable.
func (c *Client) SetConfigVar(ctx context.Context, key, app, name string, value *string) error {
	return c.do(ctx, key, http.MethodPatch, appPath(app)+"/config-vars",
		map[string]*string{name: value}, nil)
}

// Logs retrieves the app's latest `lines` log entries.
func (c *Client) Logs(ctx context.Context, key, app string, lines int) (string, error) {
	var s struct {
		LogplexURL string `json:"logplex_url"`
	}
	err := c.do(ctx, key, http.MethodPost, appPath(app)+"/log-sessions",
		map[string]any{"lines": lines, "tail": false}, &s)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.LogplexURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (c *Client) CreateSource(ctx context.Context, key string) (*Source, error) {
	var source Source
	if err := c.do(ctx, key, http.MethodPost, "/sources", nil, &source); err != nil {
		return nil, err
	}
	return &source, nil
}

func (c *Client) UploadSource(ctx context.Context, putURL string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("source upload failed: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) CreateBuild(ctx context.Context, key, app, getURL string) (*Build, error) {
	payload := map[string]any{
		"source_blob": map[string]string{"url": getURL},
	}
	var build Build
	if err := c.do(ctx, key, http.MethodPost, appPath(app)+"/builds", payload, &build); err != nil {
		return nil, err
	}
	return &build, nil
}

func (c *Client) GetBuild(ctx context.Context, key, app, buildID string) (*Build, error) {
	var build Build
	path := appPath(app) + "/builds/" + url.PathEscape(buildID)
	if err := c.do(ctx, key, http.MethodGet, path, nil, &build); err != nil {
		return nil, err
	}
	return &build, nil
}

func (c *Client) BuildOutput(ctx context.Context, outputURL string) (string, error) {
	parsed, err := url.Parse(outputURL)
	if err != nil {
		return "", err
	}
	if parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return "", fmt.Errorf("invalid Heroku build output URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, outputURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("build output request failed: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

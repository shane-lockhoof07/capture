// Package vikunja is the small part of Vikunja's REST API this service uses.
// Every call carries the person's own API token, so Vikunja's permissions
// apply: the service can only touch what that person can.
package vikunja

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrUnauthorized: the token is wrong, expired or lacks a permission.
var ErrUnauthorized = errors.New("vikunja refused the API token (wrong, expired, or missing a permission)")

type Client struct {
	base string // e.g. http://vikunja.vikunja.svc:3456
	http *http.Client
}

func New(baseURL string) *Client {
	return &Client{
		base: strings.TrimRight(baseURL, "/"),
		http: &http.Client{Timeout: 15 * time.Second},
	}
}

type Task struct {
	ID          int64     `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	ProjectID   int64     `json:"project_id"`
	Done        bool      `json:"done"`
	Updated     time.Time `json:"updated"`
}

type Project struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	IsArchived  bool   `json:"is_archived"`
}

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Settings struct {
		DefaultProjectID int64 `json:"default_project_id"`
	} `json:"settings"`
}

// Me returns the token's owner; used to check a token before saving it and
// to find the default project.
func (c *Client) Me(ctx context.Context, token string) (User, error) {
	var u User
	err := c.do(ctx, token, http.MethodGet, "/api/v1/user", nil, &u)
	return u, err
}

func (c *Client) Projects(ctx context.Context, token string) ([]Project, error) {
	var out []Project
	err := c.do(ctx, token, http.MethodGet, "/api/v1/projects?per_page=500", nil, &out)
	return out, err
}

// CreateTask adds a task to a project. Vikunja descriptions are HTML.
func (c *Client) CreateTask(ctx context.Context, token string, projectID int64, title, descriptionHTML string) (Task, error) {
	var t Task
	body := map[string]any{"title": title, "description": descriptionHTML}
	err := c.do(ctx, token, http.MethodPut, fmt.Sprintf("/api/v1/projects/%d/tasks", projectID), body, &t)
	return t, err
}

func (c *Client) do(ctx context.Context, token, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("vikunja %s %s: %w", method, pathOnly(path), err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return ErrUnauthorized
	case resp.StatusCode >= 300:
		return fmt.Errorf("vikunja %s %s: HTTP %d: %s", method, pathOnly(path), resp.StatusCode, snippet(raw))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("vikunja %s %s: unreadable reply: %w", method, pathOnly(path), err)
	}
	return nil
}

func pathOnly(p string) string {
	p, _, _ = strings.Cut(p, "?")
	return p
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

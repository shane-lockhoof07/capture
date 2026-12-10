// Package modelhub is a client for model-hub's GPU queue: queue a model
// request, wait for its result. See model-hub's docs/INTEGRATION.md.
package modelhub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"time"
)

type Client struct {
	URL   string // e.g. http://10.43.77.79:8080
	Token string
	HTTP  *http.Client
}

func New(url, token string) *Client {
	return &Client{URL: strings.TrimRight(url, "/"), Token: token, HTTP: &http.Client{Timeout: 150 * time.Second}}
}

// Request is a queued model call.
type Request struct {
	Model     string     `json:"model"`
	Endpoint  string     `json:"endpoint"` // chat | generate | embed
	Priority  string     `json:"priority"` // interactive | deadline | bulk
	Kind      string     `json:"kind"`
	Ref       string     `json:"ref,omitempty"`
	NotBefore *time.Time `json:"not_before,omitempty"`
	Deadline  *time.Time `json:"deadline,omitempty"`
	Body      any        `json:"body"`
}

// State is a request as model-hub reports it.
type State struct {
	ID         int64           `json:"id"`
	JobID      *int64          `json:"job_id"`
	State      string          `json:"state"` // queued | running | done | failed | canceled
	Model      string          `json:"model"`
	StartedAt  *time.Time      `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at"`
	Held       string          `json:"held"`
	Error      string          `json:"error"`
	Result     json.RawMessage `json:"result"`
	ResultGone bool            `json:"result_gone"`
}

func (s State) Finished() bool { return s.State != "queued" && s.State != "running" }

// Took is how long the model server worked on it (cold loads included).
func (s State) Took() time.Duration {
	if s.StartedAt == nil || s.FinishedAt == nil {
		return 0
	}
	return s.FinishedAt.Sub(*s.StartedAt)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	var payload []byte
	if body != nil {
		payload, _ = io.ReadAll(body)
	}
	var resp *http.Response
	// A pod's network rules can lag a few seconds behind its start, so a
	// refused connection is retried briefly before it counts.
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.URL+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err = c.HTTP.Do(req)
		if err == nil {
			break
		}
		if attempt == 5 || !(errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(err.Error(), "refused")) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 40<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return fmt.Errorf("model-hub %s %s: %d %s", method, path, resp.StatusCode, e.Error)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Submit queues a request.
func (c *Client) Submit(ctx context.Context, r Request) (State, error) {
	var s State
	err := c.do(ctx, http.MethodPost, "/api/requests", r, &s)
	return s, err
}

// Get reads a request; wait > 0 holds the call until it finishes (max 120 s).
func (c *Client) Get(ctx context.Context, id int64, wait time.Duration) (State, error) {
	var s State
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/api/requests/%d?wait=%d", id, int(wait.Seconds())), nil, &s)
	return s, err
}

// Wait polls until the request finishes or ctx ends.
func (c *Client) Wait(ctx context.Context, id int64) (State, error) {
	for {
		s, err := c.Get(ctx, id, 110*time.Second)
		if err == nil && s.Finished() {
			return s, nil
		}
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		if err != nil {
			select {
			case <-ctx.Done():
				return s, ctx.Err()
			case <-time.After(10 * time.Second):
			}
		}
	}
}

// Heartbeat tells model-hub how much work waits for a model (shown on its
// screens). Best effort: callers give it a short timeout.
func (c *Client) Heartbeat(ctx context.Context, waiting int, oldest *time.Time) error {
	body := map[string]any{"waiting": waiting, "reruns": false}
	if oldest != nil {
		body["oldest_at"] = oldest.Format(time.RFC3339)
	}
	return c.do(ctx, http.MethodPut, "/api/heartbeat", body, nil)
}

// Cancel withdraws a queued request.
func (c *Client) Cancel(ctx context.Context, id int64) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/api/requests/%d", id), nil, nil)
}

// ChatContent pulls the assistant's text out of an Ollama /api/chat reply.
func ChatContent(result json.RawMessage) (string, error) {
	var r struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(result, &r); err != nil {
		return "", err
	}
	return r.Message.Content, nil
}

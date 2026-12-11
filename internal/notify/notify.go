// Package notify sends phone notifications through ntfy (https://ntfy.sh).
//
// The topic name is the secret: whoever knows it can read and post to it.
// Topics are made long and random, stored sealed, and only counts are ever
// sent ("3 due today · 1 overdue"), never task names.
package notify

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Ntfy struct {
	URL  string // server, e.g. https://ntfy.sh
	HTTP *http.Client
}

func New(url string) *Ntfy {
	return &Ntfy{URL: strings.TrimRight(url, "/"), HTTP: &http.Client{Timeout: 15 * time.Second}}
}

// Send posts one notification. click, if set, opens when it's tapped.
func (n *Ntfy) Send(ctx context.Context, topic, title, message, click string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.URL+"/"+topic, strings.NewReader(message))
	if err != nil {
		return err
	}
	req.Header.Set("Title", title)
	req.Header.Set("Tags", "spiral_calendar")
	if click != "" {
		req.Header.Set("Click", click)
	}
	resp, err := n.HTTP.Do(req)
	if err != nil {
		// The error text holds the URL, and so the topic: keep it out of logs.
		return fmt.Errorf("ntfy: %w", redact(err, topic))
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy: HTTP %d", resp.StatusCode)
	}
	return nil
}

type redacted struct{ msg string }

func (r redacted) Error() string { return r.msg }

func redact(err error, topic string) error {
	return redacted{strings.ReplaceAll(err.Error(), topic, "<topic>")}
}

// NewTopic makes a topic name: "cap-" and 24 characters from a-z0-9
// (about 124 bits), easy enough to type on a phone, impossible to guess.
func NewTopic() string {
	const abc = "abcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, 0, 24)
	buf := make([]byte, 64)
	for len(out) < 24 {
		if _, err := rand.Read(buf); err != nil {
			panic(err)
		}
		for _, c := range buf {
			// 252 = 7*36: dropping 252-255 keeps every character equally likely.
			if c < 252 && len(out) < 24 {
				out = append(out, abc[int(c)%len(abc)])
			}
		}
	}
	return "cap-" + string(out)
}

package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestNewTopic(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		tp := NewTopic()
		if !regexp.MustCompile(`^cap-[a-z0-9]{24}$`).MatchString(tp) || seen[tp] {
			t.Fatalf("topic %q", tp)
		}
		seen[tp] = true
	}
}

func TestSend(t *testing.T) {
	var path, body, title, click string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, body, title, click = r.URL.Path, string(b), r.Header.Get("Title"), r.Header.Get("Click")
	}))
	defer srv.Close()
	if err := New(srv.URL+"/").Send(context.Background(), "cap-x", "Today", "2 due today", "https://v"); err != nil {
		t.Fatal(err)
	}
	if path != "/cap-x" || body != "2 due today" || title != "Today" || click != "https://v" {
		t.Fatalf("%s %s %s %s", path, body, title, click)
	}
}

func TestErrorsHideTheTopic(t *testing.T) {
	err := New("http://127.0.0.1:1").Send(context.Background(), "cap-secret", "t", "m", "")
	if err == nil || strings.Contains(err.Error(), "cap-secret") {
		t.Fatalf("error %v", err)
	}
}

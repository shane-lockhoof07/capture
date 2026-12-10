package modelhub

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRetriesRefusedConnection(t *testing.T) {
	// Reserve a port, close it (refused), then start serving on it shortly after.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	go func() {
		time.Sleep(2500 * time.Millisecond)
		l2, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(202)
			w.Write([]byte(`{"id":7,"state":"queued"}`))
		}))
		srv.Listener = l2
		srv.Start()
		t.Cleanup(srv.Close)
	}()
	st, err := New("http://"+addr, "tok").Submit(context.Background(), Request{Model: "m", Endpoint: "chat", Body: map[string]any{}})
	if err != nil || st.ID != 7 {
		t.Fatalf("%+v %v", st, err)
	}
}

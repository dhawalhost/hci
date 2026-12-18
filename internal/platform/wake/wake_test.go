package wake

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestKickCoalesces(t *testing.T) {
	w := New()
	w.Kick()
	w.Kick()
	select {
	case <-w.C():
	default:
		t.Fatal("no signal")
	}
	select {
	case <-w.C():
		t.Fatal("second signal: kicks should coalesce")
	default:
	}
}

func TestHandlerAndNotify(t *testing.T) {
	w := New()
	srv := httptest.NewServer(Handler(w))
	defer srv.Close()
	if resp, err := http.Get(srv.URL); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET should be refused: %v %v", resp, err)
	}
	Notify(srv.URL)()
	select {
	case <-w.C():
	case <-time.After(2 * time.Second):
		t.Fatal("notify did not wake")
	}
	Notify("")() // no-op, must not panic
}

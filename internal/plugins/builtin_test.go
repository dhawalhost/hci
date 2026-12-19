package plugins

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuiltinManifestsAreValid(t *testing.T) {
	for _, b := range Builtins() {
		raw, _ := json.Marshal(b.Manifest())
		if _, err := ParseManifest(raw); err != nil {
			t.Errorf("%s: %v", b.Name, err)
		}
		if b.Title == "" || b.Summary == "" || b.Field == "" || len(b.Events) == 0 {
			t.Errorf("%s: incomplete catalog entry", b.Name)
		}
	}
}

func TestBuiltinMessages(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Header.Get("Content-Type")+" "+r.Header.Get(HeaderEvent)+" "+string(b))
	}))
	defer srv.Close()
	c := NewClient(WithAllowPrivate(), WithAllowHTTP())
	chat, _ := LookupBuiltin("chat-notice")
	if err := chat.Hello(context.Background(), c, srv.URL); err != nil {
		t.Fatal(err)
	}
	pub := Envelope{ID: "e1", Type: "publication.published", Data: map[string]any{"revision_id": "R1"}}
	body, _ := json.Marshal(pub)
	req, err := chat.request(context.Background(), srv.URL, Delivery{Event: pub.Type, Payload: body})
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := c.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("send: %v", err)
	}
	if len(got) != 2 || !strings.Contains(got[0], "HCI is connected") || !strings.Contains(got[1], `"text":"HCI: a post was published. Revision R1."`) ||
		!strings.Contains(got[1], `"content":`) || !strings.Contains(got[1], "publication.published") {
		t.Fatalf("messages: %q", got)
	}
	// An event the chat notice does not speak about is refused, not guessed at.
	if _, err := chat.request(context.Background(), srv.URL, Delivery{Payload: []byte(`{"type":"revision.created"}`)}); err == nil {
		t.Fatal("chat notice accepted an event it does not handle")
	}
	// The webhook sends the envelope itself.
	hook, _ := LookupBuiltin("webhook")
	req, _ = hook.request(context.Background(), srv.URL, Delivery{Event: pub.Type, Payload: body})
	if resp, err := c.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("webhook: %v", err)
	}
	if !strings.Contains(got[2], string(body)) {
		t.Fatalf("webhook body: %q", got[2])
	}
	// A refusing address fails the hello.
	bad := httptest.NewServer(http.NotFoundHandler())
	defer bad.Close()
	if err := hook.Hello(context.Background(), c, bad.URL); err == nil {
		t.Fatal("a refused hello passed")
	}
}

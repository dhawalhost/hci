package main

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/plugins/conformance"
)

// The sample is held to the same checks as any plugin, so the docs never show code that fails them.
func TestSamplePassesTheChecks(t *testing.T) {
	srv := httptest.NewServer(newPlugin("sample-secret"))
	t.Cleanup(srv.Close)
	rs := conformance.CheckPlugin(context.Background(), conformance.Options{BaseURL: srv.URL, Secret: "sample-secret",
		Client: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())})
	for _, r := range rs {
		if r.Err != nil {
			t.Errorf("%s: %v", r.Name, r.Err)
		}
	}
	if len(rs) < 8 {
		t.Fatalf("only %d checks", len(rs))
	}
}

func TestSignatureMatchesTheHost(t *testing.T) {
	// Same vector as HCI's own test: the wire format is a contract.
	got := sign([]byte("s3cret"), []byte(`{"id":"x"}`), "1766048400")
	if got != "b5aeaf002cb7f9aa074925f630358d90efba37be41169044f1c7691c3a8e67dc" {
		t.Fatal(got)
	}
}

package conformance_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/plugins/conformance"
	"github.com/dhawalhost/hci/internal/plugins/pluginstub"
)

func opts(url, secret string) conformance.Options {
	return conformance.Options{BaseURL: url, Secret: secret, Clock: time.Now,
		Client: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())}
}

func TestReferencePluginPassesEveryCheck(t *testing.T) {
	srv := httptest.NewServer(pluginstub.New("s3cret", time.Now))
	t.Cleanup(srv.Close)
	rs := conformance.CheckPlugin(context.Background(), opts(srv.URL, "s3cret"))
	for _, r := range rs {
		if r.Err != nil || r.Skipped != "" {
			t.Errorf("%s: err=%v skipped=%q", r.Name, r.Err, r.Skipped)
		}
	}
	if len(rs) < 15 {
		t.Fatalf("only %d checks ran", len(rs))
	}
}

func failedNames(rs []conformance.Result) string {
	var n []string
	for _, r := range conformance.Failed(rs) {
		n = append(n, r.Name)
	}
	return strings.Join(n, "; ")
}

// Using the wrong secret is the commonest mistake: the plugin refuses everything, and the author is told.
func TestWrongSecretFails(t *testing.T) {
	srv := httptest.NewServer(pluginstub.New("s3cret", time.Now))
	t.Cleanup(srv.Close)
	if len(conformance.Failed(conformance.CheckPlugin(context.Background(), opts(srv.URL, "other")))) == 0 {
		t.Fatal("a wrong secret must fail the checks")
	}
}

// A plugin that does not check signatures would act on forged requests.
func TestPluginThatTrustsEveryoneFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == plugins.ManifestPath {
			_, _ = w.Write([]byte(pluginstub.Manifest))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	got := failedNames(conformance.CheckPlugin(context.Background(), opts(srv.URL, "s3cret")))
	for _, want := range []string{"another secret", "without a signature", "old request"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q was not reported: %s", want, got)
		}
	}
}

// A plugin that never sees a manifest has nothing else to check.
func TestMissingManifestStopsEarly(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	rs := conformance.CheckPlugin(context.Background(), opts(srv.URL, "x"))
	if len(rs) != 1 || rs[0].Err == nil {
		t.Fatalf("%+v", rs)
	}
}

func TestInvalidManifestIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"schema":1}`)) }))
	t.Cleanup(srv.Close)
	rs := conformance.CheckPlugin(context.Background(), opts(srv.URL, "x"))
	if len(rs) != 2 || rs[1].Err == nil {
		t.Fatalf("%+v", rs)
	}
}

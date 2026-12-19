package plugins_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/plugins"
)

func TestAddrAllowed(t *testing.T) {
	deny := []string{"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "fe80::1",
		"fd00::1", "0.0.0.0", "::", "100.64.0.1", "224.0.0.1", "ff02::1", "240.0.0.1", "198.18.0.1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::7f00:1", "192.0.2.5"}
	for _, s := range deny {
		if plugins.AddrAllowed(netip.MustParseAddr(s)) {
			t.Errorf("%s must be blocked", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "93.184.216.34", "2606:4700:4700::1111"} {
		if !plugins.AddrAllowed(netip.MustParseAddr(s)) {
			t.Errorf("%s must be allowed", s)
		}
	}
}

func TestCheckURL(t *testing.T) {
	c := plugins.NewClient()
	for _, s := range []string{"http://example.com", "ftp://example.com", "https://", "https://u:p@example.com",
		"https://example.com/?a=1", "https://example.com/#x", "example.com", ""} {
		if _, err := c.CheckURL(s); err == nil {
			t.Errorf("%q must be refused", s)
		}
	}
	if _, err := c.CheckURL("https://example.com/base"); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.NewClient(plugins.WithAllowHTTP()).CheckURL("http://example.com"); err != nil {
		t.Fatal("http allowed only on request")
	}
}

// The default client must refuse a server on the loopback interface even though
// the name is typed correctly: this is the SSRF guarantee.
func TestClientRefusesLoopback(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("secret")) }))
	defer srv.Close()
	_, err := plugins.NewClient().GetLimited(context.Background(), srv.URL, 100)
	if !errors.Is(err, plugins.ErrBlockedAddress) {
		t.Fatalf("want ErrBlockedAddress, got %v", err)
	}
	if _, err := plugins.NewClient().GetLimited(context.Background(), strings.Replace(srv.URL, "127.0.0.1", "localhost", 1), 100); !errors.Is(err, plugins.ErrBlockedAddress) {
		t.Fatalf("a name that resolves to loopback must be blocked, got %v", err)
	}
}

func TestClientLimitsAndRedirects(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(strings.Repeat("x", 50))) })
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hi")) })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusFound) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())
	ctx := context.Background()
	if b, err := c.GetLimited(ctx, srv.URL+"/ok", 10); err != nil || string(b) != "hi" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := c.GetLimited(ctx, srv.URL+"/big", 10); !errors.Is(err, plugins.ErrResponseTooLarge) {
		t.Fatalf("want ErrResponseTooLarge, got %v", err)
	}
	if _, err := c.GetLimited(ctx, srv.URL+"/moved", 10); err == nil {
		t.Fatal("a redirect must not be followed")
	}
}

// A request may carry a query; only an address someone types may not.
func TestDoAllowsAQueryButNotAPrivateHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.URL.RawQuery)) }))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/x?context=edit", nil)
	resp, err := plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if _, err := plugins.NewClient(plugins.WithAllowHTTP()).Do(req); err == nil {
		t.Fatal("a private host was reached")
	}
	if _, err := plugins.NewClient().CheckURL("https://example.com/?q=1"); err == nil {
		t.Fatal("an address with a query was accepted")
	}
}

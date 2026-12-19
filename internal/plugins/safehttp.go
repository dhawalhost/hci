package plugins

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

// ErrBlockedAddress means the address a plugin name resolved to is not on the
// public internet. The check runs on the connection that is about to be made, so
// a name that changes its answer between lookup and connect gains nothing.
var ErrBlockedAddress = errors.New("plugins: address is not allowed")

// ErrResponseTooLarge means a plugin answered with more than the caller allows.
var ErrResponseTooLarge = errors.New("plugins: response is too large")

// blocked lists ranges that are not the public internet. Loopback, private,
// link-local (cloud metadata lives at 169.254.169.254), unspecified and
// multicast are caught by the netip helpers; these cover the rest.
var blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, also used inside some clusters
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64 can reach IPv4 private space
	netip.MustParsePrefix("2001:db8::/32"),
}

// AddrAllowed reports whether ip is on the public internet.
func AddrAllowed(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Client calls plugins. It refuses plain HTTP, redirects, proxies and any
// connection to a non-public address unless the caller opted in.
type Client struct {
	HTTP         *http.Client
	allowHTTP    bool
	allowPrivate bool
	timeout      time.Duration
}

// Option changes a Client. Both exist for tests and for a private-network plugin
// the owner approved by name; neither is on by default.
type Option func(*Client)

// WithAllowPrivate lets the client connect to private addresses.
func WithAllowPrivate() Option { return func(c *Client) { c.allowPrivate = true } }

// WithAllowHTTP lets the client use http:// URLs.
func WithAllowHTTP() Option { return func(c *Client) { c.allowHTTP = true } }

// WithTimeout sets the limit on one whole call. The default is ten seconds;
// publishing a long article to a slow service may need more.
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.timeout = d } }

// NewClient builds a Client with a ten second limit on each call.
func NewClient(opts ...Option) *Client {
	c := &Client{timeout: 10 * time.Second}
	for _, o := range opts {
		o(c)
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	if !c.allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrBlockedAddress, err)
			}
			if !AddrAllowed(ap.Addr()) {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, ap.Addr())
			}
			return nil
		}
	}
	c.HTTP = &http.Client{
		Timeout: c.timeout,
		// A redirect is a second destination nobody checked.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: c.timeout,
			MaxIdleConns:          16,
			IdleConnTimeout:       30 * time.Second,
			DisableKeepAlives:     false,
		},
	}
	return c
}

// CheckURL accepts only an absolute https URL with a host and no credentials.
func (c *Client) CheckURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("plugin address is not a URL: %w", err)
	}
	if u.Scheme != "https" && !(c.allowHTTP && u.Scheme == "http") {
		return nil, errors.New("plugin address must start with https://")
	}
	if u.Hostname() == "" {
		return nil, errors.New("plugin address has no host")
	}
	if u.User != nil {
		return nil, errors.New("plugin address must not contain a user or password")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("plugin address must not contain a query or fragment")
	}
	return u, nil
}

// Do sends req after checking its URL. A request may carry a query (an address
// someone types may not), so only the rest of the URL is held to CheckURL's rules.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	u := *req.URL
	u.RawQuery, u.Fragment = "", ""
	if _, err := c.CheckURL(u.String()); err != nil {
		return nil, err
	}
	return c.HTTP.Do(req)
}

// GetLimited fetches rawURL and returns at most max bytes of a 200 answer.
func (c *Client) GetLimited(ctx context.Context, rawURL string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hci-plugin-host")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("plugin answered %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}

package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client calls the HCI API with an agent token.
type Client struct {
	base, token string
	http        *http.Client
	desk        string // the editor's address, for links to what was saved; may be empty
}

// Within makes a client of an API in this same program. Who is asking travels in
// the context, so no token does. desk is the address of the editor.
func Within(api http.Handler, desk string) *Client {
	return &Client{base: "http://hci.internal", desk: desk, http: &http.Client{Transport: direct{api}, Timeout: 30 * time.Second}}
}

// direct answers a request with a handler instead of the network.
type direct struct{ http.Handler }

func (d direct) RoundTrip(req *http.Request) (*http.Response, error) {
	a := &answer{header: http.Header{}, status: http.StatusOK}
	d.ServeHTTP(a, req.Clone(req.Context()))
	return &http.Response{StatusCode: a.status, Status: fmt.Sprint(a.status, " ", http.StatusText(a.status)), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: a.header, Body: io.NopCloser(&a.body), ContentLength: int64(a.body.Len()), Request: req}, nil
}

type answer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *answer) Header() http.Header         { return a.header }
func (a *answer) WriteHeader(status int)      { a.status = status }
func (a *answer) Write(b []byte) (int, error) { return a.body.Write(b) }

// open is where a person finds something in the editor.
func (c *Client) open(path string) string {
	if c.desk == "" {
		return ""
	}
	return c.desk + path
}

// NewClient accepts only an API on this machine: agent tokens are static, so
// they must not travel over a network.
func NewClient(base, token string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil {
		return nil, errors.New("HCI_API_URL must be an http or https URL")
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("HCI_API_URL must be on this machine, not %q", u.Hostname())
	}
	if len(token) < 16 {
		return nil, errors.New("HCI_AGENT_TOKEN is required")
	}
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// do sends body as JSON and decodes the answer into out. A POST carries a key
// made from its content, so a repeated tool call does not create a second copy.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		sum := sha256.Sum256([]byte(method + " " + path + "\x00" + string(payload)))
		req.Header.Set("Idempotency-Key", fmt.Sprintf("mcp-%x", sum[:24]))
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("HCI is not reachable at %s: %w", c.base, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxMessage))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error.Code != "" {
			return fmt.Errorf("%s: %s", e.Error.Code, e.Error.Message)
		}
		return fmt.Errorf("HCI answered %s", res.Status)
	}
	return json.Unmarshal(data, out)
}

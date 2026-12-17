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
	req.Header.Set("Authorization", "Bearer "+c.token)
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

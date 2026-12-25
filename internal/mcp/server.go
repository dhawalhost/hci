// Package mcp is a small Model Context Protocol server, over stdio and over HTTP.
// It offers an assistant drafting tools, and is only a client of the REST API:
// what it may do is decided there, by who is asking.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

// modern is the version without a handshake: every message says what it speaks.
const modern = "2026-07-28"

// protocols are the versions before it, newest first.
var protocols = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

func known(version string) bool { return version == modern || slices.Contains(protocols, version) }

var serverInfo = map[string]string{"name": "hci", "title": "HCI", "version": "0.2.0"}

const maxMessage = 8 << 20

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// meta is what a message of the modern version says about itself.
type meta struct {
	Version      string
	Capabilities bool // whether it named what the app can do, which it must
}

func (r rpcRequest) meta() (m meta) {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	_ = json.Unmarshal(r.Params, &p)
	_ = json.Unmarshal(p.Meta[metaVersion], &m.Version)
	_, m.Capabilities = p.Meta[metaCapabilities]
	return m
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func unsupported(version string) *rpcError {
	return &rpcError{Code: codeUnsupported, Message: "Unsupported protocol version",
		Data: map[string]any{"supported": append([]string{modern}, protocols...), "requested": version}}
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Serve answers one JSON-RPC message per line until in closes.
func Serve(ctx context.Context, c *Client, in io.Reader, out io.Writer) error {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 64<<10), maxMessage)
	enc := json.NewEncoder(out)
	for lines.Scan() {
		if len(lines.Bytes()) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(lines.Bytes(), &req); err != nil {
			if err := enc.Encode(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeParse, Message: "not valid JSON"}}); err != nil {
				return err
			}
			continue
		}
		if len(req.ID) == 0 { // a notification expects no answer
			continue
		}
		result, rerr := dispatch(ctx, c, req)
		if err := enc.Encode(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr}); err != nil {
			return err
		}
	}
	return lines.Err()
}

// dispatch answers one request, in the version it speaks.
func dispatch(ctx context.Context, c *Client, req rpcRequest) (any, *rpcError) {
	m := req.meta()
	if m.Version == "" {
		return handle(ctx, c, req)
	}
	if m.Version != modern {
		return nil, unsupported(m.Version)
	}
	if !m.Capabilities {
		return nil, &rpcError{Code: codeParams, Message: metaCapabilities + " is missing from _meta"}
	}
	var out map[string]any
	if req.Method == "server/discover" {
		out = map[string]any{"supportedVersions": append([]string{modern}, protocols...), "capabilities": map[string]any{"tools": map[string]any{}}, "instructions": instructions}
	} else {
		var e *rpcError
		if out, e = handle(ctx, c, req); e != nil {
			return nil, e
		}
	}
	out["resultType"], out["_meta"] = "complete", map[string]any{metaServer: serverInfo}
	if req.Method == "server/discover" || req.Method == "tools/list" { // the same for everybody until the next release
		out["ttlMs"], out["cacheScope"] = 3_600_000, "public"
	}
	return out, nil
}

func handle(ctx context.Context, c *Client, req rpcRequest) (map[string]any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if !slices.Contains(protocols, p.ProtocolVersion) {
			p.ProtocolVersion = protocols[0]
		}
		return map[string]any{"protocolVersion": p.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": serverInfo, "instructions": instructions}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{Code: codeParams, Message: "invalid parameters"}
		}
		i := slices.IndexFunc(tools, func(t tool) bool { return t.Name == p.Name })
		if i < 0 {
			return nil, &rpcError{Code: codeParams, Message: fmt.Sprintf("unknown tool %q", p.Name)}
		}
		var a args
		if len(p.Arguments) > 0 {
			if err := json.Unmarshal(p.Arguments, &a); err != nil {
				return nil, &rpcError{Code: codeParams, Message: "arguments do not match the tool's schema"}
			}
		}
		// A refusal from HCI is a tool result, so the assistant can read and act on it.
		out, err := tools[i].run(ctx, c, a)
		if err != nil {
			return toolResult(err.Error(), true), nil
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return toolResult(err.Error(), true), nil
		}
		return toolResult(string(b), false), nil
	}
	return nil, &rpcError{Code: codeNoMethod, Message: "method not found"}
}

func toolResult(text string, failed bool) map[string]any {
	return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": failed}
}

// Package mcp is a small Model Context Protocol server over stdio. It offers an
// assistant drafting tools, and is only a client of the REST API: what it may do
// is decided there, by the token it holds.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

// protocols are the protocol versions the tools work with, newest first.
var protocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

const maxMessage = 8 << 20

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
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
			if err := enc.Encode(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "not valid JSON"}}); err != nil {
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

func dispatch(ctx context.Context, c *Client, req rpcRequest) (any, *rpcError) {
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
			"serverInfo": map[string]string{"name": "hci", "version": "0.1.0"}, "instructions": instructions}, nil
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
			return nil, &rpcError{-32602, "invalid parameters"}
		}
		i := slices.IndexFunc(tools, func(t tool) bool { return t.Name == p.Name })
		if i < 0 {
			return nil, &rpcError{-32602, fmt.Sprintf("unknown tool %q", p.Name)}
		}
		var a args
		if len(p.Arguments) > 0 {
			if err := json.Unmarshal(p.Arguments, &a); err != nil {
				return nil, &rpcError{-32602, "arguments do not match the tool's schema"}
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
	return nil, &rpcError{-32601, "method not found"}
}

func toolResult(text string, failed bool) map[string]any {
	return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": failed}
}

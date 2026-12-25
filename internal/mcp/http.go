package mcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Error codes that the protocol itself defines.
const (
	codeParse         = -32700
	codeInvalid       = -32600
	codeNoMethod      = -32601
	codeParams        = -32602
	codeWrongHeader   = -32020
	codeUnsupported   = -32022
	versionHeader     = "Mcp-Protocol-Version"
	metaVersion       = "io.modelcontextprotocol/protocolVersion"
	metaCapabilities  = "io.modelcontextprotocol/clientCapabilities"
	metaServer        = "io.modelcontextprotocol/serverInfo"
	encodedNamePrefix = "=?base64?"
)

// ServeHTTP is the Streamable HTTP transport: one JSON-RPC message in, one JSON
// answer out. It keeps no session, so it needs nothing between requests. The
// caller has already checked who is asking.
func (c *Client) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		// Older apps ask with GET for a stream of news. There is none.
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Send messages with POST.", http.StatusMethodNotAllowed)
		return
	}
	answer := func(status int, id json.RawMessage, result any, e *rpcError) {
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(rpcResponse{JSONRPC: "2.0", ID: id, Result: result, Error: e})
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessage))
	if err != nil {
		status := http.StatusBadRequest
		if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		answer(status, nil, nil, &rpcError{Code: codeInvalid, Message: "the message could not be read"})
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		answer(http.StatusBadRequest, nil, nil, &rpcError{Code: codeParse, Message: "send one JSON-RPC message"})
		return
	}
	if req.Method == "" {
		answer(http.StatusBadRequest, req.ID, nil, &rpcError{Code: codeInvalid, Message: "the message has no method"})
		return
	}
	if e := checkHeaders(r.Header, req); e != nil {
		answer(http.StatusBadRequest, req.ID, nil, e)
		return
	}
	if len(req.ID) == 0 { // a notification expects no answer
		w.WriteHeader(http.StatusAccepted)
		return
	}
	result, e := dispatch(r.Context(), c, req)
	status := http.StatusOK
	if e != nil && req.meta().Version != "" {
		status = http.StatusBadRequest
		if e.Code == codeNoMethod {
			status = http.StatusNotFound
		}
	}
	answer(status, req.ID, result, e)
}

// checkHeaders holds a message to the headers that describe it. Since 2026-07-28
// they repeat parts of the message, and must agree with it.
func checkHeaders(h http.Header, req rpcRequest) *rpcError {
	said, version := h.Get(versionHeader), req.meta().Version
	if version == "" {
		if said == "" || known(said) && said != modern {
			return nil
		}
		if said == modern {
			return &rpcError{Code: codeWrongHeader, Message: "the message does not name its protocol version in _meta"}
		}
		return unsupported(said)
	}
	if said != version {
		return &rpcError{Code: codeWrongHeader, Message: "MCP-Protocol-Version does not match the message"}
	}
	if version != modern {
		return nil // dispatch says which versions there are
	}
	if h.Get("Mcp-Method") != req.Method {
		return &rpcError{Code: codeWrongHeader, Message: "Mcp-Method does not match the message"}
	}
	if req.Method == "tools/call" {
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.Params, &p)
		name := h.Get("Mcp-Name")
		if inner, ok := strings.CutPrefix(name, encodedNamePrefix); ok {
			b, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(inner, "?="))
			if err != nil {
				return &rpcError{Code: codeWrongHeader, Message: "Mcp-Name is not valid"}
			}
			name = string(b)
		}
		if name != p.Name {
			return &rpcError{Code: codeWrongHeader, Message: "Mcp-Name does not match the message"}
		}
	}
	return nil
}

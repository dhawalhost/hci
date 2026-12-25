package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/dhawalhost/gokit/circuitbreaker"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// DestinationPath is the prefix of the calls HCI makes to a destination plugin,
// relative to its base URL: DestinationPath + "/create", and so on.
const DestinationPath = "/hci/destination"

// Methods of the destination protocol. Each is a POST with a JSON body, signed
// like an event. The names follow publishing.Adapter.
const (
	MethodCapabilities = "capabilities"
	MethodFingerprint  = "fingerprint"
	MethodCreate       = "create"
	MethodUpdate       = "update"
	MethodDelete       = "delete"
	MethodGet          = "get"
	MethodGetDraft     = "get_draft"
	MethodFind         = "find"
)

const maxReply = 1 << 20

// WireTarget says which destination a call is for. It names no credential: a
// destination plugin holds the credentials for the remote service itself.
type WireTarget struct {
	WorkspaceID   string `json:"workspace_id"`
	DestinationID string `json:"destination_id"`
	AccountID     string `json:"account_id"`
}

// WirePublish is the body of fingerprint, create and update. It carries the
// article, because a destination plugin cannot publish what it has not seen.
type WirePublish struct {
	Target               WireTarget                `json:"target"`
	AssetID              string                    `json:"asset_id"`
	RemoteID             string                    `json:"remote_id,omitempty"`
	OperationRef         string                    `json:"operation_ref"`
	Title                string                    `json:"title"`
	Slug                 string                    `json:"slug"`
	Document             content.CanonicalDocument `json:"document"`
	ContentHash          string                    `json:"content_hash"`
	CanonicalURL         string                    `json:"canonical_url,omitempty"`
	Draft                bool                      `json:"draft,omitempty"`
	ExpectedVersionToken string                    `json:"expected_version_token,omitempty"`
}

// WireDelete is the body of delete.
type WireDelete struct {
	Target       WireTarget `json:"target"`
	RemoteID     string     `json:"remote_id"`
	OperationRef string     `json:"operation_ref"`
}

// WireRead is the body of get and get_draft.
type WireRead struct {
	Target   WireTarget `json:"target"`
	RemoteID string     `json:"remote_id"`
}

// WireFind is the body of find: look for what an earlier attempt with this
// operation reference may have written.
type WireFind struct {
	Target    WireTarget `json:"target"`
	Reference string     `json:"reference"`
}

// WireRemote is what a plugin answers for create, update, get and get_draft.
type WireRemote struct {
	RemoteID     string `json:"remote_id"`
	URL          string `json:"url"`
	CanonicalURL string `json:"canonical_url,omitempty"`
	VersionToken string `json:"version_token,omitempty"`
	ContentHash  string `json:"content_hash"`
	Slug         string `json:"slug,omitempty"`
	Draft        bool   `json:"draft,omitempty"`
}

// WireFound is what a plugin answers for find.
type WireFound struct {
	Found  bool        `json:"found"`
	Remote *WireRemote `json:"remote,omitempty"`
}

// WireFingerprint is what a plugin answers for fingerprint: the content_hash
// that get will report once this request has been delivered.
type WireFingerprint struct {
	ContentHash string `json:"content_hash"`
}

// WireError is the body of a plugin's refusal. Class says how HCI must react
// and defaults from the HTTP status when the plugin leaves it out.
type WireError struct {
	Error struct {
		Class             string `json:"class"`
		Code              string `json:"code"`
		Message           string `json:"message"`
		RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
	} `json:"error"`
}

var knownClasses = map[publishing.Class]bool{
	publishing.ClassRetryable: true, publishing.ClassRateLimited: true, publishing.ClassAmbiguous: true,
	publishing.ClassTerminal: true, publishing.ClassAuth: true, publishing.ClassUnsupported: true,
	publishing.ClassNotFound: true, publishing.ClassRemoteChanged: true,
}

// Directory finds the adapter for a destination kind a plugin provides. It
// implements publishing.Dynamic.
type Directory struct {
	Store   Store
	Secrets SecretResolver
	HTTP    *Client
	Clock   func() time.Time

	mu       sync.Mutex
	breakers map[identity.ID]*circuitbreaker.CircuitBreaker
}

// Adapter returns the adapter of the enabled plugin that provides kind in ws.
func (d *Directory) Adapter(ctx context.Context, ws identity.ID, kind string) (publishing.Adapter, bool, error) {
	p, err := d.Store.ByDestinationKind(ctx, nil, ws, kind)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if p.Status != StatusEnabled {
		return nil, false, nil
	}
	return &remote{d: d, p: p}, true, nil
}

// StaticSecret resolves every reference to one secret. It is for tools that
// talk to a single plugin by hand, such as `hci plugin test`.
type StaticSecret string

// Resolve returns the secret.
func (s StaticSecret) Resolve(identity.ID, string) (string, error) { return string(s), nil }

// NewAdapter makes the adapter for one plugin without a database. The service
// finds plugins through Directory instead.
func NewAdapter(p Plugin, secrets SecretResolver, hc *Client, clock func() time.Time) publishing.Adapter {
	return &remote{d: &Directory{Secrets: secrets, HTTP: hc, Clock: clock}, p: p}
}

func (d *Directory) breaker(p Plugin) *circuitbreaker.CircuitBreaker {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.breakers == nil {
		d.breakers = map[identity.ID]*circuitbreaker.CircuitBreaker{}
	}
	cb, ok := d.breakers[p.ID]
	if !ok {
		cb = circuitbreaker.New(circuitbreaker.Config{Name: "destination:" + p.Name, MaxFailures: 5, ResetTimeout: 30 * time.Second,
			ResetTimeoutJitter: 0.2, MaxHalfOpenRequests: 1})
		d.breakers[p.ID] = cb
	}
	return cb
}

// remote is a publishing.Adapter that calls a plugin.
type remote struct {
	d *Directory
	p Plugin
}

var (
	_ publishing.Adapter         = (*remote)(nil)
	_ publishing.Drafter         = (*remote)(nil)
	_ publishing.ConfigValidator = (*remote)(nil)
)

// ValidateConfig refuses a stored key: the plugin keeps the credentials for its
// remote service, so HCI has nothing to hand it.
func (r *remote) ValidateConfig(ref string) error {
	if ref != "" {
		return errors.New("this destination keeps its credentials inside the plugin; no key is stored in HCI")
	}
	return nil
}

func target(t publishing.Target) WireTarget {
	return WireTarget{WorkspaceID: t.WorkspaceID.String(), DestinationID: t.DestinationID.String(), AccountID: t.AccountID}
}

func publish(req publishing.PublishRequest) WirePublish {
	return WirePublish{Target: target(req.Target), AssetID: req.AssetID.String(), RemoteID: req.RemoteID, OperationRef: req.OperationRef,
		Title: req.Title, Slug: req.Slug, Document: req.Document.WithoutHidden(), ContentHash: req.ContentHash, CanonicalURL: req.CanonicalURL,
		Draft: req.Draft, ExpectedVersionToken: req.ExpectedVersionToken}
}

func (w WireRemote) publication() publishing.RemotePublication {
	return publishing.RemotePublication{RemoteID: w.RemoteID, URL: w.URL, CanonicalURL: w.CanonicalURL, VersionToken: w.VersionToken,
		ContentHash: w.ContentHash, Slug: w.Slug, Draft: w.Draft}
}

func (r *remote) Capabilities(ctx context.Context) (publishing.Capabilities, error) {
	var c publishing.Capabilities
	err := r.call(ctx, MethodCapabilities, struct{}{}, "", &c)
	return c, err
}

// Fingerprint asks the plugin, because only it knows how it stores an article.
// The adapter contract gives it no context, so the call has its own limit.
func (r *remote) Fingerprint(req publishing.PublishRequest) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var f WireFingerprint
	if err := r.call(ctx, MethodFingerprint, publish(req), "", &f); err != nil {
		return "", err
	}
	if f.ContentHash == "" {
		return "", publishing.NewAdapterError(publishing.ClassTerminal, "bad_reply", "the plugin returned no content_hash for the fingerprint")
	}
	return f.ContentHash, nil
}

func (r *remote) write(ctx context.Context, method string, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	var w WireRemote
	if err := r.call(ctx, method, publish(req), req.OperationRef, &w); err != nil {
		return publishing.RemotePublication{}, err
	}
	return r.check(w)
}

func (r *remote) Create(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	return r.write(ctx, MethodCreate, req)
}

func (r *remote) Update(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	return r.write(ctx, MethodUpdate, req)
}

func (r *remote) Delete(ctx context.Context, req publishing.DeleteRequest) error {
	return r.call(ctx, MethodDelete, WireDelete{Target: target(req.Target), RemoteID: req.RemoteID, OperationRef: req.OperationRef},
		req.OperationRef, nil)
}

func (r *remote) read(ctx context.Context, method string, t publishing.Target, id string) (publishing.RemotePublication, error) {
	var w WireRemote
	if err := r.call(ctx, method, WireRead{Target: target(t), RemoteID: id}, "", &w); err != nil {
		return publishing.RemotePublication{}, err
	}
	return r.check(w)
}

func (r *remote) Get(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	return r.read(ctx, MethodGet, t, id)
}

func (r *remote) GetDraft(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	return r.read(ctx, MethodGetDraft, t, id)
}

func (r *remote) FindByIdempotencyReference(ctx context.Context, t publishing.Target, ref string) (publishing.RemotePublication, bool, error) {
	var f WireFound
	if err := r.call(ctx, MethodFind, WireFind{Target: target(t), Reference: ref}, "", &f); err != nil {
		return publishing.RemotePublication{}, false, err
	}
	if !f.Found {
		return publishing.RemotePublication{}, false, nil
	}
	if f.Remote == nil {
		return publishing.RemotePublication{}, false, publishing.NewAdapterError(publishing.ClassTerminal, "bad_reply", "found without a publication")
	}
	p, err := r.check(*f.Remote)
	return p, err == nil, err
}

// check refuses an answer the worker could not act on.
func (r *remote) check(w WireRemote) (publishing.RemotePublication, error) {
	if w.RemoteID == "" || w.ContentHash == "" {
		return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassTerminal, "bad_reply",
			"the plugin's answer lacks remote_id or content_hash")
	}
	return w.publication(), nil
}

// call makes one signed POST. Whatever happens, the error it returns says
// whether the request may have taken effect, because the worker's next step
// depends on it.
func (r *remote) call(ctx context.Context, method string, in any, idemKey string, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return publishing.NewAdapterError(publishing.ClassTerminal, "encode", err.Error())
	}
	secret, err := r.d.Secrets.Resolve(r.p.WorkspaceID, r.p.SecretRef)
	if err != nil {
		// HCI cannot sign: nothing was sent, and waiting may fix it.
		return publishing.NewAdapterError(publishing.ClassRetryable, "secret_unavailable", "the plugin's signing secret cannot be read")
	}
	var aerr *publishing.AdapterError
	berr := r.d.breaker(r.p).ExecuteCtx(ctx, func(ctx context.Context) error {
		aerr = r.send(ctx, method, body, idemKey, []byte(secret), out)
		// A refusal means the plugin is up; only failure of the plugin itself counts.
		if aerr != nil && (aerr.Class == publishing.ClassRetryable || aerr.Class == publishing.ClassAmbiguous) && aerr.Code != "circuit_open" {
			return aerr
		}
		return nil
	})
	if errors.Is(berr, circuitbreaker.ErrOpen) {
		return publishing.NewAdapterError(publishing.ClassRetryable, "circuit_open", "the plugin has been failing; not calling it for a moment")
	}
	return aerrOrNil(aerr)
}

func aerrOrNil(e *publishing.AdapterError) error {
	if e == nil {
		return nil
	}
	return e
}

func (r *remote) send(ctx context.Context, method string, body []byte, idemKey string, secret []byte, out any) *publishing.AdapterError {
	ts := strconv.FormatInt(r.d.Clock().UTC().Unix(), 10)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.p.BaseURL+DestinationPath+"/"+method, bytes.NewReader(body))
	if err != nil {
		return publishing.NewAdapterError(publishing.ClassTerminal, "request", err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hci-plugin-host")
	req.Header.Set(HeaderSignature, Sign(body, ts, secret))
	req.Header.Set(HeaderTimestamp, ts)
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := r.d.HTTP.Do(req)
	if err != nil {
		return sendFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return publishing.NewAdapterError(publishing.ClassAmbiguous, "read_failed", "the plugin's answer could not be read")
	}
	if len(raw) > maxReply {
		return publishing.NewAdapterError(publishing.ClassAmbiguous, "reply_too_large", "the plugin's answer is too large")
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out == nil || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			// The write may have happened; the answer is unusable.
			return publishing.NewAdapterError(publishing.ClassAmbiguous, "bad_reply", "the plugin's answer is not valid JSON")
		}
		return nil
	}
	return refusal(resp, raw)
}

// sendFailure classifies a transport error. A failure before the request left
// (no connection) had no effect; a timeout or cut connection may have.
func sendFailure(err error) *publishing.AdapterError {
	if errors.Is(err, ErrBlockedAddress) {
		return publishing.NewAdapterError(publishing.ClassTerminal, "address_blocked", "the plugin's address is not allowed")
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return publishing.NewAdapterError(publishing.ClassRetryable, "unreachable", "the plugin could not be reached")
	}
	return publishing.NewAdapterError(publishing.ClassAmbiguous, "no_answer", "the plugin did not answer")
}

// refusal turns a non-2xx answer into an AdapterError. A plugin may say what it
// means in the body; otherwise the status decides. A server error is treated as
// possibly applied: only the plugin knows it was not.
func refusal(resp *http.Response, raw []byte) *publishing.AdapterError {
	var we WireError
	_ = json.Unmarshal(raw, &we)
	class := publishing.Class(we.Error.Class)
	if !knownClasses[class] {
		switch c := resp.StatusCode; {
		case c == http.StatusUnauthorized || c == http.StatusForbidden:
			class = publishing.ClassAuth
		case c == http.StatusNotFound:
			class = publishing.ClassNotFound
		case c == http.StatusConflict || c == http.StatusPreconditionFailed:
			class = publishing.ClassRemoteChanged
		case c == http.StatusTooManyRequests:
			class = publishing.ClassRateLimited
		case c == http.StatusNotImplemented:
			class = publishing.ClassUnsupported
		case c >= 500:
			class = publishing.ClassAmbiguous
		default:
			class = publishing.ClassTerminal
		}
	}
	code := we.Error.Code
	if code == "" {
		code = "http_" + strconv.Itoa(resp.StatusCode)
	}
	msg := we.Error.Message
	if msg == "" {
		msg = fmt.Sprintf("the plugin answered %d", resp.StatusCode)
	}
	e := publishing.NewAdapterError(class, trim(code, 64), trim(msg, 300))
	if class == publishing.ClassRateLimited {
		secs := we.Error.RetryAfterSeconds
		if h, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs == 0 {
			secs = h
		}
		e.RetryAfter = time.Duration(min(max(secs, 1), 3600)) * time.Second
	}
	return e
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

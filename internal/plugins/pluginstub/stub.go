// Package pluginstub is a small destination plugin that keeps pages in memory.
// It is the reference for the destination protocol: tests run HCI against it,
// and `hci plugin test` can run the conformance checks against any plugin.
package pluginstub

import (
	"crypto/hmac"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dhawalhost/hci/internal/plugins"
)

// Manifest is what the stub publishes.
const Manifest = `{"schema":1,"name":"stubpages","version":"1.0.0","description":"Keeps pages in memory",
"provides":["destination","events"],"events":["revision.created"],"scopes":["read"],
"destination":{"kind":"stub_pages","config_fields":[{"name":"site","label":"Site"}]}}`

type page struct {
	ID, Slug, Title, Hash, URL string
	Version                    int
	Draft                      bool
	Ref                        string
}

// Stub is the plugin. Its zero value is not usable; use New.
type Stub struct {
	Clock     func() time.Time
	Tolerance time.Duration
	// Manifest is served at the well-known path; it defaults to the Manifest
	// constant. Set it before the stub starts serving.
	Manifest string

	mu     sync.Mutex
	secret []byte
	pages  map[string]*page
	byRef  map[string]string
	n      int
	calls  []string
	events [][]byte
	fail   func(method string) (int, string)
	cut    func(method string) bool
}

// SetSecret changes the signing secret the stub accepts.
func (s *Stub) SetSecret(secret string) {
	s.mu.Lock()
	s.secret = []byte(secret)
	s.mu.Unlock()
}

// SetFail makes the stub refuse calls before it does anything: f returns the HTTP
// status and body to send, or 0 to carry on. Nil clears it.
func (s *Stub) SetFail(f func(method string) (int, string)) {
	s.mu.Lock()
	s.fail = f
	s.mu.Unlock()
}

// SetCut makes the stub apply a write and then hang up without answering, which
// is what a timeout after the write looks like. Nil clears it.
func (s *Stub) SetCut(f func(method string) bool) {
	s.mu.Lock()
	s.cut = f
	s.mu.Unlock()
}

// New returns a stub that checks signatures made with secret.
func New(secret string, clock func() time.Time) *Stub {
	return &Stub{secret: []byte(secret), Clock: clock, Tolerance: 5 * time.Minute, pages: map[string]*page{}, byRef: map[string]string{}}
}

// Calls lists the destination methods called so far, in order.
func (s *Stub) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// Events lists the event bodies received.
func (s *Stub) Events() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.events...)
}

// Pages says how many pages the stub holds, drafts included.
func (s *Stub) Pages() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pages)
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, status int, class, code, msg string) {
	var e plugins.WireError
	e.Error.Class, e.Error.Code, e.Error.Message = class, code, msg
	reply(w, status, e)
}

func (s *Stub) verify(r *http.Request, body []byte) bool {
	ts := r.Header.Get(plugins.HeaderTimestamp)
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	age := s.Clock().Sub(time.Unix(sec, 0))
	if age > s.Tolerance || age < -s.Tolerance {
		return false
	}
	s.mu.Lock()
	secret := s.secret
	s.mu.Unlock()
	want := plugins.Sign(body, ts, secret)
	return hmac.Equal([]byte(want), []byte(r.Header.Get(plugins.HeaderSignature)))
}

func (s *Stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == plugins.ManifestPath {
		m := s.Manifest
		if m == "" {
			m = Manifest
		}
		_, _ = w.Write([]byte(m))
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if r.Method != http.MethodPost || !s.verify(r, body) {
		refuse(w, http.StatusUnauthorized, "", "bad_signature", "the signature does not verify")
		return
	}
	if r.URL.Path == plugins.EventsPath {
		s.mu.Lock()
		s.events = append(s.events, body)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	method, ok := strings.CutPrefix(r.URL.Path, plugins.DestinationPath+"/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	s.calls = append(s.calls, method)
	fail, cut := s.fail, s.cut
	s.mu.Unlock()
	if fail != nil {
		if st, b := fail(method); st != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			_, _ = w.Write([]byte(b))
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch method {
	case plugins.MethodCapabilities:
		reply(w, 200, map[string]any{"update": true, "delete": true, "idempotency_reference": true, "optimistic_concurrency": true,
			"unsupported_blocks": "omitted", "draft": true, "canonical_url": true})
	case plugins.MethodFingerprint:
		var q plugins.WirePublish
		if !decode(w, body, &q) {
			return
		}
		reply(w, 200, plugins.WireFingerprint{ContentHash: q.ContentHash})
	case plugins.MethodCreate:
		var q plugins.WirePublish
		if !decode(w, body, &q) {
			return
		}
		if id, seen := s.byRef[q.OperationRef]; seen && q.OperationRef != "" {
			reply(w, 200, s.pages[id].wire())
			return
		}
		s.n++
		p := &page{ID: fmt.Sprintf("page-%d", s.n), Slug: q.Slug, Title: q.Title, Hash: q.ContentHash, Version: 1, Draft: q.Draft, Ref: q.OperationRef,
			URL: "https://stub.example/" + q.Slug}
		s.pages[p.ID] = p
		s.byRef[q.OperationRef] = p.ID
		if cut != nil && cut(method) {
			hangUp(w)
			return
		}
		reply(w, 201, p.wire())
	case plugins.MethodUpdate:
		var q plugins.WirePublish
		if !decode(w, body, &q) {
			return
		}
		p, ok := s.pages[q.RemoteID]
		if !ok {
			refuse(w, 404, "", "not_found", "no such page")
			return
		}
		if q.ExpectedVersionToken != "" && q.ExpectedVersionToken != p.token() {
			refuse(w, 409, "", "changed", "the page changed since the version you hold")
			return
		}
		p.Title, p.Hash, p.Draft, p.Version = q.Title, q.ContentHash, q.Draft, p.Version+1
		reply(w, 200, p.wire())
	case plugins.MethodDelete:
		var q plugins.WireDelete
		if !decode(w, body, &q) {
			return
		}
		if _, ok := s.pages[q.RemoteID]; !ok {
			refuse(w, 404, "", "not_found", "no such page")
			return
		}
		delete(s.pages, q.RemoteID)
		w.WriteHeader(http.StatusNoContent)
	case plugins.MethodGet, plugins.MethodGetDraft:
		var q plugins.WireRead
		if !decode(w, body, &q) {
			return
		}
		p, ok := s.pages[q.RemoteID]
		if !ok || (p.Draft && method == plugins.MethodGet) {
			refuse(w, 404, "", "not_found", "no such page")
			return
		}
		reply(w, 200, p.wire())
	case plugins.MethodFind:
		var q plugins.WireFind
		if !decode(w, body, &q) {
			return
		}
		if id, ok := s.byRef[q.Reference]; ok {
			if p, live := s.pages[id]; live {
				wr := p.wire()
				reply(w, 200, plugins.WireFound{Found: true, Remote: &wr})
				return
			}
		}
		reply(w, 200, plugins.WireFound{})
	default:
		refuse(w, 501, "", "unsupported", "no such method")
	}
}

func (p *page) token() string { return "v" + strconv.Itoa(p.Version) }

func (p *page) wire() plugins.WireRemote {
	return plugins.WireRemote{RemoteID: p.ID, URL: p.URL, VersionToken: p.token(), ContentHash: p.Hash, Slug: p.Slug, Draft: p.Draft}
}

func decode(w http.ResponseWriter, b []byte, v any) bool {
	if err := json.Unmarshal(b, v); err != nil {
		refuse(w, 400, "", "bad_request", "the body is not valid JSON")
		return false
	}
	return true
}

func hangUp(w http.ResponseWriter) {
	if h, ok := w.(http.Hijacker); ok {
		if c, _, err := h.Hijack(); err == nil {
			_ = c.Close()
		}
	}
}

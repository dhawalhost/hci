// Command go-events is the smallest useful HCI plugin: it listens for events
// and writes one line for each. It uses only the standard library, because a
// real plugin lives in its own repository and cannot import HCI's internals.
//
//	HCI_PLUGIN_SECRET=<the secret HCI showed> PORT=8300 go run .
//
// Put it behind https, install it from the Plugins page, then check it with
//
//	HCI_PLUGIN_SECRET=<the secret> hci plugin test --local http://127.0.0.1:8300
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

const manifest = `{
  "schema": 1,
  "name": "event-log",
  "version": "1.0.0",
  "description": "Writes a line for every event HCI sends.",
  "provides": ["events"],
  "events": ["revision.created", "publication.published", "publication.failed"],
  "scopes": ["read"]
}`

// tolerance is how far a request's timestamp may be from now. Refusing old
// requests means a copied request cannot be played back later.
const tolerance = 5 * time.Minute

type plugin struct {
	secret []byte
	now    func() time.Time

	mu   sync.Mutex
	seen map[string]bool // delivery is at least once, so the same id can arrive again
}

func newPlugin(secret string) *plugin {
	return &plugin{secret: []byte(secret), now: time.Now, seen: map[string]bool{}}
}

// sign is what HCI does: the hex HMAC-SHA256 of timestamp + "." + body.
func sign(secret, body []byte, timestamp string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(timestamp + "."))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// verified reports whether the request really came from HCI and is fresh.
func (p *plugin) verified(r *http.Request, body []byte) bool {
	ts := r.Header.Get("X-Webhook-Timestamp")
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	if age := p.now().Sub(time.Unix(sec, 0)); age > tolerance || age < -tolerance {
		return false
	}
	want := sign(p.secret, body, ts)
	return hmac.Equal([]byte(want), []byte(r.Header.Get("X-Webhook-Signature")))
}

func (p *plugin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/.well-known/hci-plugin.json":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, manifest)
	case r.Method == http.MethodPost && r.URL.Path == "/hci/events":
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil || !p.verified(r, body) {
			http.Error(w, "signature does not verify", http.StatusUnauthorized)
			return
		}
		var e struct {
			ID   string         `json:"id"`
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal(body, &e) != nil || e.ID == "" {
			http.Error(w, "not an event", http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		again := p.seen[e.ID]
		p.seen[e.ID] = true
		p.mu.Unlock()
		if !again {
			log.Printf("event %s %s %v", e.ID, e.Type, e.Data)
		}
		w.WriteHeader(http.StatusNoContent) // any 2xx tells HCI the event was taken
	default:
		http.NotFound(w, r)
	}
}

func main() {
	secret := os.Getenv("HCI_PLUGIN_SECRET")
	if secret == "" {
		log.Fatal("set HCI_PLUGIN_SECRET to the signing secret HCI showed when you installed the plugin")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8300"
	}
	srv := &http.Server{Addr: "127.0.0.1:" + port, Handler: newPlugin(secret), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

package httptransport_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
	httptransport "github.com/dhawalhost/hci/internal/transport/http"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const (
	wsA  = "01J00000000000000000000A01"
	wsB  = "01J00000000000000000000B01"
	tokA = "token-for-workspace-a-0001"
	tokB = "token-for-workspace-b-0001"
)

type api struct {
	t   *testing.T
	srv *httptest.Server
	db  *pgtest.DB
}

func setup(t *testing.T, maxBody int64) *api {
	t.Helper()
	db := pgtest.New(t)
	db.Workspace(t, wsA, "A")
	db.Workspace(t, wsB, "B")
	ids := identity.NewGenerator(time.Now, rand.New(rand.NewSource(5)))
	authn, err := auth.ParseStaticTokens(fmt.Sprintf("%s=%s:alice,%s=%s:bob:service", tokA, wsA, tokB, wsB))
	if err != nil {
		t.Fatal(err)
	}
	h := httptransport.NewHandler(httptransport.Deps{
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Content: app.NewContentService(db.Runtime, ids, time.Now),
		Publishing: app.NewPublishingService(db.Runtime, ids, time.Now, app.NewAdapters(db.Runtime, ids, time.Now, "https://blog.test")),
		Auth:       authn, DB: db.Runtime, IDs: ids, MaxBodyBytes: maxBody,
	})
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &api{t, s, db}
}

type resp struct {
	Status int
	Header http.Header
	Body   map[string]any
	Raw    []byte
}

func (a *api) do(method, path, token, key string, body any, hdr ...string) resp {
	a.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequestWithContext(context.Background(), method, a.srv.URL+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer r.Body.Close()
	raw, _ := io.ReadAll(r.Body)
	out := resp{Status: r.StatusCode, Header: r.Header, Raw: raw}
	_ = json.Unmarshal(raw, &out.Body)
	return out
}

func m(v any) map[string]any { x, _ := v.(map[string]any); return x }

func createBody() map[string]any {
	return map[string]any{
		"content_type": "article", "title": "Understanding Go Concurrency", "slug": "understanding-go-concurrency",
		"initial_source": map[string]any{"format": "markdown", "raw": "# Understanding Go Concurrency\n"},
		"document": map[string]any{"schema_version": 1,
			"metadata": map[string]any{"title": "Understanding Go Concurrency", "locale": "en-IN", "tags": []string{"golang"}},
			"blocks":   []any{map[string]any{"id": "b1", "type": "heading", "text": "Understanding Go Concurrency"}}},
		"message": "Initial import",
	}
}

func errCode(r resp) string { return fmt.Sprint(m(r.Body["error"])["code"]) }

func TestCreateAndReadAssetAndRevision(t *testing.T) {
	a := setup(t, 1<<20)
	c := a.do("POST", "/v1/assets", tokA, "idem-key-1", createBody())
	if c.Status != 201 {
		t.Fatalf("status %d: %s", c.Status, c.Raw)
	}
	asset, rev := m(c.Body["asset"]), m(c.Body["revision"])
	if c.Body["result"] != "head_advanced" || asset["workspace_id"] != wsA || asset["status"] != "draft" || asset["version"].(float64) != 1 {
		t.Fatalf("body: %s", c.Raw)
	}
	assetID, revID := asset["id"].(string), rev["id"].(string)
	if len(assetID) != 26 || asset["head_revision_id"] != revID {
		t.Fatalf("ids: %s", c.Raw)
	}
	wantETag := fmt.Sprintf(`"asset-v1-head-%s"`, revID)
	if c.Header.Get("ETag") != wantETag || c.Header.Get("Location") != "/v1/assets/"+assetID {
		t.Fatalf("headers: %v", c.Header)
	}
	if !strings.HasPrefix(c.Body["request_id"].(string), "req_") || c.Header.Get("X-Request-ID") != c.Body["request_id"] {
		t.Fatalf("request id: %v / %v", c.Body["request_id"], c.Header.Get("X-Request-ID"))
	}

	g := a.do("GET", "/v1/assets/"+assetID, tokA, "", nil)
	if g.Status != 200 || g.Header.Get("ETag") != wantETag || m(g.Body["asset"])["id"] != assetID {
		t.Fatalf("get asset: %d %s", g.Status, g.Raw)
	}
	if m(g.Body["asset"])["slug"] != "understanding-go-concurrency" {
		t.Fatalf("slug: %s", g.Raw)
	}

	r := a.do("GET", "/v1/assets/"+assetID+"/revisions/"+revID, tokA, "", nil)
	rv := m(r.Body["revision"])
	if r.Status != 200 || rv["sequence"].(float64) != 1 || len(rv["parents"].([]any)) != 0 {
		t.Fatalf("get revision: %d %s", r.Status, r.Raw)
	}
	if rv["content_hash"] != rev["content_hash"] || len(rv["content_hash"].(string)) != 64 || rv["source_hash"] == nil {
		t.Fatalf("hashes: %s", r.Raw)
	}
	if m(rv["original"])["raw"] != "# Understanding Go Concurrency\n" || m(rv["document"])["schema_version"].(float64) != 1 {
		t.Fatalf("original/document: %s", r.Raw)
	}
	if rv["canonicalization_version"].(float64) != 1 || m(rv["created_by"])["id"] != "alice" {
		t.Fatalf("provenance: %s", r.Raw)
	}

	l := a.do("GET", "/v1/assets/"+assetID+"/revisions", tokA, "", nil)
	items := l.Body["items"].([]any)
	if l.Status != 200 || len(items) != 1 || l.Body["next_cursor"] != nil {
		t.Fatalf("list: %s", l.Raw)
	}
	if _, has := m(items[0])["document"]; has {
		t.Fatal("list must not include bodies")
	}
}

func TestIdempotencyOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	first := a.do("POST", "/v1/assets", tokA, "idem-key-1", createBody())
	replay := a.do("POST", "/v1/assets", tokA, "idem-key-1", createBody())
	if replay.Status != 201 || replay.Header.Get("Idempotent-Replayed") != "true" || first.Header.Get("Idempotent-Replayed") != "" {
		t.Fatalf("replay headers: %v", replay.Header)
	}
	if m(replay.Body["asset"])["id"] != m(first.Body["asset"])["id"] || m(replay.Body["revision"])["id"] != m(first.Body["revision"])["id"] {
		t.Fatal("replay must return the same logical resources")
	}
	if replay.Body["request_id"] == first.Body["request_id"] {
		t.Fatal("each HTTP request has its own request_id")
	}
	b := createBody()
	b["title"] = "Different"
	diff := a.do("POST", "/v1/assets", tokA, "idem-key-1", b)
	if diff.Status != 409 || errCode(diff) != "idempotency_key_reused" {
		t.Fatalf("%d %s", diff.Status, diff.Raw)
	}
	var n int
	_ = a.db.Owner.QueryRow(context.Background(), `SELECT count(*) FROM content_assets`).Scan(&n)
	if n != 1 {
		t.Fatalf("assets = %d", n)
	}
}

func TestRequestValidationAndErrorEnvelope(t *testing.T) {
	a := setup(t, 4096)
	big := createBody()
	big["initial_source"] = map[string]any{"format": "markdown", "raw": strings.Repeat("x", 8000)}
	badDoc := createBody()
	badDoc["document"].(map[string]any)["schema_version"] = 9
	dup := createBody()
	dup["document"].(map[string]any)["blocks"] = []any{
		map[string]any{"id": "b", "type": "p"}, map[string]any{"id": "b", "type": "p"}}
	unk := createBody()
	unk["surprise"] = true
	unkDoc := createBody()
	unkDoc["document"].(map[string]any)["mystery"] = 1

	cases := []struct {
		name, key string
		body      any
		status    int
		code      string
	}{
		{"missing idempotency key", "", createBody(), 400, "idempotency_key_required"},
		{"short idempotency key", "abc", createBody(), 400, "idempotency_key_invalid"},
		{"malformed json", "idem-key-1", "{not json", 400, "invalid_request"},
		{"trailing data", "idem-key-1", `{"a":1} {"b":2}`, 400, "invalid_request"},
		{"unknown top-level field", "idem-key-1", unk, 400, "invalid_request"},
		{"unknown document field", "idem-key-1", unkDoc, 400, "invalid_request"},
		{"too large", "idem-key-1", big, 413, "payload_too_large"},
		{"unsupported schema", "idem-key-1", badDoc, 422, "document_schema_unsupported"},
		{"duplicate block ids", "idem-key-1", dup, 422, "validation_failed"},
		{"workspace in body is not a field", "idem-key-1", map[string]any{"workspace_id": wsB}, 400, "invalid_request"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := a.do("POST", "/v1/assets", tokA, c.key, c.body)
			if r.Status != c.status || errCode(r) != c.code {
				t.Fatalf("got %d %s; want %d %s", r.Status, r.Raw, c.status, c.code)
			}
			if r.Body["request_id"] == nil || m(r.Body["error"])["message"] == "" {
				t.Fatalf("envelope incomplete: %s", r.Raw)
			}
		})
	}
	// Slug conflict.
	if r := a.do("POST", "/v1/assets", tokA, "idem-key-1", createBody()); r.Status != 201 {
		t.Fatal(r.Raw)
	}
	if r := a.do("POST", "/v1/assets", tokA, "idem-key-2", createBody()); r.Status != 409 || errCode(r) != "slug_conflict" {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
}

func TestAuthentication(t *testing.T) {
	a := setup(t, 1<<20)
	for _, tok := range []string{"", "wrong-token-wrong-token", tokA[:len(tokA)-1]} {
		r := a.do("GET", "/v1/assets/01J00000000000000000000Z01", tok, "", nil)
		if r.Status != 401 || errCode(r) != "unauthenticated" || r.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("token %q: %d %s", tok, r.Status, r.Raw)
		}
	}
	if r := a.do("POST", "/v1/assets", "", "idem-key-1", createBody()); r.Status != 401 {
		t.Errorf("unauthenticated create: %d", r.Status)
	}
}

func TestTenantIsolationOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	c := a.do("POST", "/v1/assets", tokA, "idem-key-1", createBody())
	assetID, revID := m(c.Body["asset"])["id"].(string), m(c.Body["revision"])["id"].(string)
	for _, p := range []string{"/v1/assets/" + assetID, "/v1/assets/" + assetID + "/revisions", "/v1/assets/" + assetID + "/revisions/" + revID} {
		r := a.do("GET", p, tokB, "", nil)
		if r.Status != 404 {
			t.Errorf("%s as tenant B: %d %s", p, r.Status, r.Raw)
		}
	}
	// Tenant B may reuse key and slug independently, and ends up with its own asset.
	rb := a.do("POST", "/v1/assets", tokB, "idem-key-1", createBody())
	if rb.Status != 201 || m(rb.Body["asset"])["workspace_id"] != wsB || m(rb.Body["asset"])["id"] == assetID {
		t.Fatalf("%d %s", rb.Status, rb.Raw)
	}
	// Workspace from the request body is never honoured: unknown field is rejected outright.
	b := createBody()
	b["workspace_id"] = wsB
	if r := a.do("POST", "/v1/assets", tokA, "idem-key-9", b); r.Status != 400 {
		t.Fatalf("body workspace_id must be rejected: %d", r.Status)
	}
	// Actor type derived from credentials.
	gb := a.do("GET", "/v1/assets/"+m(rb.Body["asset"])["id"].(string)+"/revisions/"+m(rb.Body["revision"])["id"].(string), tokB, "", nil)
	if m(m(gb.Body["revision"])["created_by"])["type"] != "service" {
		t.Fatalf("actor: %s", gb.Raw)
	}
}

func TestPathAndQueryValidation(t *testing.T) {
	a := setup(t, 1<<20)
	c := a.do("POST", "/v1/assets", tokA, "idem-key-1", createBody())
	id := m(c.Body["asset"])["id"].(string)
	for path, want := range map[string]string{
		"/v1/assets/not-a-ulid":                                      "invalid_id",
		"/v1/assets/" + id + "/revisions/zzz":                        "invalid_id",
		"/v1/assets/" + id + "/revisions?limit=0":                    "invalid_limit",
		"/v1/assets/" + id + "/revisions?limit=abc":                  "invalid_limit",
		"/v1/assets/" + id + "/revisions?cursor=garbage!":            "invalid_cursor",
		"/v1/assets/01J00000000000000000000Z01":                      "asset_not_found",
		"/v1/assets/" + id + "/revisions/01J00000000000000000000Z02": "revision_not_found",
	} {
		r := a.do("GET", path, tokA, "", nil)
		if errCode(r) != want {
			t.Errorf("%s: %d %s (want %s)", path, r.Status, r.Raw, want)
		}
	}
	// Lowercase ULIDs in the path normalise to the same resource.
	if r := a.do("GET", "/v1/assets/"+strings.ToLower(id), tokA, "", nil); r.Status != 200 {
		t.Errorf("lowercase id: %d", r.Status)
	}
}

func TestRequestIDPropagation(t *testing.T) {
	a := setup(t, 1<<20)
	r := a.do("GET", "/v1/assets/not-a-ulid", tokA, "", nil, "X-Request-ID", "client-req-42")
	if r.Header.Get("X-Request-ID") != "client-req-42" || r.Body["request_id"] != "client-req-42" {
		t.Fatalf("%v %s", r.Header, r.Raw)
	}
	r = a.do("GET", "/v1/assets/not-a-ulid", tokA, "", nil, "X-Request-ID", "bad id with spaces\"")
	if !strings.HasPrefix(r.Header.Get("X-Request-ID"), "req_") {
		t.Fatalf("unsafe inbound id must be replaced: %v", r.Header)
	}
}

func TestHealthAndReadiness(t *testing.T) {
	a := setup(t, 1<<20)
	if r := a.do("GET", "/healthz", "", "", nil); r.Status != 200 || r.Body["status"] != "ok" {
		t.Fatalf("healthz: %d %s", r.Status, r.Raw)
	}
	if r := a.do("GET", "/readyz", "", "", nil); r.Status != 200 || r.Body["status"] != "ready" {
		t.Fatalf("readyz: %d %s", r.Status, r.Raw)
	}
	a.db.Runtime.Close()
	if r := a.do("GET", "/readyz", "", "", nil); r.Status != 503 {
		t.Fatalf("readyz with closed pool: %d", r.Status)
	}
	if r := a.do("GET", "/nope", "", "", nil); r.Status != 404 || errCode(r) != "not_found" {
		t.Fatalf("unknown route: %d %s", r.Status, r.Raw)
	}
}

func TestOpaqueExtensionsAndFrontmatterPreservedOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	b := createBody()
	b["initial_source"] = map[string]any{"format": "markdown", "raw": "---\na: 1\n---\nbody\r\n",
		"frontmatter": map[string]any{"a": 1}, "source_metadata": map[string]any{"path": "posts/a.md"}}
	b["document"].(map[string]any)["extensions"] = []any{
		map[string]any{"namespace": "ghost.card", "media_type": "application/json", "payload": map[string]any{"kind": "bookmark"}}}
	c := a.do("POST", "/v1/assets", tokA, "idem-key-1", b)
	if c.Status != 201 {
		t.Fatal(c.Raw)
	}
	aid, rid := m(c.Body["asset"])["id"].(string), m(c.Body["revision"])["id"].(string)
	rv := m(a.do("GET", "/v1/assets/"+aid+"/revisions/"+rid, tokA, "", nil).Body["revision"])
	ext := m(rv["document"])["extensions"].([]any)
	if len(ext) != 1 || m(ext[0])["namespace"] != "ghost.card" || m(m(ext[0])["payload"])["kind"] != "bookmark" {
		t.Fatalf("extension lost: %v", rv["document"])
	}
	o := m(rv["original"])
	if o["raw"] != "---\na: 1\n---\nbody\r\n" || m(o["frontmatter"])["a"].(float64) != 1 || m(o["source_metadata"])["path"] != "posts/a.md" {
		t.Fatalf("original lost: %v", o)
	}
}

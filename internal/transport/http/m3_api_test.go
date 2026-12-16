package httptransport_test

import (
	"encoding/base64"
	"testing"
	"time"
)

func mdDoc(body string) string { return "---\ntitle: Post\n---\n# Post\n\n" + body + "\n" }

func imp(tok, ext, loc, token, at, body string, extra map[string]any) map[string]any {
	b := map[string]any{"provider": "github", "external_account": "acme/blog", "external_id": ext, "location": loc,
		"observed_token": token, "observed_at": at, "content": body, "write_enabled": true}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func ts(min int) string {
	return time.Date(2026, 12, 1, 8, min, 0, 0, time.UTC).Format(time.RFC3339)
}

func TestGitIngestionOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)

	// Acceptance A end-to-end: import, rename, re-ingest.
	r := a.do("POST", "/v1/imports", tokA, "imp-key-0001", imp(tokA, "f1", "posts/a.md", "c1", ts(0), mdDoc("hello"), nil))
	if r.Status != 201 || r.Body["result"] != "imported" || r.Header.Get("Location") == "" {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	src := m(r.Body["source"])
	srcID, assetID := src["id"].(string), src["asset_id"].(string)
	rev1 := m(r.Body["revision"])["id"].(string)
	if src["location"] != "posts/a.md" || src["last_synced_revision_id"] != rev1 || src["last_observed_token"] != "c1" {
		t.Fatalf("source: %s", r.Raw)
	}
	if m(r.Body["asset"])["title"] != "Post" || m(r.Body["revision"])["sequence"].(float64) != 1 {
		t.Fatalf("%s", r.Raw)
	}
	ing := "/v1/sources/" + srcID + "/ingestions"
	mv := a.do("POST", ing, tokA, "ing-key-0001", map[string]any{"observed_token": "c2", "observed_at": ts(1), "location": "archive/a.md", "content": mdDoc("hello")})
	if mv.Status != 200 || mv.Body["result"] != "unchanged" || mv.Body["renamed_from"] != "posts/a.md" || mv.Body["revision"] != nil ||
		m(mv.Body["source"])["asset_id"] != assetID || m(mv.Body["source"])["location"] != "archive/a.md" {
		t.Fatalf("%d %s", mv.Status, mv.Raw)
	}
	ed := a.do("POST", ing, tokA, "ing-key-0002", map[string]any{"observed_token": "c3", "observed_at": ts(2), "location": "archive/a.md", "content_base64": base64.StdEncoding.EncodeToString([]byte(mdDoc("edited")))})
	if ed.Status != 201 || ed.Body["result"] != "revision_created" || ed.Body["revision_result"] != "head_advanced" ||
		m(ed.Body["revision"])["sequence"].(float64) != 2 {
		t.Fatalf("%d %s", ed.Status, ed.Raw)
	}
	// Replay by key, and by natural (source, token) key under a new Idempotency-Key.
	rp := a.do("POST", ing, tokA, "ing-key-0002", map[string]any{"observed_token": "c3", "observed_at": ts(2), "location": "archive/a.md", "content_base64": base64.StdEncoding.EncodeToString([]byte(mdDoc("edited")))})
	if rp.Status != 201 || rp.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("%d %s", rp.Status, rp.Raw)
	}
	nat := a.do("POST", ing, tokA, "ing-key-0003", map[string]any{"observed_token": "c3", "observed_at": ts(2), "location": "archive/a.md", "content": mdDoc("edited")})
	if nat.Status != 201 || m(nat.Body["revision"])["id"] != m(ed.Body["revision"])["id"] {
		t.Fatalf("natural dedupe: %d %s", nat.Status, nat.Raw)
	}
	if l := a.do("GET", "/v1/assets/"+assetID+"/revisions", tokA, "", nil); len(l.Body["items"].([]any)) != 2 {
		t.Fatalf("revisions: %s", l.Raw)
	}
	// Token reused for different content.
	if bad := a.do("POST", ing, tokA, "ing-key-0004", map[string]any{"observed_token": "c3", "observed_at": ts(2), "content": mdDoc("other")}); bad.Status != 409 || errCode(bad) != "observation_token_reused" {
		t.Fatalf("%d %s", bad.Status, bad.Raw)
	}
	// Stale observation.
	st := a.do("POST", ing, tokA, "ing-key-0005", map[string]any{"observed_token": "c0", "observed_at": ts(-0), "content": mdDoc("ancient"), "location": "elsewhere.md"})
	if st.Status != 409 || errCode(st) != "stale_observation" {
		t.Fatalf("%d %s", st.Status, st.Raw)
	}
	// Observation log + source read.
	ol := a.do("GET", "/v1/sources/"+srcID+"/observations?limit=2", tokA, "", nil)
	if ol.Status != 200 || len(ol.Body["items"].([]any)) != 2 || ol.Body["next_cursor"] == nil {
		t.Fatalf("%d %s", ol.Status, ol.Raw)
	}
	if g := a.do("GET", "/v1/sources/"+srcID, tokA, "", nil); g.Status != 200 || m(g.Body["source"])["last_observed_token"] != "c3" || m(g.Body["source"])["location"] != "archive/a.md" {
		t.Fatalf("%d %s", g.Status, g.Raw)
	}
}

func TestImportIdentityAndPreservationOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	first := a.do("POST", "/v1/imports", tokA, "imp-key-0001", imp(tokA, "f1", "a.md", "c1", ts(0), mdDoc("same"), nil))
	srcID := m(first.Body["source"])["id"].(string)

	amb := a.do("POST", "/v1/imports", tokA, "imp-key-0002", imp(tokA, "f2", "moved.md", "c2", ts(1), mdDoc("same"), nil))
	if amb.Status != 409 || errCode(amb) != "identity_ambiguous" {
		t.Fatalf("%d %s", amb.Status, amb.Raw)
	}
	c := m(amb.Body["error"])["details"].(map[string]any)["candidates"].([]any)
	if len(c) != 1 || m(c[0])["source_id"] != srcID || m(c[0])["location"] != "a.md" {
		t.Fatalf("%s", amb.Raw)
	}
	rn := a.do("POST", "/v1/imports", tokA, "imp-key-0003", imp(tokA, "f2", "moved.md", "c2", ts(1), mdDoc("same"), map[string]any{"replaces_source_id": srcID}))
	if rn.Status != 200 || rn.Body["result"] != "unchanged" || rn.Body["renamed_from"] != "a.md" || m(rn.Body["source"])["id"] != srcID {
		t.Fatalf("%d %s", rn.Status, rn.Raw)
	}
	nw := a.do("POST", "/v1/imports", tokA, "imp-key-0004", imp(tokA, "f3", "copy.md", "c3", ts(2), mdDoc("same"), map[string]any{"force_new": true}))
	if nw.Status != 201 || m(nw.Body["asset"])["id"] == m(first.Body["asset"])["id"] {
		t.Fatalf("%d %s", nw.Status, nw.Raw)
	}
	if loc := a.do("POST", "/v1/imports", tokA, "imp-key-0005", imp(tokA, "f4", "copy.md", "c4", ts(2), mdDoc("different"), nil)); loc.Status != 409 || errCode(loc) != "location_in_use" {
		t.Fatalf("%d %s", loc.Status, loc.Raw)
	}

	// Preservation (acceptance C): unsupported block flagged, verbatim.
	rich := "---\ntitle: Rich\ncustom: {a: 1}\n---\n# Rich\n\n<iframe src=\"x\"></iframe>\n"
	pr := a.do("POST", "/v1/imports", tokA, "imp-key-0006", imp(tokA, "f5", "rich.md", "c5", ts(3), rich, nil))
	if pr.Status != 201 {
		t.Fatalf("%d %s", pr.Status, pr.Raw)
	}
	w := pr.Body["warnings"].([]any)
	if len(w) != 1 || m(w[0])["kind"] != "html_block" {
		t.Fatalf("warnings: %s", pr.Raw)
	}
	rid := m(pr.Body["revision"])["id"].(string)
	g := a.do("GET", "/v1/assets/"+m(pr.Body["asset"])["id"].(string)+"/revisions/"+rid, tokA, "", nil)
	blocks := m(m(g.Body["revision"])["document"])["blocks"].([]any)
	if u := m(blocks[1]); u["type"] != "unsupported" || u["text"] != `<iframe src="x"></iframe>` {
		t.Fatalf("unsupported payload lost: %s", g.Raw)
	}

	// Unparseable: first sight -> 422 and nothing stored; known source -> 422 + preserved observation.
	bad := "---\ntitle: [oops\n---\ntext"
	if u := a.do("POST", "/v1/imports", tokA, "imp-key-0007", imp(tokA, "f6", "bad.md", "c6", ts(4), bad, nil)); u.Status != 422 || errCode(u) != "snapshot_unparseable" {
		t.Fatalf("%d %s", u.Status, u.Raw)
	}
	u2 := a.do("POST", "/v1/sources/"+srcID+"/ingestions", tokA, "ing-key-0001", map[string]any{"observed_token": "c9", "observed_at": ts(9), "content": bad})
	if u2.Status != 422 || errCode(u2) != "snapshot_unparseable" || m(m(u2.Body["error"])["details"])["observation_id"] == nil {
		t.Fatalf("%d %s", u2.Status, u2.Raw)
	}
	obs := a.do("GET", "/v1/sources/"+srcID+"/observations", tokA, "", nil)
	last := obs.Body["items"].([]any)
	if m(last[len(last)-1])["outcome"] != "unparseable" || m(last[len(last)-1])["parse_status"] != "unparseable" {
		t.Fatalf("%s", obs.Raw)
	}
}

func TestIngestionValidationAndTenantIsolationOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	r := a.do("POST", "/v1/imports", tokA, "imp-key-0001", imp(tokA, "f1", "a.md", "c1", ts(0), mdDoc("x"), nil))
	srcID := m(r.Body["source"])["id"].(string)
	ing := "/v1/sources/" + srcID + "/ingestions"
	ok := map[string]any{"observed_token": "c2", "observed_at": ts(1), "content": mdDoc("y")}

	for name, tc := range map[string]struct {
		path, key string
		body      any
		status    int
		code      string
	}{
		"no key":          {ing, "", ok, 400, "idempotency_key_required"},
		"no content":      {ing, "k-aaaaaaaa1", map[string]any{"observed_token": "c2", "observed_at": ts(1)}, 422, "validation_failed"},
		"both contents":   {ing, "k-aaaaaaaa2", map[string]any{"observed_token": "c2", "observed_at": ts(1), "content": "a", "content_base64": "YQ=="}, 422, "validation_failed"},
		"bad base64":      {ing, "k-aaaaaaaa3", map[string]any{"observed_token": "c2", "observed_at": ts(1), "content_base64": "!!!"}, 422, "validation_failed"},
		"no observed_at":  {ing, "k-aaaaaaaa4", map[string]any{"observed_token": "c2", "content": "a"}, 422, "validation_failed"},
		"unknown field":   {ing, "k-aaaaaaaa5", map[string]any{"observed_token": "c2", "observed_at": ts(1), "content": "a", "workspace_id": wsB}, 400, "invalid_request"},
		"bad path":        {ing, "k-aaaaaaaa6", map[string]any{"observed_token": "c2", "observed_at": ts(1), "content": "a", "location": "../x.md"}, 422, "validation_failed"},
		"bad source id":   {"/v1/sources/nope/ingestions", "k-aaaaaaaa7", ok, 400, "invalid_id"},
		"unknown source":  {"/v1/sources/01J00000000000000000000Z09/ingestions", "k-aaaaaaaa8", ok, 404, "source_not_found"},
		"import no key":   {"/v1/imports", "", imp(tokA, "f9", "z.md", "c1", ts(0), "x", nil), 400, "idempotency_key_required"},
		"import bad prov": {"/v1/imports", "k-aaaaaaaa9", imp(tokA, "f9", "z.md", "c1", ts(0), "x", map[string]any{"provider": ""}), 422, "validation_failed"},
		"import bad id":   {"/v1/imports", "k-aaaaaaab1", imp(tokA, "f9", "z.md", "c1", ts(0), "x", map[string]any{"replaces_source_id": "zz"}), 422, "validation_failed"},
	} {
		got := a.do("POST", tc.path, tokA, tc.key, tc.body)
		if got.Status != tc.status || errCode(got) != tc.code {
			t.Errorf("%s: %d %s", name, got.Status, got.Raw)
		}
	}
	// Tenant B sees none of it.
	for name, got := range map[string]resp{
		"ingest":  a.do("POST", ing, tokB, "k-bbbbbbbb1", ok),
		"get":     a.do("GET", "/v1/sources/"+srcID, tokB, "", nil),
		"list":    a.do("GET", "/v1/sources/"+srcID+"/observations", tokB, "", nil),
		"replace": a.do("POST", "/v1/imports", tokB, "k-bbbbbbbb2", imp(tokB, "f1", "a.md", "c1", ts(0), "x", map[string]any{"replaces_source_id": srcID})),
	} {
		if got.Status != 404 {
			t.Errorf("%s as tenant B: %d %s", name, got.Status, got.Raw)
		}
	}
	// Same file id and bytes in tenant B is simply a new, independent import.
	if b := a.do("POST", "/v1/imports", tokB, "k-bbbbbbbb3", imp(tokB, "f1", "a.md", "c1", ts(0), mdDoc("x"), nil)); b.Status != 201 {
		t.Errorf("tenant B import: %d %s", b.Status, b.Raw)
	}
}

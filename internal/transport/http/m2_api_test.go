package httptransport_test

import (
	"fmt"
	"testing"
)

func doc(text string) map[string]any {
	return map[string]any{"schema_version": 1, "metadata": map[string]any{"title": "T"},
		"blocks": []any{map[string]any{"id": "b1", "type": "p", "text": text}}}
}

func (a *api) asset(tok, slug string) (assetID, revID string) {
	a.t.Helper()
	b := createBody()
	b["slug"] = slug
	r := a.do("POST", "/v1/assets", tok, "create-"+slug+"-key", b)
	if r.Status != 201 {
		a.t.Fatalf("create asset: %s", r.Raw)
	}
	return m(r.Body["asset"])["id"].(string), m(r.Body["revision"])["id"].(string)
}

func (a *api) source(tok, assetID, ext string, extra map[string]any) string {
	a.t.Helper()
	b := map[string]any{"kind": "git", "provider": "github", "external_account": "acme", "external_id": ext, "location": ext + ".md"}
	for k, v := range extra {
		b[k] = v
	}
	r := a.do("POST", "/v1/assets/"+assetID+"/sources", tok, "", b)
	if r.Status != 201 {
		a.t.Fatalf("register source: %d %s", r.Status, r.Raw)
	}
	return m(r.Body["source"])["id"].(string)
}

func proposal(base, text string, branch any, src string) map[string]any {
	b := map[string]any{"base_revision_id": base, "document": doc(text), "message": text}
	if branch != nil {
		b["allow_branch"] = branch
	}
	if src != "" {
		b["source_id"] = src
	}
	return b
}

func TestSharedAuthorityOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	assetID, r1 := a.asset(tokA, "proof")
	srcGit := a.source(tokA, assetID, "git", map[string]any{"write_enabled": true})
	srcCMS := a.source(tokA, assetID, "cms", map[string]any{"write_enabled": true, "kind": "cms"})
	p := "/v1/assets/" + assetID + "/revisions"

	// Source A advances head.
	ra := a.do("POST", p, tokA, "k-propose-a1", proposal(r1, "git edit", true, srcGit))
	if ra.Status != 201 || ra.Body["result"] != "head_advanced" || m(ra.Body["asset"])["version"].(float64) != 2 || ra.Body["conflict"] != nil {
		t.Fatalf("%d %s", ra.Status, ra.Raw)
	}
	r2a := m(ra.Body["revision"])["id"].(string)
	if ra.Header.Get("ETag") != fmt.Sprintf(`"asset-v2-head-%s"`, r2a) {
		t.Fatalf("etag %v", ra.Header.Get("ETag"))
	}

	// Source B from the same base, branching allowed: sibling + conflict, head untouched.
	rb := a.do("POST", p, tokA, "k-propose-b1", proposal(r1, "cms edit", true, srcCMS))
	if rb.Status != 201 || rb.Body["result"] != "branch_created" {
		t.Fatalf("%d %s", rb.Status, rb.Raw)
	}
	r2b := m(rb.Body["revision"])["id"].(string)
	conflict := m(rb.Body["conflict"])
	if conflict["status"] != "open" || conflict["competing_revision_id"] != r2a || conflict["candidate_revision_id"] != r2b ||
		conflict["base_revision_id"] != r1 || conflict["source_id"] != srcCMS {
		t.Fatalf("conflict: %s", rb.Raw)
	}
	if m(a.do("GET", "/v1/assets/"+assetID, tokA, "", nil).Body["asset"])["head_revision_id"] != r2a {
		t.Fatal("head must not move")
	}

	// Same base, branching NOT allowed: typed 409 with details, revision still preserved.
	rc := a.do("POST", p, tokA, "k-propose-c1", proposal(r1, "third", false, ""))
	if rc.Status != 409 || errCode(rc) != "revision_base_stale" {
		t.Fatalf("%d %s", rc.Status, rc.Raw)
	}
	d := m(m(rc.Body["error"])["details"])
	if d["current_head_revision_id"] != r2a || d["candidate_revision_id"] == nil || d["conflict_id"] == nil {
		t.Fatalf("details: %s", rc.Raw)
	}
	if g := a.do("GET", p+"/"+d["candidate_revision_id"].(string), tokA, "", nil); g.Status != 200 {
		t.Fatalf("rejected candidate must remain readable: %d", g.Status)
	}
	// 409 replays identically.
	rc2 := a.do("POST", p, tokA, "k-propose-c1", proposal(r1, "third", false, ""))
	if rc2.Status != 409 || rc2.Header.Get("Idempotent-Replayed") != "true" || m(m(rc2.Body["error"])["details"])["conflict_id"] != d["conflict_id"] {
		t.Fatalf("replay: %d %s", rc2.Status, rc2.Raw)
	}

	// Explicit merge with both parents, prepared against head R2A.
	mp := "/v1/assets/" + assetID + "/merges"
	bad := a.do("POST", mp, tokA, "k-merge-bad1", map[string]any{"parent_revision_ids": []string{r2a, r2b}, "expected_head_revision_id": r1, "document": doc("m")})
	if bad.Status != 409 || errCode(bad) != "head_moved" || m(m(bad.Body["error"])["details"])["current_head_revision_id"] != r2a {
		t.Fatalf("head_moved: %d %s", bad.Status, bad.Raw)
	}
	mg := a.do("POST", mp, tokA, "k-merge-ok01", map[string]any{"parent_revision_ids": []string{r2b, r2a}, "expected_head_revision_id": r2a, "message": "merge", "document": doc("both")})
	if mg.Status != 201 || mg.Body["result"] != "merged" || len(m(mg.Body["revision"])["parents"].([]any)) != 2 {
		t.Fatalf("%d %s", mg.Status, mg.Raw)
	}
	r3 := m(mg.Body["revision"])["id"].(string)
	if m(mg.Body["asset"])["head_revision_id"] != r3 || m(mg.Body["asset"])["version"].(float64) != 3 {
		t.Fatalf("%s", mg.Raw)
	}

	// Lineage queryable: 5 revisions (R1, R2A, R2B, rejected candidate, R3), merge has two parents.
	l := a.do("GET", p+"?limit=100", tokA, "", nil)
	items := l.Body["items"].([]any)
	if len(items) != 5 {
		t.Fatalf("revisions: %d", len(items))
	}
	for _, it := range items {
		if m(it)["id"] == r3 && len(m(it)["parents"].([]any)) != 2 {
			t.Fatal("merge parents missing in list")
		}
	}

	// Conflicts: list open, resolve one with the merge, dismiss the other.
	cl := a.do("GET", "/v1/assets/"+assetID+"/conflicts?status=open", tokA, "", nil)
	if cl.Status != 200 || len(cl.Body["items"].([]any)) != 2 {
		t.Fatalf("%d %s", cl.Status, cl.Raw)
	}
	cp := "/v1/conflicts/" + conflict["id"].(string) + "/resolutions"
	res := a.do("POST", cp, tokA, "", map[string]any{"action": "merged", "resolution_revision_id": r3})
	if res.Status != 200 || m(res.Body["conflict"])["status"] != "resolved" || m(res.Body["conflict"])["resolution_revision_id"] != r3 {
		t.Fatalf("%d %s", res.Status, res.Raw)
	}
	if again := a.do("POST", cp, tokA, "", map[string]any{"action": "dismissed"}); again.Status != 409 || errCode(again) != "conflict_not_open" {
		t.Fatalf("%d %s", again.Status, again.Raw)
	}
	if bad := a.do("POST", "/v1/conflicts/"+d["conflict_id"].(string)+"/resolutions", tokA, "", map[string]any{"action": "merged", "resolution_revision_id": r1}); bad.Status != 422 || errCode(bad) != "conflict_resolution_invalid" {
		t.Fatalf("%d %s", bad.Status, bad.Raw)
	}
	if ok := a.do("POST", "/v1/conflicts/"+d["conflict_id"].(string)+"/resolutions", tokA, "", map[string]any{"action": "dismissed", "message": "accepted"}); ok.Status != 200 {
		t.Fatalf("%d %s", ok.Status, ok.Raw)
	}
	if n := len(a.do("GET", "/v1/assets/"+assetID+"/conflicts?status=open", tokA, "", nil).Body["items"].([]any)); n != 0 {
		t.Fatalf("open conflicts = %d", n)
	}
}

func TestPreconditionAndValidationErrors(t *testing.T) {
	a := setup(t, 1<<20)
	assetID, r1 := a.asset(tokA, "a")
	p := "/v1/assets/" + assetID + "/revisions"
	noBase := proposal("", "x", true, "")
	noBranch := proposal(r1, "x", nil, "")
	badBase := proposal("nope", "x", true, "")
	other, otherRev := a.asset(tokA, "b")
	_ = other
	foreign := proposal(otherRev, "x", true, "")
	cases := []struct {
		name, key string
		body      any
		status    int
		code      string
	}{
		{"missing base is 428, never inferred", "k-nobase-001", noBase, 428, "precondition_required"},
		{"missing allow_branch", "k-nobranch-1", noBranch, 422, "validation_failed"},
		{"malformed base", "k-badbase-01", badBase, 422, "validation_failed"},
		{"base from another asset", "k-foreign-01", foreign, 422, "revision_parent_invalid"},
		{"missing idempotency key", "", proposal(r1, "x", true, ""), 400, "idempotency_key_required"},
		{"unknown field", "k-unknown-01", map[string]any{"base_revision_id": r1, "allow_branch": true, "document": doc("x"), "workspace_id": wsB}, 400, "invalid_request"},
		{"unknown source", "k-nosrc-0001", proposal(r1, "x", true, "01J00000000000000000000Z09"), 404, "source_not_found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := a.do("POST", p, tokA, c.key, c.body)
			if r.Status != c.status || errCode(r) != c.code {
				t.Fatalf("got %d %s", r.Status, r.Raw)
			}
		})
	}
	mp := "/v1/assets/" + assetID + "/merges"
	if r := a.do("POST", mp, tokA, "k-merge-0001", map[string]any{"parent_revision_ids": []string{r1, r1}, "document": doc("x")}); r.Status != 428 || errCode(r) != "precondition_required" {
		t.Errorf("merge without expected head: %d %s", r.Status, r.Raw)
	}
	if r := a.do("POST", mp, tokA, "k-merge-0002", map[string]any{"parent_revision_ids": []string{r1}, "expected_head_revision_id": r1, "document": doc("x")}); r.Status != 422 || errCode(r) != "revision_parent_invalid" {
		t.Errorf("single parent: %d %s", r.Status, r.Raw)
	}
	r2 := a.do("POST", p, tokA, "k-adv-000001", proposal(r1, "v2", true, ""))
	r2id := m(r2.Body["revision"])["id"].(string)
	if r := a.do("POST", mp, tokA, "k-merge-0003", map[string]any{"parent_revision_ids": []string{r1, otherRev}, "expected_head_revision_id": r2id, "document": doc("x")}); r.Status != 422 || errCode(r) != "revision_parent_invalid" {
		t.Errorf("cross-asset parent: %d %s", r.Status, r.Raw)
	}
	if r := a.do("POST", mp, tokA, "k-merge-0004", map[string]any{"parent_revision_ids": []string{r1, r1}, "expected_head_revision_id": r2id, "document": doc("x")}); r.Status != 422 {
		t.Errorf("dup parents: %d %s", r.Status, r.Raw)
	}
}

func TestSourceAuthorityOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	assetID, r1 := a.asset(tokA, "a")
	ro := a.source(tokA, assetID, "ro", map[string]any{"authority": "read_only"})
	ng := a.source(tokA, assetID, "ng", nil) // default: no write grant
	p := "/v1/assets/" + assetID + "/revisions"

	if r := a.do("POST", p, tokA, "k-ro-000001", proposal(r1, "x", true, ro)); r.Status != 422 || errCode(r) != "source_read_only" {
		t.Errorf("%d %s", r.Status, r.Raw)
	}
	if r := a.do("POST", p, tokA, "k-ng-000001", proposal(r1, "x", true, ng)); r.Status != 403 || errCode(r) != "source_write_not_granted" {
		t.Errorf("%d %s", r.Status, r.Raw)
	}
	// Explicit grant via PATCH.
	pr := a.do("PATCH", "/v1/sources/"+ng, tokA, "", map[string]any{"write_enabled": true})
	if pr.Status != 200 || m(pr.Body["source"])["write_enabled"] != true {
		t.Fatalf("%d %s", pr.Status, pr.Raw)
	}
	if r := a.do("POST", p, tokA, "k-ng-000002", proposal(r1, "x", true, ng)); r.Status != 201 {
		t.Errorf("after grant: %d %s", r.Status, r.Raw)
	}
	// Invariant: read_only cannot hold a grant.
	if r := a.do("PATCH", "/v1/sources/"+ng, tokA, "", map[string]any{"authority": "read_only"}); r.Status != 422 {
		t.Errorf("%d %s", r.Status, r.Raw)
	}
	// Listing, duplicates, bad input.
	if l := a.do("GET", "/v1/assets/"+assetID+"/sources", tokA, "", nil); l.Status != 200 || len(l.Body["items"].([]any)) != 2 {
		t.Errorf("list: %s", l.Raw)
	}
	dup := a.do("POST", "/v1/assets/"+assetID+"/sources", tokA, "", map[string]any{"kind": "git", "provider": "github", "external_account": "acme", "external_id": "ro"})
	if dup.Status != 409 || errCode(dup) != "source_already_bound" {
		t.Errorf("dup: %d %s", dup.Status, dup.Raw)
	}
	if r := a.do("POST", "/v1/assets/"+assetID+"/sources", tokA, "", map[string]any{"kind": "svn", "provider": "x", "external_account": "x", "external_id": "x"}); r.Status != 422 {
		t.Errorf("bad kind: %d", r.Status)
	}
}

func TestM2TenantIsolationOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	assetID, r1 := a.asset(tokA, "a")
	src := a.source(tokA, assetID, "x", map[string]any{"write_enabled": true})
	adv := a.do("POST", "/v1/assets/"+assetID+"/revisions", tokA, "k-adv-000001", proposal(r1, "v2", true, ""))
	r2 := m(adv.Body["revision"])["id"].(string)
	st := a.do("POST", "/v1/assets/"+assetID+"/revisions", tokA, "k-stale-0001", proposal(r1, "v2b", true, ""))
	cid := m(st.Body["conflict"])["id"].(string)

	for name, r := range map[string]resp{
		"propose":       a.do("POST", "/v1/assets/"+assetID+"/revisions", tokB, "k-x-0000001", proposal(r1, "x", true, "")),
		"propose+src":   a.do("POST", "/v1/assets/"+assetID+"/revisions", tokB, "k-x-0000002", proposal(r1, "x", true, src)),
		"merge":         a.do("POST", "/v1/assets/"+assetID+"/merges", tokB, "k-x-0000003", map[string]any{"parent_revision_ids": []string{r1, r2}, "expected_head_revision_id": r2, "document": doc("x")}),
		"list sources":  a.do("GET", "/v1/assets/"+assetID+"/sources", tokB, "", nil),
		"add source":    a.do("POST", "/v1/assets/"+assetID+"/sources", tokB, "", map[string]any{"kind": "git", "provider": "g", "external_account": "a", "external_id": "z"}),
		"patch source":  a.do("PATCH", "/v1/sources/"+src, tokB, "", map[string]any{"write_enabled": false}),
		"list conflict": a.do("GET", "/v1/assets/"+assetID+"/conflicts", tokB, "", nil),
		"resolve":       a.do("POST", "/v1/conflicts/"+cid+"/resolutions", tokB, "", map[string]any{"action": "dismissed"}),
	} {
		if r.Status != 404 {
			t.Errorf("%s as tenant B: %d %s", name, r.Status, r.Raw)
		}
	}
	// Nothing changed for tenant A.
	if m(a.do("GET", "/v1/assets/"+assetID, tokA, "", nil).Body["asset"])["head_revision_id"] != r2 {
		t.Fatal("head changed")
	}
	if m(a.do("GET", "/v1/assets/"+assetID+"/sources", tokA, "", nil).Body["items"].([]any)[0])["write_enabled"] != true {
		t.Fatal("source modified by another tenant")
	}
}

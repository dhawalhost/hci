package httptransport_test

import (
	"context"
	"math/rand"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/identity"
)

func TestPublishingOverHTTP(t *testing.T) {
	a := setup(t, 1<<20)
	ids := identity.NewGenerator(time.Now, rand.New(rand.NewSource(9)))
	worker := app.NewPublishingWorker(a.db.Runtime, ids, time.Now, app.NewAdapters(a.db.Runtime, ids, time.Now, "https://blog.test"), "http-test")

	c := a.do("POST", "/v1/assets", tokA, "pub-asset-001", createBody())
	if c.Status != 201 {
		t.Fatalf("%d %s", c.Status, c.Raw)
	}
	assetID := m(c.Body["asset"])["id"].(string)
	revID := m(c.Body["revision"])["id"].(string)

	// Destinations.
	if r := a.do("POST", "/v1/destinations", tokA, "", map[string]any{"kind": "nope", "account_id": "x"}); r.Status != 422 || errCode(r) != "destination_kind_unsupported" {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	d := a.do("POST", "/v1/destinations", tokA, "", map[string]any{"kind": "owned_blog", "account_id": "main", "config_ref": "secretref://blog"})
	if d.Status != 201 {
		t.Fatalf("%d %s", d.Status, d.Raw)
	}
	destID := m(d.Body["destination"])["id"].(string)
	if r := a.do("POST", "/v1/destinations", tokA, "", map[string]any{"kind": "owned_blog", "account_id": "main"}); r.Status != 409 || errCode(r) != "destination_exists" {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if l := a.do("GET", "/v1/destinations", tokB, "", nil); len(l.Body["items"].([]any)) != 0 {
		t.Fatalf("tenant leak: %s", l.Raw)
	}

	// Publication.
	pr := a.do("POST", "/v1/assets/"+assetID+"/publications", tokA, "", map[string]any{"destination_id": destID})
	if pr.Status != 201 || m(pr.Body["publication"])["status"] != "not_published" {
		t.Fatalf("%d %s", pr.Status, pr.Raw)
	}
	pubID := m(pr.Body["publication"])["id"].(string)
	if r := a.do("POST", "/v1/assets/"+assetID+"/publications", tokA, "", map[string]any{"destination_id": destID}); r.Status != 409 || errCode(r) != "publication_exists" {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if r := a.do("GET", "/v1/publications/"+pubID, tokB, "", nil); r.Status != 404 {
		t.Fatalf("cross-tenant %d", r.Status)
	}

	// Operations.
	body := map[string]any{"type": "create", "desired_revision_id": revID}
	if r := a.do("POST", "/v1/publications/"+pubID+"/operations", tokA, "", body); r.Status != 400 {
		t.Fatalf("missing key: %d %s", r.Status, r.Raw)
	}
	op := a.do("POST", "/v1/publications/"+pubID+"/operations", tokA, "op-key-00001", body)
	if op.Status != 202 || m(op.Body["operation"])["status"] != "queued" || op.Header.Get("Location") == "" {
		t.Fatalf("%d %s", op.Status, op.Raw)
	}
	opID := m(op.Body["operation"])["id"].(string)
	rp := a.do("POST", "/v1/publications/"+pubID+"/operations", tokA, "op-key-00001", body)
	if rp.Status != 202 || rp.Header.Get("Idempotent-Replayed") != "true" || m(rp.Body["operation"])["id"] != opID {
		t.Fatalf("replay: %d %s", rp.Status, rp.Raw)
	}
	if r := a.do("POST", "/v1/publications/"+pubID+"/operations", tokA, "op-key-00002", body); r.Status != 409 || errCode(r) != "operation_in_progress" ||
		m(m(r.Body["error"])["details"])["operation_id"] != opID {
		t.Fatalf("in progress: %d %s", r.Status, r.Raw)
	}
	if r := a.do("POST", "/v1/publications/"+pubID+"/operations", tokA, "op-key-00001", map[string]any{"type": "delete"}); r.Status != 422 && r.Status != 409 {
		t.Fatalf("key reuse: %d %s", r.Status, r.Raw)
	}
	if r := a.do("GET", "/v1/operations/"+opID, tokB, "", nil); r.Status != 404 {
		t.Fatalf("cross-tenant op %d", r.Status)
	}

	if did, err := worker.RunOnce(context.Background()); err != nil || !did {
		t.Fatalf("worker: %v %v", did, err)
	}
	g := a.do("GET", "/v1/operations/"+opID, tokA, "", nil)
	if m(g.Body["operation"])["status"] != "succeeded" {
		t.Fatalf("%s", g.Raw)
	}
	pg := a.do("GET", "/v1/publications/"+pubID, tokA, "", nil)
	p := m(pg.Body["publication"])
	if p["status"] != "published" || p["delivered_revision_id"] != revID || p["remote_url"] != "https://blog.test/posts/understanding-go-concurrency" {
		t.Fatalf("%s", pg.Raw)
	}
	l := a.do("GET", "/v1/assets/"+assetID+"/publications", tokA, "", nil)
	if len(l.Body["items"].([]any)) != 1 {
		t.Fatalf("%s", l.Raw)
	}
	// Unsupported operation for state.
	if r := a.do("POST", "/v1/publications/"+pubID+"/operations", tokA, "op-key-00003", body); r.Status != 409 || errCode(r) != "publication_state_invalid" {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
}

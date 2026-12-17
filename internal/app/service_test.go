package app_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/audit"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
	"github.com/dhawalhost/hci/internal/uow"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const (
	wsA = "01J00000000000000000000A01"
	wsB = "01J00000000000000000000B01"
)

var ctx = context.Background()

type env struct {
	db  *pgtest.DB
	svc *content.Service
	clk *fakeClock
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func setup(t *testing.T) env {
	t.Helper()
	db := pgtest.New(t)
	db.Workspace(t, wsA, "A")
	db.Workspace(t, wsB, "B")
	clk := &fakeClock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	ids := identity.NewGenerator(clk.Now, rand.New(rand.NewSource(99)))
	return env{db, app.NewContentService(db.Runtime, ids, clk.Now), clk}
}

func cmd(ws, key string) content.CreateAssetCommand {
	return content.CreateAssetCommand{
		WorkspaceID: identity.MustParse(ws), Actor: content.Actor{Type: "user", ID: "alice"},
		RequestID: "req_1", IdempotencyKey: key, ContentType: "article", Title: "Understanding Go Concurrency",
		Slug: "understanding-go-concurrency",
		Original: &content.OriginalRepresentation{Format: content.FormatMarkdown,
			RawBytes: []byte("---\nlang: go\n---\n# Understanding Go Concurrency\n"), Frontmatter: []byte(`{"lang":"go"}`)},
		Document: content.CanonicalDocument{SchemaVersion: 1,
			Metadata:   content.DocumentMetadata{Title: "Understanding Go Concurrency", Locale: "en-IN", Tags: []string{"golang"}},
			Blocks:     []content.Block{{ID: "b1", Type: "heading", Text: "Understanding Go Concurrency"}},
			Extensions: []content.OpaqueExtension{{Namespace: "ghost.card", Payload: []byte(`{"kind":"bookmark"}`)}}},
		Message: "Initial import",
	}
}

func count(t *testing.T, e env, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.Owner.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCreateAssetBuildsAssetRevisionAuditAndIdempotencyAtomically(t *testing.T) {
	e := setup(t)
	res, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001"))
	if err != nil {
		t.Fatal(err)
	}
	a, r := res.Asset, res.Revision
	if res.Outcome != content.OutcomeHeadAdvanced || a.Version != 1 || a.Status != content.StatusDraft {
		t.Fatalf("asset: %+v", a)
	}
	if a.HeadRevisionID == nil || *a.HeadRevisionID != r.ID || r.AssetID != a.ID || r.Sequence != 1 || len(r.Parents) != 0 {
		t.Fatalf("head/revision wiring wrong: %+v / %+v", a, r)
	}
	if r.CanonicalizationVer != 1 || r.SchemaVersion != 1 || r.SourceHash == nil {
		t.Fatalf("revision: %+v", r)
	}
	// Persisted state matches, and hashes recompute from stored data.
	got, err := e.svc.GetRevision(ctx, a.WorkspaceID, a.ID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := content.ContentHash(got.Document, got.CanonicalizationVer); h != got.ContentHash || h != r.ContentHash {
		t.Fatal("content hash is not stable across persistence")
	}
	if content.SourceHash(got.Original.RawBytes) != *got.SourceHash {
		t.Fatal("source hash mismatch")
	}
	if string(got.Original.RawBytes) != string(cmd(wsA, "x").Original.RawBytes) {
		t.Fatal("original bytes not preserved")
	}
	if len(got.Document.Extensions) != 1 || got.Document.Extensions[0].Namespace != "ghost.card" {
		t.Fatal("opaque extension lost")
	}
	if got.CreatedBy.ID != "alice" || !got.CreatedAt.Equal(e.clk.Now()) {
		t.Fatalf("provenance: %+v", got.CreatedBy)
	}
	// Audit trail: one asset.created + one revision.created, with no content body.
	if n := count(t, e, `SELECT count(*) FROM audit_events WHERE workspace_id=$1`, wsA); n != 2 {
		t.Fatalf("audit events = %d", n)
	}
	if n := count(t, e, `SELECT count(*) FROM audit_events WHERE metadata::text LIKE '%Understanding%'`); n != 0 {
		t.Fatal("audit metadata must not contain content")
	}
	if n := count(t, e, `SELECT count(*) FROM idempotency_records WHERE response_status=201 AND resource_id=$1`, a.ID.String()); n != 1 {
		t.Fatalf("idempotency record missing: %d", n)
	}
}

func TestStableULIDIdentityAcrossReads(t *testing.T) {
	e := setup(t)
	res, _ := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001"))
	for i := 0; i < 3; i++ {
		a, err := e.svc.GetAsset(ctx, res.Asset.WorkspaceID, res.Asset.ID)
		if err != nil || a.ID != res.Asset.ID {
			t.Fatalf("identity unstable: %v", err)
		}
	}
	if len(res.Asset.ID.String()) != 26 {
		t.Fatal("bad ULID text")
	}
	if !res.Asset.ID.Time().Equal(e.clk.Now().Truncate(time.Millisecond)) {
		t.Fatalf("ULID timestamp should come from injected clock: %v", res.Asset.ID.Time())
	}
}

func TestIdempotentReplayReturnsOriginalResponseWithoutDuplicates(t *testing.T) {
	e := setup(t)
	first, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001"))
	if err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(time.Hour)
	second, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001"))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Replayed || first.Replayed {
		t.Fatal("replay flag wrong")
	}
	if second.Asset.ID != first.Asset.ID || second.Revision.ID != first.Revision.ID ||
		second.Revision.ContentHash != first.Revision.ContentHash || !second.Asset.CreatedAt.Equal(first.Asset.CreatedAt) {
		t.Fatalf("replay differs:\n%+v\n%+v", first, second)
	}
	if string(second.Revision.Original.RawBytes) != string(first.Revision.Original.RawBytes) {
		t.Fatal("replayed raw bytes differ")
	}
	if n := count(t, e, `SELECT count(*) FROM content_assets`); n != 1 {
		t.Fatalf("assets = %d", n)
	}
	if n := count(t, e, `SELECT count(*) FROM audit_events`); n != 2 {
		t.Fatalf("replay must not add audit events: %d", n)
	}
}

func TestIdempotencyKeyReusedWithDifferentRequest(t *testing.T) {
	e := setup(t)
	if _, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001")); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*content.CreateAssetCommand){
		"title":    func(c *content.CreateAssetCommand) { c.Title = "Other" },
		"document": func(c *content.CreateAssetCommand) { c.Document.Blocks[0].Text = "changed" },
		"raw":      func(c *content.CreateAssetCommand) { c.Original.RawBytes = []byte("different") },
		"message":  func(c *content.CreateAssetCommand) { c.Message = "m2" },
	} {
		c := cmd(wsA, "key-0001")
		mut(&c)
		if _, err := e.svc.CreateAsset(ctx, c); !errors.Is(err, idempotency.ErrKeyReused) {
			t.Errorf("%s: want ErrKeyReused, got %v", name, err)
		}
	}
	if n := count(t, e, `SELECT count(*) FROM content_assets`); n != 1 {
		t.Fatalf("assets = %d", n)
	}
}

func TestIdempotencyFingerprintIgnoresJSONFormatting(t *testing.T) {
	e := setup(t)
	c1 := cmd(wsA, "key-0001")
	c2 := cmd(wsA, "key-0001")
	c2.Original.Frontmatter = []byte(` { "lang" : "go" } `)
	c2.Document.Extensions[0].Payload = []byte(`{ "kind": "bookmark" }`)
	if _, err := e.svc.CreateAsset(ctx, c1); err != nil {
		t.Fatal(err)
	}
	if r, err := e.svc.CreateAsset(ctx, c2); err != nil || !r.Replayed {
		t.Fatalf("whitespace-only JSON differences must replay: %v %+v", err, r.Replayed)
	}
}

func TestIdempotencyScopedToWorkspaceAndActor(t *testing.T) {
	e := setup(t)
	a, err := e.svc.CreateAsset(ctx, cmd(wsA, "shared-key"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.CreateAsset(ctx, cmd(wsB, "shared-key"))
	if err != nil || b.Replayed || b.Asset.ID == a.Asset.ID {
		t.Fatalf("same key in another workspace must be independent: %v", err)
	}
	c := cmd(wsA, "shared-key")
	c.Actor.ID = "bob"
	c.Slug = "another"
	if r, err := e.svc.CreateAsset(ctx, c); err != nil || r.Replayed {
		t.Fatalf("same key for another actor must be independent: %v", err)
	}
}

func TestExpiredIdempotencyKeyCanBeReused(t *testing.T) {
	e := setup(t)
	if _, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001")); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(idempotency.DefaultTTL + time.Minute)
	c := cmd(wsA, "key-0001")
	c.Slug, c.Title = "second", "Second"
	r, err := e.svc.CreateAsset(ctx, c)
	if err != nil || r.Replayed {
		t.Fatalf("expired key should start fresh: %v", err)
	}
}

func TestConcurrentSameKeyCreatesOneLogicalAsset(t *testing.T) {
	e := setup(t)
	const n = 12
	var wg sync.WaitGroup
	results := make([]content.CreateAssetResult, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = e.svc.CreateAsset(ctx, cmd(wsA, "race-key-1"))
		}(i)
	}
	close(start)
	wg.Wait()
	var replays int
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		if results[i].Asset.ID != results[0].Asset.ID {
			t.Fatalf("different assets returned for one key")
		}
		if results[i].Replayed {
			replays++
		}
	}
	if replays != n-1 {
		t.Fatalf("exactly one request should execute; replays=%d", replays)
	}
	if c := count(t, e, `SELECT count(*) FROM content_assets`); c != 1 {
		t.Fatalf("assets = %d", c)
	}
	if c := count(t, e, `SELECT count(*) FROM content_revisions`); c != 1 {
		t.Fatalf("revisions = %d", c)
	}
}

func TestConcurrentDistinctKeysSameSlugOneWins(t *testing.T) {
	e := setup(t)
	const n = 8
	var wg sync.WaitGroup
	var ok, conflict int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := e.svc.CreateAsset(ctx, cmd(wsA, fmt.Sprintf("distinct-%d", i)))
			switch {
			case err == nil:
				atomic.AddInt32(&ok, 1)
			case errors.Is(err, content.ErrSlugConflict):
				atomic.AddInt32(&conflict, 1)
			default:
				t.Errorf("unexpected: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok != 1 || conflict != n-1 {
		t.Fatalf("ok=%d conflict=%d", ok, conflict)
	}
	// Losers left nothing behind (no orphan revisions/audit/idempotency rows).
	if c := count(t, e, `SELECT count(*) FROM content_revisions`); c != 1 {
		t.Fatalf("revisions = %d", c)
	}
	if c := count(t, e, `SELECT count(*) FROM idempotency_records`); c != 1 {
		t.Fatalf("idempotency records = %d", c)
	}
}

type failingAudit struct{ failOn string }

func (f failingAudit) Record(ctx context.Context, tx uow.Tx, ev audit.Event) error {
	if ev.Action == f.failOn {
		return errors.New("injected audit failure")
	}
	return nil
}

func TestFailureAtAnyStepRollsBackEverything(t *testing.T) {
	for _, failOn := range []string{"asset.created", "revision.created"} {
		t.Run(failOn, func(t *testing.T) {
			e := setup(t)
			e.svc.Audit = failingAudit{failOn} // fail after asset+revision rows are written
			if _, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001")); err == nil {
				t.Fatal("expected failure")
			}
			for _, tbl := range []string{"content_assets", "content_revisions", "content_revision_parents", "audit_events", "idempotency_records"} {
				if n := count(t, e, `SELECT count(*) FROM `+tbl); n != 0 {
					t.Errorf("%s has %d rows after rollback", tbl, n)
				}
			}
			// The same key can be retried successfully afterwards.
			e.svc.Audit = app.NewContentService(e.db.Runtime, nil, nil).Audit
			if _, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001")); err != nil {
				t.Fatalf("retry after rollback: %v", err)
			}
		})
	}
}

func TestSlugConflictIsTypedAndLeavesNoPartialState(t *testing.T) {
	e := setup(t)
	if _, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001")); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0002"))
	if !errors.Is(err, content.ErrSlugConflict) {
		t.Fatalf("want ErrSlugConflict, got %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM content_assets`); n != 1 {
		t.Fatalf("assets = %d", n)
	}
	if n := count(t, e, `SELECT count(*) FROM idempotency_records WHERE idempotency_key='key-0002'`); n != 0 {
		t.Fatal("failed request must not consume its idempotency key")
	}
	// Same slug in another workspace is fine.
	if _, err := e.svc.CreateAsset(ctx, cmd(wsB, "key-0001")); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceIsolation(t *testing.T) {
	e := setup(t)
	res, err := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001"))
	if err != nil {
		t.Fatal(err)
	}
	b := identity.MustParse(wsB)
	if _, err := e.svc.GetAsset(ctx, b, res.Asset.ID); !errors.Is(err, content.ErrAssetNotFound) {
		t.Errorf("GetAsset cross-tenant: %v", err)
	}
	if _, err := e.svc.GetRevision(ctx, b, res.Asset.ID, res.Revision.ID); !errors.Is(err, content.ErrRevisionNotFound) {
		t.Errorf("GetRevision cross-tenant: %v", err)
	}
	if _, err := e.svc.ListRevisions(ctx, b, res.Asset.ID, "", 10); !errors.Is(err, content.ErrAssetNotFound) {
		t.Errorf("ListRevisions cross-tenant: %v", err)
	}
	// A workspace-B asset ID with workspace-A credentials and vice versa.
	rb, _ := e.svc.CreateAsset(ctx, cmd(wsB, "key-0002"))
	if _, err := e.svc.GetRevision(ctx, res.Asset.WorkspaceID, res.Asset.ID, rb.Revision.ID); !errors.Is(err, content.ErrRevisionNotFound) {
		t.Errorf("revision from another asset/tenant must not resolve: %v", err)
	}
}

func TestValidationRejectsBeforeAnyWrite(t *testing.T) {
	e := setup(t)
	cases := map[string]func(*content.CreateAssetCommand){
		"no key":      func(c *content.CreateAssetCommand) { c.IdempotencyKey = "" },
		"empty title": func(c *content.CreateAssetCommand) { c.Title = "   " },
		"bad type":    func(c *content.CreateAssetCommand) { c.ContentType = "Bad Type" },
		"bad slug":    func(c *content.CreateAssetCommand) { c.Slug = "Not A Slug" },
		"bad format":  func(c *content.CreateAssetCommand) { c.Original.Format = "docx" },
		"dup block ids": func(c *content.CreateAssetCommand) {
			c.Document.Blocks = append(c.Document.Blocks, c.Document.Blocks[0])
		},
		"schema":      func(c *content.CreateAssetCommand) { c.Document.SchemaVersion = 7 },
		"frontmatter": func(c *content.CreateAssetCommand) { c.Original.Frontmatter = []byte(`[1]`) },
	}
	for name, mut := range cases {
		c := cmd(wsA, "key-0001")
		mut(&c)
		if _, err := e.svc.CreateAsset(ctx, c); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if n := count(t, e, `SELECT count(*) FROM idempotency_records`); n != 0 {
		t.Fatal("validation failures must not write")
	}
	// Server-context guard: workspace/actor can't be omitted.
	c := cmd(wsA, "key-0001")
	c.Actor = content.Actor{}
	if _, err := e.svc.CreateAsset(ctx, c); err == nil {
		t.Fatal("missing actor must fail")
	}
}

func TestNoInitialSourceDefaultsToNative(t *testing.T) {
	e := setup(t)
	c := cmd(wsA, "key-0001")
	c.Original = nil
	res, err := e.svc.CreateAsset(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Revision.Original.Format != content.FormatNative || res.Revision.SourceHash != nil {
		t.Fatalf("%+v", res.Revision.Original)
	}
}

func TestListRevisionsPaginationIsStable(t *testing.T) {
	e := setup(t)
	res, _ := e.svc.CreateAsset(ctx, cmd(wsA, "key-0001"))
	// M1 has no revision-proposal API; append a chain directly as owner to test paging.
	prev := res.Revision.ID.String()
	for s := 2; s <= 7; s++ {
		id := identity.NewSystemGenerator().New().String()
		tx, err := e.db.Owner.Begin(ctx) // edge and revision must be created in one transaction
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO content_revisions
			(id, workspace_id, asset_id, sequence, schema_version, canonicalization_version, document, original_format, content_hash, created_by_type, created_by_id)
			VALUES ($1,$2,$3,$4,1,1,'{"schema_version":1,"metadata":{},"blocks":[]}','native',repeat('d',64),'user','u')`,
			id, wsA, res.Asset.ID.String(), s); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO content_revision_parents VALUES ($1,$2,$3,$4)`, wsA, res.Asset.ID.String(), id, prev); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		prev = id
	}
	var seqs []int64
	cursor := ""
	pages := 0
	for {
		p, err := e.svc.ListRevisions(ctx, res.Asset.WorkspaceID, res.Asset.ID, cursor, 3)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, it := range p.Items {
			seqs = append(seqs, it.Sequence)
			if it.Sequence == 1 && len(it.Parents) != 0 || it.Sequence > 1 && len(it.Parents) != 1 {
				t.Fatalf("parents wrong at %d: %v", it.Sequence, it.Parents)
			}
		}
		if p.NextCursor == "" {
			break
		}
		cursor = p.NextCursor
	}
	if pages != 3 || fmt.Sprint(seqs) != "[1 2 3 4 5 6 7]" {
		t.Fatalf("pages=%d seqs=%v", pages, seqs)
	}
	if _, err := e.svc.ListRevisions(ctx, res.Asset.WorkspaceID, res.Asset.ID, "garbage!", 3); !errors.Is(err, content.ErrInvalidCursor) {
		t.Fatalf("bad cursor: %v", err)
	}
}

package app_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
)

var t0 = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

const (
	prov = "github"
	acct = "acme/blog"
)

func md(body string) []byte {
	return []byte("---\ntitle: Post\ntags: [go]\n---\n# Post\n\n" + body + "\n")
}

type impOpts struct {
	extID, loc, token string
	at                time.Time
	body              []byte
	write             bool
	replaces          *identity.ID
	forceNew          bool
	key               string
	ws                string
}

func (e env) imp(o impOpts) (content.IngestResult, error) {
	if o.ws == "" {
		o.ws = wsA
	}
	if o.key == "" {
		o.key = "imp-" + o.extID + "-" + o.token
	}
	if o.at.IsZero() {
		o.at = t0
	}
	return e.svc.ImportSnapshot(ctx, content.ImportCommand{
		WorkspaceID: identity.MustParse(o.ws), Actor: content.Actor{Type: "user", ID: "alice"}, RequestID: "r",
		IdempotencyKey: o.key, Provider: prov, ExternalAccount: acct, ExternalID: o.extID, Location: o.loc,
		ObservedToken: o.token, ObservedAt: o.at, Content: o.body, WriteEnabled: o.write,
		ReplacesSourceID: o.replaces, ForceNew: o.forceNew,
	})
}

func (e env) ingest(ws string, src identity.ID, token string, at time.Time, loc string, body []byte, key string) (content.IngestResult, error) {
	if key == "" {
		key = "ing-" + token
	}
	return e.svc.IngestSnapshot(ctx, content.IngestCommand{
		WorkspaceID: identity.MustParse(ws), Actor: content.Actor{Type: "user", ID: "alice"}, RequestID: "r",
		IdempotencyKey: key, SourceID: src, ObservedToken: token, ObservedAt: at, Location: loc, Content: body,
	})
}

func (e env) revCount(t *testing.T, asset identity.ID) int {
	return count(t, e, `SELECT count(*) FROM content_revisions WHERE asset_id=$1`, asset.String())
}

// Acceptance A: git move.
func TestAcceptanceA_RenamePreservesAssetIdentity(t *testing.T) {
	e := setup(t)
	first, err := e.imp(impOpts{extID: "f1", loc: "posts/a.md", token: "c1", body: md("hello"), write: true})
	if err != nil || first.Outcome != content.ObsImported || first.Revision.Sequence != 1 || first.Asset.Title != "Post" {
		t.Fatalf("%v %+v", err, first.Outcome)
	}
	if first.Source.LastSyncedRevisionID == nil || *first.Source.LastSyncedRevisionID != first.Revision.ID {
		t.Fatal("source must start synced to the imported revision")
	}
	if first.Revision.Original.Format != content.FormatMarkdown || !bytes.Equal(first.Revision.Original.RawBytes, md("hello")) {
		t.Fatal("raw markdown must be preserved verbatim")
	}
	// File moves; same bytes. Re-ingest on the same source with the new path.
	moved, err := e.ingest(wsA, first.Source.ID, "c2", t0.Add(time.Minute), "archive/2026/a.md", md("hello"), "")
	if err != nil {
		t.Fatal(err)
	}
	if moved.Outcome != content.ObsUnchanged || moved.Revision != nil || moved.RenamedFrom == nil || *moved.RenamedFrom != "posts/a.md" {
		t.Fatalf("%+v", moved)
	}
	if moved.Source.ID != first.Source.ID || moved.Source.AssetID != first.Asset.ID || moved.Source.Location != "archive/2026/a.md" {
		t.Fatalf("identity lost: %+v", moved.Source)
	}
	if n := count(t, e, `SELECT count(*) FROM content_assets`); n != 1 {
		t.Fatalf("assets = %d", n)
	}
	if e.revCount(t, first.Asset.ID) != 1 {
		t.Fatal("rename must not create a revision")
	}
	if n := count(t, e, `SELECT count(*) FROM audit_events WHERE action='source.location_changed' AND metadata->>'from'='posts/a.md' AND metadata->>'to'='archive/2026/a.md'`); n != 1 {
		t.Fatalf("rename not audited: %d", n)
	}
	// Rename + edit in one commit: still one asset, one new revision on head.
	edited, err := e.ingest(wsA, first.Source.ID, "c3", t0.Add(2*time.Minute), "archive/2026/b.md", md("hello again"), "")
	if err != nil || edited.Outcome != content.ObsRevisionCreated || edited.RevisionOutcome != content.OutcomeHeadAdvanced ||
		edited.Revision.Sequence != 2 || edited.Revision.Parents[0] != first.Revision.ID {
		t.Fatalf("%v %+v", err, edited)
	}
	if *edited.Asset.HeadRevisionID != edited.Revision.ID || edited.Source.Location != "archive/2026/b.md" {
		t.Fatalf("%+v", edited)
	}
	// Importing the same external id again is ingestion, not a duplicate.
	again, err := e.imp(impOpts{extID: "f1", loc: "archive/2026/b.md", token: "c3", at: t0.Add(2 * time.Minute), body: md("hello again"), write: true, key: "other-key-1"})
	if err != nil || again.Source.ID != first.Source.ID || !again.Replayed || again.Revision == nil || again.Revision.ID != edited.Revision.ID {
		t.Fatalf("%v %+v", err, again)
	}
	if n := count(t, e, `SELECT count(*) FROM content_assets`); n != 1 {
		t.Fatalf("assets = %d", n)
	}
}

func TestRenameIdentityIsNeverGuessed(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "posts/a.md", token: "c1", body: md("same"), write: true})
	// Unknown file id + identical content at another path: ambiguous, nothing written.
	_, err := e.imp(impOpts{extID: "f2", loc: "posts/moved.md", token: "c2", body: md("same"), write: true})
	var amb *content.IdentityAmbiguousError
	if !errors.As(err, &amb) || len(amb.Candidates) != 1 || amb.Candidates[0].SourceID != a.Source.ID || amb.Candidates[0].Location != "posts/a.md" {
		t.Fatalf("want ambiguity, got %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM content_assets`); n != 1 {
		t.Fatal("ambiguous import created an asset")
	}
	// Explicitly the same file -> ingested onto the existing source/asset.
	r, err := e.imp(impOpts{extID: "f2", loc: "posts/moved.md", token: "c2", at: t0.Add(time.Minute), body: md("same"), replaces: &a.Source.ID})
	if err != nil || r.Source.ID != a.Source.ID || r.Source.Location != "posts/moved.md" || r.RenamedFrom == nil || r.Outcome != content.ObsUnchanged {
		t.Fatalf("%v %+v", err, r)
	}
	// Explicitly a new file despite identical content (e.g. a copy).
	c, err := e.imp(impOpts{extID: "f3", loc: "posts/copy.md", token: "c3", body: md("same"), forceNew: true})
	if err != nil || c.Asset.ID == a.Asset.ID || c.Outcome != content.ObsImported {
		t.Fatalf("%v %+v", err, c)
	}
	// Contradictory flags and foreign-tenant replacement.
	var ve *content.ValidationError
	if _, err := e.imp(impOpts{extID: "f4", loc: "x.md", token: "c4", body: md("z"), replaces: &a.Source.ID, forceNew: true}); !errors.As(err, &ve) {
		t.Errorf("replaces+force_new: %v", err)
	}
	if _, err := e.imp(impOpts{ws: wsB, extID: "f9", loc: "x.md", token: "c9", body: md("z"), replaces: &a.Source.ID}); !errors.Is(err, content.ErrSourceNotFound) {
		t.Errorf("cross-tenant replace: %v", err)
	}
	// Location already tracked by another source.
	if _, err := e.imp(impOpts{extID: "f5", loc: "posts/copy.md", token: "c5", body: md("other")}); !errors.Is(err, content.ErrLocationInUse) {
		t.Errorf("location in use: %v", err)
	}
	if _, err := e.ingest(wsA, c.Source.ID, "c6", t0.Add(time.Hour), "posts/moved.md", md("same"), ""); !errors.Is(err, content.ErrLocationInUse) {
		t.Errorf("rename onto tracked path: %v", err)
	}
}

func TestSameContentInAnotherTenantIsNotACandidate(t *testing.T) {
	e := setup(t)
	if _, err := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("same")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.imp(impOpts{ws: wsB, extID: "f1", loc: "a.md", token: "c1", body: md("same")}); err != nil {
		t.Fatalf("tenant B must not see tenant A's sources: %v", err)
	}
}

func TestRepeatIngestionNeverDuplicates(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("v1"), write: true})
	asset := a.Asset.ID
	r1, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(time.Minute), "a.md", md("v2"), "key-aaaa-1")
	if err != nil || r1.Outcome != content.ObsRevisionCreated {
		t.Fatalf("%v", err)
	}
	// Same request, same key -> replay.
	rp, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(time.Minute), "a.md", md("v2"), "key-aaaa-1")
	if err != nil || !rp.Replayed || rp.Revision.ID != r1.Revision.ID {
		t.Fatalf("%v %+v", err, rp.Replayed)
	}
	// Same commit, different key (a client retry that lost its key) -> natural dedupe.
	rn, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(time.Minute), "a.md", md("v2"), "key-bbbb-2")
	if err != nil || !rn.Replayed || rn.Revision == nil || rn.Revision.ID != r1.Revision.ID || rn.Outcome != content.ObsRevisionCreated {
		t.Fatalf("%v %+v", err, rn)
	}
	// New commit, identical content -> observed, no revision.
	un, err := e.ingest(wsA, a.Source.ID, "c3", t0.Add(2*time.Minute), "a.md", md("v2"), "")
	if err != nil || un.Outcome != content.ObsUnchanged || un.Revision != nil {
		t.Fatalf("%v %+v", err, un)
	}
	if e.revCount(t, asset) != 2 {
		t.Fatalf("revisions = %d", e.revCount(t, asset))
	}
	// Token reuse with different bytes is refused.
	if _, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(time.Minute), "a.md", md("different"), "key-cccc-3"); !errors.Is(err, content.ErrObservationTokenReuse) {
		t.Errorf("token reuse: %v", err)
	}
	// Same idempotency key, different payload.
	if _, err := e.ingest(wsA, a.Source.ID, "c9", t0.Add(time.Hour), "a.md", md("v9"), "key-aaaa-1"); !errors.Is(err, idempotency.ErrKeyReused) {
		t.Errorf("key reuse: %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM source_observations WHERE source_id=$1`, a.Source.ID.String()); n != 3 {
		t.Errorf("observations = %d (import, c2, c3)", n)
	}
}

func TestIngestionRespectsSharedAuthority(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("v1"), write: true})
	// The platform edits the asset directly while the file is unchanged.
	plat, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "platform edit", "plat-edit-001")
	if err != nil || plat.Outcome != content.OutcomeHeadAdvanced {
		t.Fatal(err)
	}
	// Git edit built on the version it last synced -> sibling + conflict, head untouched.
	g, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(time.Minute), "a.md", md("git edit"), "")
	if err != nil || g.Outcome != content.ObsRevisionCreated || g.RevisionOutcome != content.OutcomeBranchCreated || g.Conflict == nil {
		t.Fatalf("%v %+v", err, g)
	}
	if g.Revision.Parents[0] != a.Revision.ID || *g.Conflict.CompetingRevisionID != plat.Revision.ID || *g.Conflict.SourceID != a.Source.ID {
		t.Fatalf("%+v %+v", g.Revision, g.Conflict)
	}
	if *e.head(t, wsA, a.Asset.ID).HeadRevisionID != plat.Revision.ID {
		t.Fatal("ingestion must not move the head onto a diverged branch")
	}
	// Git's next commit builds on its own previous revision (the sibling), not the head.
	g2, err := e.ingest(wsA, a.Source.ID, "c3", t0.Add(2*time.Minute), "a.md", md("git edit 2"), "")
	if err != nil || g2.Revision.Parents[0] != g.Revision.ID || g2.RevisionOutcome != content.OutcomeBranchCreated {
		t.Fatalf("%v %+v", err, g2.Revision)
	}
	// Merge brings both lines together; ancestry is queryable.
	m, err := e.merge(wsA, a.Asset.ID, []identity.ID{plat.Revision.ID, g2.Revision.ID}, plat.Revision.ID, "merged", "merge-key-001")
	if err != nil || m.Outcome != content.OutcomeMerged {
		t.Fatalf("%v", err)
	}
	// Source without a write grant, and a read-only source, are observed only.
	b, _ := e.imp(impOpts{extID: "f2", loc: "b.md", token: "d1", body: md("b1"), write: false})
	o, err := e.ingest(wsA, b.Source.ID, "d2", t0.Add(time.Minute), "b.md", md("b2"), "")
	if err != nil || o.Outcome != content.ObsObservedOnly || o.Revision != nil || e.revCount(t, b.Asset.ID) != 1 {
		t.Fatalf("%v %+v", err, o.Outcome)
	}
	// The hash cursor did not advance, so granting write later still imports the change.
	yes := true
	if _, err := e.svc.UpdateSource(ctx, content.UpdateSourceCommand{WorkspaceID: identity.MustParse(wsA), SourceID: b.Source.ID,
		Actor: content.Actor{Type: "user", ID: "admin"}, RequestID: "r", WriteEnabled: &yes}); err != nil {
		t.Fatal(err)
	}
	o2, err := e.ingest(wsA, b.Source.ID, "d3", t0.Add(2*time.Minute), "b.md", md("b2"), "")
	if err != nil || o2.Outcome != content.ObsRevisionCreated {
		t.Fatalf("%v %+v", err, o2.Outcome)
	}
	ro, err := e.svc.ImportSnapshot(ctx, content.ImportCommand{WorkspaceID: identity.MustParse(wsA), Actor: content.Actor{Type: "user", ID: "a"},
		IdempotencyKey: "imp-ro-0001", Provider: prov, ExternalAccount: acct, ExternalID: "f3", Location: "c.md", ObservedToken: "e1",
		ObservedAt: t0, Content: md("c1"), Authority: content.AuthorityReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.ingest(wsA, ro.Source.ID, "e2", t0.Add(time.Minute), "c.md", md("c2"), "")
	if err != nil || r.Outcome != content.ObsObservedOnly {
		t.Fatalf("read-only source: %v %+v", err, r.Outcome)
	}
}

func TestStaleObservationCannotOverwriteNewer(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", at: t0, body: md("v1"), write: true})
	n, err := e.ingest(wsA, a.Source.ID, "c3", t0.Add(10*time.Minute), "a.md", md("v3"), "")
	if err != nil || n.Outcome != content.ObsRevisionCreated {
		t.Fatal(err)
	}
	old, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(5*time.Minute), "z-renamed.md", md("v2"), "")
	if err != nil || old.Outcome != content.ObsStale || old.Revision != nil {
		t.Fatalf("%v %+v", err, old.Outcome)
	}
	src, _ := e.svc.GetSource(ctx, identity.MustParse(wsA), a.Source.ID)
	if *src.LastObservedToken != "c3" || src.Location != "a.md" || *src.LastObservedHash != n.Observation.SourceHash {
		t.Fatalf("stale observation changed the cursor/location: %+v", src)
	}
	if e.revCount(t, a.Asset.ID) != 2 {
		t.Fatal("stale observation created a revision")
	}
	// It is recorded for audit, and replays as stale.
	if n := count(t, e, `SELECT count(*) FROM source_observations WHERE outcome='stale'`); n != 1 {
		t.Fatalf("stale obs = %d", n)
	}
	if again, _ := e.ingest(wsA, a.Source.ID, "c2", t0.Add(5*time.Minute), "z-renamed.md", md("v2"), "other-key-77"); again.Outcome != content.ObsStale || !again.Replayed {
		t.Fatalf("%+v", again)
	}
}

func TestConcurrentObservationRaceKeepsNewestCursor(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c0", at: t0, body: md("v0"), write: true})
	const n = 8
	var wg sync.WaitGroup
	res := make([]content.IngestResult, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res[i], errs[i] = e.ingest(wsA, a.Source.ID, fmt.Sprintf("c%d", i+1), t0.Add(time.Duration(i+1)*time.Minute), "a.md", md(fmt.Sprintf("v%d", i+1)), "")
		}(i)
	}
	close(start)
	wg.Wait()
	applied := 0
	for i := range res {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		switch res[i].Outcome {
		case content.ObsRevisionCreated:
			applied++
		case content.ObsStale:
		default:
			t.Fatalf("unexpected outcome %s", res[i].Outcome)
		}
	}
	src, _ := e.svc.GetSource(ctx, identity.MustParse(wsA), a.Source.ID)
	if *src.LastObservedToken != fmt.Sprintf("c%d", n) || applied < 1 {
		t.Fatalf("cursor must end on the newest observation: %v applied=%d", *src.LastObservedToken, applied)
	}
	if got := e.revCount(t, a.Asset.ID); got != 1+applied {
		t.Fatalf("revisions %d, applied %d", got, applied)
	}
	if got := count(t, e, `SELECT count(*) FROM source_observations WHERE source_id=$1`, a.Source.ID.String()); got != 1+n {
		t.Fatalf("every observation must be recorded: %d", got)
	}
	// Every applied revision chains from the previous synced one: a linear history, no overwrite.
	if got := count(t, e, `SELECT count(*) FROM content_conflicts`); got != 0 {
		t.Fatalf("source-only changes must not conflict: %d", got)
	}
}

func TestConcurrentSameCommitCreatesOneRevision(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c0", body: md("v0"), write: true})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := e.ingest(wsA, a.Source.ID, "c1", t0.Add(time.Minute), "a.md", md("v1"), fmt.Sprintf("same-commit-key-%d", i)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if e.revCount(t, a.Asset.ID) != 2 || count(t, e, `SELECT count(*) FROM source_observations WHERE observed_token='c1'`) != 1 {
		t.Fatal("same commit must be observed and applied once")
	}
}

func TestConcurrentFirstImportsCreateOneAsset(t *testing.T) {
	e := setup(t)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := e.imp(impOpts{extID: "same", loc: "a.md", token: "c1", body: md("x"), key: fmt.Sprintf("first-import-%d", i)})
			if err != nil && !errors.Is(err, content.ErrSourceAlreadyBound) {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if n := count(t, e, `SELECT count(*) FROM content_assets`); n != 1 {
		t.Fatalf("assets = %d", n)
	}
}

// Spec §3.5: unparseable remote snapshots are preserved, not merged.
func TestUnparseableSnapshotIsPreservedAndNotMerged(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("good"), write: true})
	bad := []byte("---\ntitle: [broken\n---\nbody that must be kept\n")
	r, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(time.Minute), "a.md", bad, "")
	if err != nil || r.Outcome != content.ObsUnparseable || r.Revision != nil {
		t.Fatalf("%v %+v", err, r.Outcome)
	}
	var payload []byte
	var status string
	if err := e.db.Owner.QueryRow(ctx, `SELECT payload, parse_status FROM source_observations WHERE id=$1`, r.Observation.ID.String()).Scan(&payload, &status); err != nil ||
		!bytes.Equal(payload, bad) || status != "unparseable" {
		t.Fatalf("snapshot not preserved verbatim: %v %q", err, status)
	}
	if e.revCount(t, a.Asset.ID) != 1 || *e.head(t, wsA, a.Asset.ID).HeadRevisionID != a.Revision.ID {
		t.Fatal("unparseable snapshot must not touch history")
	}
	src, _ := e.svc.GetSource(ctx, identity.MustParse(wsA), a.Source.ID)
	if *src.LastObservedToken != "c2" || *src.LastObservedHash != a.Observation.SourceHash {
		t.Fatalf("cursor: %+v", src)
	}
	// Author fixes the file back to the last good content: unchanged, nothing lost, nothing duplicated.
	fix, err := e.ingest(wsA, a.Source.ID, "c3", t0.Add(2*time.Minute), "a.md", md("good"), "")
	if err != nil || fix.Outcome != content.ObsUnchanged {
		t.Fatalf("%v %+v", err, fix.Outcome)
	}
	// An unknown file that cannot be parsed has no asset to attach to: refused, nothing stored.
	_, err = e.imp(impOpts{extID: "f2", loc: "b.md", token: "d1", body: bad})
	var pe *content.ParseError
	if !errors.As(err, &pe) || count(t, e, `SELECT count(*) FROM content_assets`) != 1 || count(t, e, `SELECT count(*) FROM content_sources`) != 1 {
		t.Fatalf("unparseable import: %v", err)
	}
}

// Acceptance C: frontmatter + unsupported embedded block.
func TestAcceptanceC_FrontmatterAndUnsupportedBlocksArePreserved(t *testing.T) {
	e := setup(t)
	raw := []byte("---\ntitle: Rich\nslug: rich-post\ntags: [a, b]\ncustom:\n  nested: true\n---\n# Rich\n\nIntro\n\n<iframe src=\"https://example.com/embed\"></iframe>\n\n| a | b |\n|---|---|\n| 1 | 2 |\n")
	r, err := e.imp(impOpts{extID: "f1", loc: "rich.md", token: "c1", body: raw, write: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Warnings) != 2 || r.Warnings[0].Kind != "html_block" || r.Warnings[1].Kind != "table" {
		t.Fatalf("conversion must be explicitly flagged: %+v", r.Warnings)
	}
	got, err := e.svc.GetRevision(ctx, identity.MustParse(wsA), r.Asset.ID, r.Revision.ID)
	if err != nil {
		t.Fatal(err)
	}
	var fm map[string]any
	if !bytes.Equal(got.Original.RawBytes, raw) || json.Unmarshal(got.Original.Frontmatter, &fm) != nil ||
		fm["custom"].(map[string]any)["nested"] != true || fm["slug"] != "rich-post" {
		t.Fatalf("original lost: %s", got.Original.Frontmatter)
	}
	d := got.Document
	if d.Metadata.Title != "Rich" || d.Metadata.Slug != "rich-post" || len(d.Metadata.Tags) != 2 || r.Asset.Slug != "rich-post" {
		t.Fatalf("metadata: %+v", d.Metadata)
	}
	var unsupported []string
	for _, b := range d.Blocks {
		if b.Type == content.BlockUnsupported {
			unsupported = append(unsupported, b.Text)
		}
	}
	if len(unsupported) != 2 || unsupported[0] != `<iframe src="https://example.com/embed"></iframe>` || unsupported[1] != "| a | b |\n|---|---|\n| 1 | 2 |" {
		t.Fatalf("unsupported payload not preserved verbatim: %q", unsupported)
	}
	// Normalised content hash is independent of the path/token (volatile source data is excluded).
	r2, err := e.imp(impOpts{ws: wsB, extID: "other-id", loc: "other/dir/copy.md", token: "zzz", body: raw})
	if err != nil || r2.Revision.ContentHash != r.Revision.ContentHash {
		t.Fatalf("content hash depends on volatile source data: %v", err)
	}
}

func TestIngestionIsAtomicUnderFailure(t *testing.T) {
	for _, failOn := range []string{"revision.created", "source.observed", "source.location_changed"} {
		t.Run(failOn, func(t *testing.T) {
			e := setup(t)
			a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("v1"), write: true})
			real := e.svc.Audit
			e.svc.Audit = failingAudit{failOn}
			if _, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(time.Minute), "b.md", md("v2"), "key-fail-0001"); err == nil {
				t.Fatal("expected failure")
			}
			e.svc.Audit = real
			src, _ := e.svc.GetSource(ctx, identity.MustParse(wsA), a.Source.ID)
			if *src.LastObservedToken != "c1" || src.Location != "a.md" || e.revCount(t, a.Asset.ID) != 1 ||
				count(t, e, `SELECT count(*) FROM source_observations WHERE observed_token='c2'`) != 0 {
				t.Fatalf("partial state survived: %+v", src)
			}
			if _, err := e.ingest(wsA, a.Source.ID, "c2", t0.Add(time.Minute), "b.md", md("v2"), "key-fail-0001"); err != nil {
				t.Fatalf("retry: %v", err)
			}
		})
	}
	t.Run("import", func(t *testing.T) {
		e := setup(t)
		e.svc.Audit = failingAudit{"source.registered"}
		if _, err := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("v1")}); err == nil {
			t.Fatal("expected failure")
		}
		if count(t, e, `SELECT count(*) FROM content_assets`)+count(t, e, `SELECT count(*) FROM content_sources`)+count(t, e, `SELECT count(*) FROM source_observations`) != 0 {
			t.Fatal("import left partial state")
		}
	})
}

func TestObservationsAreTenantScopedAndPaged(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("v1"), write: true})
	for i := 2; i <= 4; i++ {
		if _, err := e.ingest(wsA, a.Source.ID, fmt.Sprintf("c%d", i), t0.Add(time.Duration(i)*time.Minute), "a.md", md(fmt.Sprintf("v%d", i)), ""); err != nil {
			t.Fatal(err)
		}
	}
	ws := identity.MustParse(wsA)
	p1, err := e.svc.ListObservations(ctx, ws, a.Source.ID, "", 3)
	if err != nil || len(p1.Items) != 3 || p1.NextCursor == "" {
		t.Fatalf("%v %+v", err, p1)
	}
	p2, _ := e.svc.ListObservations(ctx, ws, a.Source.ID, p1.NextCursor, 3)
	if len(p2.Items) != 1 || p2.NextCursor != "" || p2.Items[0].Token != "c4" {
		t.Fatalf("%+v", p2)
	}
	if _, err := e.svc.ListObservations(ctx, identity.MustParse(wsB), a.Source.ID, "", 3); !errors.Is(err, content.ErrSourceNotFound) {
		t.Errorf("cross-tenant list: %v", err)
	}
	if _, err := e.svc.GetSource(ctx, identity.MustParse(wsB), a.Source.ID); !errors.Is(err, content.ErrSourceNotFound) {
		t.Errorf("cross-tenant get: %v", err)
	}
	if _, err := e.ingest(wsB, a.Source.ID, "x1", t0, "a.md", md("hack"), ""); !errors.Is(err, content.ErrSourceNotFound) {
		t.Errorf("cross-tenant ingest: %v", err)
	}
	if _, err := e.svc.ListObservations(ctx, ws, a.Source.ID, "junk", 3); !errors.Is(err, content.ErrInvalidCursor) {
		t.Errorf("bad cursor: %v", err)
	}
}

func TestObservationsAreAppendOnly(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("v1")})
	for _, q := range []string{
		`UPDATE source_observations SET outcome='unchanged' WHERE id=$1`,
		`DELETE FROM source_observations WHERE id=$1`,
	} {
		if _, err := e.db.Owner.Exec(ctx, q, a.Observation.ID.String()); err == nil {
			t.Errorf("owner allowed: %s", q)
		}
		if _, err := e.db.Runtime.Pool.Exec(ctx, q, a.Observation.ID.String()); err == nil {
			t.Errorf("runtime allowed: %s", q)
		}
	}
	if _, err := e.db.Owner.Exec(ctx, `TRUNCATE source_observations CASCADE`); err == nil {
		t.Error("truncate allowed")
	}
}

func TestIngestionInputValidation(t *testing.T) {
	e := setup(t)
	a, _ := e.imp(impOpts{extID: "f1", loc: "a.md", token: "c1", body: md("v1"), write: true})
	var ve *content.ValidationError
	bad := map[string]func() error{
		"empty token": func() error {
			_, err := e.ingest(wsA, a.Source.ID, "", t0, "a.md", md("x"), "k-val-000001")
			return err
		},
		"no time": func() error {
			_, err := e.ingest(wsA, a.Source.ID, "t", time.Time{}, "a.md", md("x"), "k-val-000002")
			return err
		},
		"absolute path": func() error {
			_, err := e.ingest(wsA, a.Source.ID, "t", t0, "/etc/passwd", md("x"), "k-val-000003")
			return err
		},
		"dotdot path": func() error {
			_, err := e.ingest(wsA, a.Source.ID, "t", t0, "a/../../b.md", md("x"), "k-val-000004")
			return err
		},
		"empty content": func() error { _, err := e.ingest(wsA, a.Source.ID, "t", t0, "a.md", nil, "k-val-000005"); return err },
		"too large": func() error {
			_, err := e.ingest(wsA, a.Source.ID, "t", t0, "a.md", bytes.Repeat([]byte("a"), 3<<20), "k-val-000006")
			return err
		},
		"no key": func() error {
			_, err := e.svc.IngestSnapshot(ctx, content.IngestCommand{WorkspaceID: identity.MustParse(wsA), Actor: content.Actor{Type: "u", ID: "a"}, SourceID: a.Source.ID})
			return err
		},
	}
	for name, f := range bad {
		if err := f(); !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.ingest(wsA, identity.NewSystemGenerator().New(), "t", t0, "a.md", md("x"), "k-val-000007"); !errors.Is(err, content.ErrSourceNotFound) {
		t.Errorf("unknown source: %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM source_observations WHERE source_id=$1`, a.Source.ID.String()); n != 1 {
		t.Errorf("rejected input left observations: %d", n)
	}
}

package app_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/uow"
)

func docText(t string) content.CanonicalDocument {
	return content.CanonicalDocument{SchemaVersion: 1, Metadata: content.DocumentMetadata{Title: "T"},
		Blocks: []content.Block{{ID: "b1", Type: "p", Text: t}}}
}

func (e env) newAsset(t *testing.T, ws, slug string) content.CreateAssetResult {
	t.Helper()
	c := cmd(ws, "create-"+slug)
	c.Slug = slug
	r, err := e.svc.CreateAsset(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (e env) addSource(t *testing.T, ws string, asset identity.ID, ext string, auth content.AuthorityMode, write bool) content.Source {
	t.Helper()
	s, err := e.svc.RegisterSource(ctx, content.RegisterSourceCommand{
		WorkspaceID: identity.MustParse(ws), AssetID: asset, Actor: content.Actor{Type: "user", ID: "alice"}, RequestID: "r",
		Kind: content.SourceGit, Provider: "github", ExternalAccount: "acme", ExternalID: ext,
		Location: "posts/" + ext + ".md", Authority: auth, WriteEnabled: write,
	})
	if err != nil {
		t.Fatalf("register source: %v", err)
	}
	return s
}

func (e env) propose(ws string, asset, base identity.ID, src *identity.ID, branch bool, text, key string) (content.RevisionResult, error) {
	return e.svc.CreateRevision(ctx, content.CreateRevisionCommand{
		WorkspaceID: identity.MustParse(ws), Actor: content.Actor{Type: "user", ID: "alice"}, RequestID: "req",
		IdempotencyKey: key, AssetID: asset, SourceID: src, BaseRevisionID: base, AllowBranch: branch,
		Document: docText(text), Message: text,
	})
}

func (e env) merge(ws string, asset identity.ID, parents []identity.ID, expectedHead identity.ID, text, key string) (content.RevisionResult, error) {
	return e.svc.CreateMergeRevision(ctx, content.CreateMergeRevisionCommand{
		WorkspaceID: identity.MustParse(ws), Actor: content.Actor{Type: "user", ID: "alice"}, RequestID: "req",
		IdempotencyKey: key, AssetID: asset, ParentRevisionIDs: parents, ExpectedHeadID: expectedHead,
		Document: docText(text), Message: text,
	})
}

func (e env) head(t *testing.T, ws string, asset identity.ID) content.Asset {
	t.Helper()
	a, err := e.svc.GetAsset(ctx, identity.MustParse(ws), asset)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func ptr(id identity.ID) *identity.ID { return &id }

func TestProposeFromHeadAdvancesHead(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	r, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, false, "v2", "k-propose-1")
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != content.OutcomeHeadAdvanced || r.Conflict != nil || r.Revision.Sequence != 2 ||
		len(r.Revision.Parents) != 1 || r.Revision.Parents[0] != a.Revision.ID {
		t.Fatalf("%+v", r)
	}
	if r.Asset.Version != 2 || *r.Asset.HeadRevisionID != r.Revision.ID {
		t.Fatalf("asset: %+v", r.Asset)
	}
	got := e.head(t, wsA, a.Asset.ID)
	if got.Version != 2 || *got.HeadRevisionID != r.Revision.ID || got.ETag() != r.Asset.ETag() {
		t.Fatalf("persisted head differs: %+v vs %+v", got, r.Asset)
	}
	if n := count(t, e, `SELECT count(*) FROM audit_events WHERE action='revision.created' AND resource_id=$1`, r.Revision.ID.String()); n != 1 {
		t.Fatalf("audit = %d", n)
	}
}

func TestStaleBaseWithoutBranchRecordsConflictAndNeverMovesHead(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	r2, _ := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, false, "from-A", "k-1-00000")
	stale, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, false, "from-B", "k-2-00000")
	if err != nil {
		t.Fatal(err)
	}
	if stale.Outcome != content.OutcomeConflictDetect || stale.Conflict == nil {
		t.Fatalf("%+v", stale)
	}
	c := stale.Conflict
	if c.Status != content.ConflictOpen || c.BaseRevisionID != a.Revision.ID || c.CandidateRevisionID != stale.Revision.ID ||
		*c.CompetingRevisionID != r2.Revision.ID {
		t.Fatalf("conflict: %+v", c)
	}
	if head := e.head(t, wsA, a.Asset.ID); *head.HeadRevisionID != r2.Revision.ID || head.Version != 2 {
		t.Fatalf("head moved: %+v", head)
	}
	// The rejected proposal is NOT lost: it exists as an immutable sibling.
	got, err := e.svc.GetRevision(ctx, identity.MustParse(wsA), a.Asset.ID, stale.Revision.ID)
	if err != nil || got.Document.Blocks[0].Text != "from-B" || got.Parents[0] != a.Revision.ID {
		t.Fatalf("candidate not preserved: %v %+v", err, got)
	}
	// Replaying the same request returns the same conflict outcome, no new rows.
	again, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, false, "from-B", "k-2-00000")
	if err != nil || !again.Replayed || again.Outcome != content.OutcomeConflictDetect || again.Conflict.ID != c.ID {
		t.Fatalf("replay: %v %+v", err, again)
	}
	if n := count(t, e, `SELECT count(*) FROM content_conflicts`); n != 1 {
		t.Fatalf("conflicts = %d", n)
	}
}

func TestStaleBaseWithBranchCreatesSibling(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	r2, _ := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "A", "k-1-00000")
	r3, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "B", "k-2-00000")
	if err != nil || r3.Outcome != content.OutcomeBranchCreated || r3.Conflict == nil {
		t.Fatalf("%v %+v", err, r3)
	}
	if *e.head(t, wsA, a.Asset.ID).HeadRevisionID != r2.Revision.ID {
		t.Fatal("branch must not move head")
	}
	if r3.Revision.Parents[0] != a.Revision.ID || r3.Revision.Sequence != 3 {
		t.Fatalf("%+v", r3.Revision)
	}
}

// The "critical proof" of spec §19.
func TestCriticalProofCausalityPreserved(t *testing.T) {
	e := setup(t)
	ws := identity.MustParse(wsA)
	base := e.newAsset(t, wsA, "proof") // R1
	asset, r1 := base.Asset.ID, base.Revision
	srcGit := e.addSource(t, wsA, asset, "git-file", content.AuthorityShared, true)
	srcCMS := e.addSource(t, wsA, asset, "cms-post", content.AuthorityShared, true)

	r2a, err := e.propose(wsA, asset, r1.ID, &srcGit.ID, true, "git edit", "k-git-0001")
	if err != nil || r2a.Outcome != content.OutcomeHeadAdvanced {
		t.Fatalf("%v %+v", err, r2a.Outcome)
	}
	r2b, err := e.propose(wsA, asset, r1.ID, &srcCMS.ID, true, "cms edit", "k-cms-0001")
	if err != nil || r2b.Outcome != content.OutcomeBranchCreated {
		t.Fatalf("%v %+v", err, r2b.Outcome)
	}
	c := r2b.Conflict
	if *c.SourceID != srcCMS.ID || *c.CompetingRevisionID != r2a.Revision.ID {
		t.Fatalf("conflict provenance: %+v", c)
	}

	// Explicit merge R3 with both parents, prepared against head = R2A.
	r3, err := e.merge(wsA, asset, []identity.ID{r2b.Revision.ID, r2a.Revision.ID}, r2a.Revision.ID, "git edit + cms edit", "k-merge-001")
	if err != nil || r3.Outcome != content.OutcomeMerged {
		t.Fatalf("%v %+v", err, r3.Outcome)
	}
	if len(r3.Revision.Parents) != 2 || *r3.Asset.HeadRevisionID != r3.Revision.ID || r3.Asset.Version != 3 {
		t.Fatalf("merge: %+v", r3)
	}
	// Close the conflict with the merge.
	resolved, err := e.svc.ResolveConflict(ctx, content.ResolveConflictCommand{
		WorkspaceID: ws, Actor: content.Actor{Type: "user", ID: "alice"}, RequestID: "r", ConflictID: c.ID,
		Action: content.ResolveMerged, ResolutionRevisionID: ptr(r3.Revision.ID), Message: "merged by hand"})
	if err != nil || resolved.Status != content.ConflictResolved || *resolved.ResolutionRevisionID != r3.Revision.ID {
		t.Fatalf("resolve: %v %+v", err, resolved)
	}

	// No lost history: all 4 revisions queryable with intact parent edges.
	page, err := e.svc.ListRevisions(ctx, ws, asset, "", 50)
	if err != nil || len(page.Items) != 4 {
		t.Fatalf("revisions: %v %d", err, len(page.Items))
	}
	parents := map[identity.ID][]identity.ID{}
	for _, it := range page.Items {
		parents[it.ID] = it.Parents
	}
	if len(parents[r1.ID]) != 0 || parents[r2a.Revision.ID][0] != r1.ID || parents[r2b.Revision.ID][0] != r1.ID || len(parents[r3.Revision.ID]) != 2 {
		t.Fatalf("lineage wrong: %v", parents)
	}
	// Ancestry is queryable.
	rr := postgres.RevisionRepo{DB: e.db.Runtime}
	for _, anc := range []identity.ID{r1.ID, r2a.Revision.ID, r2b.Revision.ID} {
		if ok, err := rr.IsAncestor(ctx, nil, ws, asset, anc, r3.Revision.ID); err != nil || !ok {
			t.Fatalf("%s must be ancestor of merge: %v %v", anc, ok, err)
		}
	}
	if ok, _ := rr.IsAncestor(ctx, nil, ws, asset, r2a.Revision.ID, r2b.Revision.ID); ok {
		t.Fatal("siblings are not ancestors of each other")
	}
	if ok, _ := rr.IsAncestor(ctx, nil, ws, asset, r3.Revision.ID, r1.ID); ok {
		t.Fatal("descendant is not an ancestor")
	}
	// Immutability + determinism: each revision's stored hash recomputes, and the
	// first revision is byte-identical to what was returned at creation.
	for _, rev := range []content.Revision{r1, r2a.Revision, r2b.Revision, r3.Revision} {
		got, err := e.svc.GetRevision(ctx, ws, asset, rev.ID)
		if err != nil {
			t.Fatal(err)
		}
		if h, _ := content.ContentHash(got.Document, got.CanonicalizationVer); h != got.ContentHash || h != rev.ContentHash {
			t.Fatalf("hash unstable for %s", rev.ID)
		}
	}
	// Auditable decisions: every step recorded with the actor.
	want := map[string]int{"revision.created": 3, "revision.merged": 1, "conflict.detected": 1, "conflict.resolved": 1, "source.registered": 2}
	for action, n := range want {
		if got := count(t, e, `SELECT count(*) FROM audit_events WHERE action=$1`, action); got != n {
			t.Errorf("audit %s = %d, want %d", action, got, n)
		}
	}
}

func TestConcurrentProposalsFromSameHeadNeverOverwrite(t *testing.T) {
	for _, branch := range []bool{true, false} {
		t.Run(fmt.Sprintf("allow_branch=%v", branch), func(t *testing.T) {
			e := setup(t)
			a := e.newAsset(t, wsA, "race")
			const n = 10
			var wg sync.WaitGroup
			res := make([]content.RevisionResult, n)
			errs := make([]error, n)
			start := make(chan struct{})
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					res[i], errs[i] = e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, branch, fmt.Sprintf("edit-%d", i), fmt.Sprintf("race-key-%03d", i))
				}(i)
			}
			close(start)
			wg.Wait()
			advanced, others := 0, 0
			var winner identity.ID
			for i := range res {
				if errs[i] != nil {
					t.Fatalf("worker %d: %v", i, errs[i])
				}
				if res[i].Outcome == content.OutcomeHeadAdvanced {
					advanced++
					winner = res[i].Revision.ID
				} else {
					others++
				}
			}
			if advanced != 1 || others != n-1 {
				t.Fatalf("advanced=%d others=%d", advanced, others)
			}
			if *e.head(t, wsA, a.Asset.ID).HeadRevisionID != winner || e.head(t, wsA, a.Asset.ID).Version != 2 {
				t.Fatal("head must be the single winner")
			}
			// Every proposal survives as its own revision; sequences are unique and gapless.
			if c := count(t, e, `SELECT count(*) FROM content_revisions WHERE asset_id=$1`, a.Asset.ID.String()); c != n+1 {
				t.Fatalf("revisions = %d", c)
			}
			if c := count(t, e, `SELECT count(DISTINCT sequence) FROM content_revisions WHERE asset_id=$1 AND sequence BETWEEN 1 AND $2`, a.Asset.ID.String(), n+1); c != n+1 {
				t.Fatalf("sequences not unique/gapless: %d", c)
			}
			if c := count(t, e, `SELECT count(DISTINCT content_hash) FROM content_revisions WHERE asset_id=$1`, a.Asset.ID.String()); c != n+1 {
				t.Fatalf("distinct contents = %d", c)
			}
			if c := count(t, e, `SELECT count(*) FROM content_conflicts WHERE status='open'`); c != n-1 {
				t.Fatalf("conflicts = %d", c)
			}
		})
	}
}

func TestConcurrentSameKeyProposalCreatesOneRevision(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	var wg sync.WaitGroup
	const n = 8
	replays := make([]bool, n)
	ids := make([]identity.ID, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "same", "same-key-0001")
			if err != nil {
				t.Error(err)
				return
			}
			replays[i], ids[i] = r.Replayed, r.Revision.ID
		}(i)
	}
	wg.Wait()
	r := 0
	for i := range ids {
		if ids[i] != ids[0] {
			t.Fatal("different revisions for one key")
		}
		if replays[i] {
			r++
		}
	}
	if r != n-1 || count(t, e, `SELECT count(*) FROM content_revisions WHERE asset_id=$1`, a.Asset.ID.String()) != 2 {
		t.Fatalf("replays=%d", r)
	}
}

func TestSourceAuthorityEnforced(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	other := e.newAsset(t, wsA, "b")
	ro := e.addSource(t, wsA, a.Asset.ID, "ro", content.AuthorityReadOnly, false)
	noGrant := e.addSource(t, wsA, a.Asset.ID, "nogrant", content.AuthorityShared, false)
	ok := e.addSource(t, wsA, a.Asset.ID, "ok", content.AuthorityShared, true)
	foreign := e.addSource(t, wsA, other.Asset.ID, "foreign", content.AuthorityShared, true)

	if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, &ro.ID, true, "x", "k-ro-00001"); !errors.Is(err, content.ErrSourceReadOnly) {
		t.Errorf("read-only: %v", err)
	}
	if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, &noGrant.ID, true, "x", "k-ng-00001"); !errors.Is(err, content.ErrSourceWriteNotGranted) {
		t.Errorf("no grant: %v", err)
	}
	if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, &foreign.ID, true, "x", "k-fo-00001"); !errors.Is(err, content.ErrSourceNotFound) {
		t.Errorf("source of another asset: %v", err)
	}
	if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, ptr(identity.NewSystemGenerator().New()), true, "x", "k-un-00001"); !errors.Is(err, content.ErrSourceNotFound) {
		t.Errorf("unknown source: %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM content_revisions WHERE asset_id=$1`, a.Asset.ID.String()); n != 1 {
		t.Fatalf("rejected proposals left %d revisions", n)
	}
	// Granting write enables the previously rejected source, and is audited.
	granted := true
	if _, err := e.svc.UpdateSource(ctx, content.UpdateSourceCommand{WorkspaceID: identity.MustParse(wsA), SourceID: noGrant.ID,
		Actor: content.Actor{Type: "user", ID: "admin"}, RequestID: "r", WriteEnabled: &granted}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, &noGrant.ID, true, "x", "k-ng-00002"); err != nil {
		t.Errorf("after grant: %v", err)
	}
	if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, &ok.ID, true, "y", "k-ok-00001"); err != nil {
		t.Errorf("ok source: %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM audit_events WHERE action='source.write_grant_changed' AND actor_id='admin'`); n != 1 {
		t.Errorf("grant change not audited: %d", n)
	}
}

func TestSourceRegistryRules(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	b := e.newAsset(t, wsA, "b")
	s := e.addSource(t, wsA, a.Asset.ID, "x", content.AuthorityShared, false)
	if s.WriteEnabled {
		t.Fatal("write must be off unless explicitly granted")
	}
	reg := func(asset identity.ID, ws string, auth content.AuthorityMode, write bool) error {
		_, err := e.svc.RegisterSource(ctx, content.RegisterSourceCommand{WorkspaceID: identity.MustParse(ws), AssetID: asset,
			Actor: content.Actor{Type: "user", ID: "u"}, Kind: content.SourceGit, Provider: "github", ExternalAccount: "acme",
			ExternalID: "x", Authority: auth, WriteEnabled: write})
		return err
	}
	if err := reg(b.Asset.ID, wsA, content.AuthorityShared, false); !errors.Is(err, content.ErrSourceAlreadyBound) {
		t.Errorf("same external identity on another asset: %v", err)
	}
	var ve *content.ValidationError
	if err := reg(b.Asset.ID, wsA, content.AuthorityReadOnly, true); !errors.As(err, &ve) {
		t.Errorf("read_only + write grant must be invalid: %v", err)
	}
	if err := reg(a.Asset.ID, wsB, content.AuthorityShared, false); !errors.Is(err, content.ErrAssetNotFound) {
		t.Errorf("cross-tenant asset: %v", err)
	}
	// Flip to read_only while granted must be refused; revoke then flip works, audited.
	ro := content.AuthorityReadOnly
	yes, no := true, false
	upd := func(c content.UpdateSourceCommand) error {
		c.WorkspaceID, c.SourceID, c.Actor, c.RequestID = identity.MustParse(wsA), s.ID, content.Actor{Type: "user", ID: "u"}, "r"
		_, err := e.svc.UpdateSource(ctx, c)
		return err
	}
	_ = upd(content.UpdateSourceCommand{WriteEnabled: &yes})
	if err := upd(content.UpdateSourceCommand{Authority: &ro}); !errors.As(err, &ve) {
		t.Errorf("read_only while write enabled: %v", err)
	}
	if err := upd(content.UpdateSourceCommand{Authority: &ro, WriteEnabled: &no}); err != nil {
		t.Errorf("revoke+read_only: %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM audit_events WHERE action='source.authority_changed'`); n != 1 {
		t.Errorf("authority change audit = %d", n)
	}
	list, err := e.svc.ListSources(ctx, identity.MustParse(wsA), a.Asset.ID)
	if err != nil || len(list) != 1 || list[0].Authority != content.AuthorityReadOnly {
		t.Errorf("list: %v %+v", err, list)
	}
	if _, err := e.svc.ListSources(ctx, identity.MustParse(wsB), a.Asset.ID); !errors.Is(err, content.ErrAssetNotFound) {
		t.Errorf("cross-tenant list: %v", err)
	}
}

func TestProposalBaseAndTenantValidation(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	b := e.newAsset(t, wsA, "b")
	c := e.newAsset(t, wsB, "c")
	for name, base := range map[string]identity.ID{"other asset": b.Revision.ID, "other tenant": c.Revision.ID, "unknown": identity.NewSystemGenerator().New()} {
		if _, err := e.propose(wsA, a.Asset.ID, base, nil, true, "x", "k-"+strings.ReplaceAll(name, " ", "")+"-1"); !errors.Is(err, content.ErrParentInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.propose(wsB, a.Asset.ID, a.Revision.ID, nil, true, "x", "k-xt-000001"); !errors.Is(err, content.ErrAssetNotFound) {
		t.Errorf("cross-tenant asset: %v", err)
	}
	var ve *content.ValidationError
	if _, err := e.propose(wsA, a.Asset.ID, identity.ID{}, nil, true, "x", "k-zero-0001"); !errors.As(err, &ve) {
		t.Errorf("zero base: %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM content_revisions`); n != 3 {
		t.Fatalf("revisions = %d", n)
	}
}

func TestMergeRules(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	other := e.newAsset(t, wsA, "b")
	r1 := a.Revision.ID
	r2a, _ := e.propose(wsA, a.Asset.ID, r1, nil, true, "A", "k-a-000001")
	r2b, _ := e.propose(wsA, a.Asset.ID, r1, nil, true, "B", "k-b-000001")
	head := r2a.Revision.ID

	var ve *content.ValidationError
	_ = ve
	// Shape rules.
	if _, err := e.merge(wsA, a.Asset.ID, []identity.ID{head}, head, "m", "k-m-000001"); !errors.Is(err, content.ErrParentInvalid) {
		t.Errorf("single parent: %v", err)
	}
	if _, err := e.merge(wsA, a.Asset.ID, []identity.ID{head, head}, head, "m", "k-m-000002"); !errors.Is(err, content.ErrParentInvalid) {
		t.Errorf("duplicate parent: %v", err)
	}
	if _, err := e.merge(wsA, a.Asset.ID, []identity.ID{head, other.Revision.ID}, head, "m", "k-m-000003"); !errors.Is(err, content.ErrParentInvalid) {
		t.Errorf("cross-asset parent: %v", err)
	}
	// Stale expected head.
	_, err := e.merge(wsA, a.Asset.ID, []identity.ID{r2a.Revision.ID, r2b.Revision.ID}, r1, "m", "k-m-000004")
	var hm *content.HeadMovedError
	if !errors.As(err, &hm) || hm.Current != head {
		t.Errorf("head moved: %v", err)
	}
	// A merge that drops the head's lineage is refused (R1 + B, head is A).
	if _, err := e.merge(wsA, a.Asset.ID, []identity.ID{r1, r2b.Revision.ID}, head, "m", "k-m-000005"); !errors.Is(err, content.ErrMergeExcludesHead) {
		t.Errorf("excludes head: %v", err)
	}
	if n := count(t, e, `SELECT count(*) FROM content_revisions WHERE asset_id=$1`, a.Asset.ID.String()); n != 3 {
		t.Fatalf("failed merges left revisions: %d", n)
	}
	// Valid: parent order is irrelevant; replay returns the same merge; ancestor-of-parent counts as descending from head.
	m1, err := e.merge(wsA, a.Asset.ID, []identity.ID{r2b.Revision.ID, r2a.Revision.ID}, head, "merged", "k-m-000006")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := e.merge(wsA, a.Asset.ID, []identity.ID{r2a.Revision.ID, r2b.Revision.ID}, head, "merged", "k-m-000006")
	if err != nil || !m2.Replayed || m2.Revision.ID != m1.Revision.ID {
		t.Fatalf("merge replay: %v %+v", err, m2.Replayed)
	}
	// Three-parent merge on top, with the previous merge as an ancestor-style parent.
	r2c, _ := e.propose(wsA, a.Asset.ID, r1, nil, true, "C", "k-c-000001")
	m3, err := e.merge(wsA, a.Asset.ID, []identity.ID{m1.Revision.ID, r2c.Revision.ID}, m1.Revision.ID, "merged2", "k-m-000007")
	if err != nil || len(m3.Revision.Parents) != 2 {
		t.Fatalf("%v", err)
	}
	// Stale again after head moved.
	if _, err := e.merge(wsA, a.Asset.ID, []identity.ID{m1.Revision.ID, r2c.Revision.ID}, m1.Revision.ID, "merged3", "k-m-000008"); !errors.As(err, &hm) {
		t.Errorf("expected head_moved: %v", err)
	}
	// Reusing a key for different content fails.
	if _, err := e.merge(wsA, a.Asset.ID, []identity.ID{r2a.Revision.ID, r2b.Revision.ID}, head, "different", "k-m-000006"); !errors.Is(err, idempotency.ErrKeyReused) {
		t.Errorf("key reuse: %v", err)
	}
	// Cross-tenant.
	if _, err := e.merge(wsB, a.Asset.ID, []identity.ID{r2a.Revision.ID, r2b.Revision.ID}, head, "m", "k-m-000009"); !errors.Is(err, content.ErrAssetNotFound) {
		t.Errorf("cross-tenant: %v", err)
	}
}

func TestResolveConflictRules(t *testing.T) {
	e := setup(t)
	ws := identity.MustParse(wsA)
	a := e.newAsset(t, wsA, "a")
	r2a, _ := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "A", "k-a-000001")
	r2b, _ := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "B", "k-b-000001")
	r2c, _ := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "C", "k-c-000001")
	actor := content.Actor{Type: "user", ID: "alice"}
	resolve := func(id identity.ID, act content.ResolutionAction, rev *identity.ID) (content.Conflict, error) {
		return e.svc.ResolveConflict(ctx, content.ResolveConflictCommand{WorkspaceID: ws, Actor: actor, RequestID: "r",
			ConflictID: id, Action: act, ResolutionRevisionID: rev})
	}
	cB, cC := r2b.Conflict.ID, r2c.Conflict.ID

	// Bad inputs.
	if _, err := resolve(cB, content.ResolveMerged, nil); err == nil {
		t.Error("merged without revision must fail")
	}
	if _, err := resolve(cB, content.ResolveDismissed, ptr(r2a.Revision.ID)); err == nil {
		t.Error("dismissed with revision must fail")
	}
	if _, err := resolve(cB, "bogus", nil); err == nil {
		t.Error("unknown action must fail")
	}
	// Revision that does not descend from both sides.
	for name, rev := range map[string]identity.ID{"candidate itself": r2b.Revision.ID, "competing itself": r2a.Revision.ID, "unrelated sibling": r2c.Revision.ID} {
		if _, err := resolve(cB, content.ResolveMerged, ptr(rev)); !errors.Is(err, content.ErrResolutionInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := resolve(cB, content.ResolveMerged, ptr(identity.NewSystemGenerator().New())); !errors.Is(err, content.ErrResolutionInvalid) {
		t.Errorf("unknown revision: %v", err)
	}
	m, err := e.merge(wsA, a.Asset.ID, []identity.ID{r2a.Revision.ID, r2b.Revision.ID}, r2a.Revision.ID, "m", "k-m-000001")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := resolve(cB, content.ResolveMerged, ptr(m.Revision.ID)); err != nil || c.Status != content.ConflictResolved {
		t.Fatalf("%v %+v", err, c)
	}
	if _, err := resolve(cB, content.ResolveDismissed, nil); !errors.Is(err, content.ErrConflictNotOpen) {
		t.Errorf("double resolve: %v", err)
	}
	// Conflict C vs head: the merge doesn't include C, so merged is invalid; dismiss works.
	if _, err := resolve(cC, content.ResolveMerged, ptr(m.Revision.ID)); !errors.Is(err, content.ErrResolutionInvalid) {
		t.Errorf("merge lacks C: %v", err)
	}
	if c, err := resolve(cC, content.ResolveDismissed, nil); err != nil || c.Status != content.ConflictDismissed || c.ResolutionRevisionID != nil {
		t.Fatalf("%v %+v", err, c)
	}
	// Unknown / cross-tenant conflict.
	if _, err := e.svc.ResolveConflict(ctx, content.ResolveConflictCommand{WorkspaceID: identity.MustParse(wsB), Actor: actor,
		ConflictID: cC, Action: content.ResolveDismissed}); !errors.Is(err, content.ErrConflictNotFound) {
		t.Errorf("cross-tenant: %v", err)
	}
	// Listing and paging.
	open, err := e.svc.ListConflicts(ctx, ws, a.Asset.ID, content.ConflictOpen, "", 10)
	if err != nil || len(open.Items) != 0 {
		t.Errorf("open: %v %d", err, len(open.Items))
	}
	p1, err := e.svc.ListConflicts(ctx, ws, a.Asset.ID, "", "", 1)
	if err != nil || len(p1.Items) != 1 || p1.NextCursor == "" {
		t.Fatalf("page1: %v %+v", err, p1)
	}
	p2, _ := e.svc.ListConflicts(ctx, ws, a.Asset.ID, "", p1.NextCursor, 5)
	if len(p2.Items) != 1 || p2.NextCursor != "" || p2.Items[0].ID == p1.Items[0].ID {
		t.Fatalf("page2: %+v", p2)
	}
	if _, err := e.svc.ListConflicts(ctx, ws, a.Asset.ID, "weird", "", 5); err == nil {
		t.Error("bad status must fail")
	}
	if _, err := e.svc.ListConflicts(ctx, ws, a.Asset.ID, "", "junk", 5); !errors.Is(err, content.ErrInvalidCursor) {
		t.Error("bad cursor")
	}
	if _, err := e.svc.ListConflicts(ctx, identity.MustParse(wsB), a.Asset.ID, "", "", 5); !errors.Is(err, content.ErrAssetNotFound) {
		t.Error("cross-tenant list")
	}
}

func TestProposalRollbackIsComplete(t *testing.T) {
	for _, failOn := range []string{"revision.created", "conflict.detected"} {
		t.Run(failOn, func(t *testing.T) {
			e := setup(t)
			a := e.newAsset(t, wsA, "a")
			if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "A", "k-a-000001"); err != nil {
				t.Fatal(err)
			}
			before := e.head(t, wsA, a.Asset.ID)
			realAudit := e.svc.Audit
			e.svc.Audit = failingAudit{failOn}
			// Stale proposal: writes revision + conflict (+ audit) before the injected failure.
			if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "B", "k-b-000001"); err == nil {
				t.Fatal("expected failure")
			}
			e.svc.Audit = realAudit
			if n := count(t, e, `SELECT count(*) FROM content_revisions WHERE asset_id=$1`, a.Asset.ID.String()); n != 2 {
				t.Errorf("revisions = %d", n)
			}
			if n := count(t, e, `SELECT count(*) FROM content_conflicts`); n != 0 {
				t.Errorf("conflicts = %d", n)
			}
			if n := count(t, e, `SELECT count(*) FROM idempotency_records WHERE idempotency_key='k-b-000001'`); n != 0 {
				t.Errorf("idempotency rows = %d", n)
			}
			if after := e.head(t, wsA, a.Asset.ID); after.Version != before.Version || *after.HeadRevisionID != *before.HeadRevisionID {
				t.Errorf("asset changed: %+v", after)
			}
			if _, err := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "B", "k-b-000001"); err != nil {
				t.Errorf("retry: %v", err)
			}
		})
	}
}

func TestParentEdgesCannotBeAddedToExistingRevisions(t *testing.T) {
	e := setup(t)
	a := e.newAsset(t, wsA, "a")
	r2, _ := e.propose(wsA, a.Asset.ID, a.Revision.ID, nil, true, "A", "k-a-000001")
	ws := identity.MustParse(wsA)
	rr := postgres.RevisionRepo{DB: e.db.Runtime}
	// Trying to make R1 a child of R2 would create a cycle R1 -> R2 -> R1.
	err := e.db.Runtime.WithinTransaction(ctx, func(ctx2 context.Context, tx uow.Tx) error {
		return rr.AddParents(ctx2, tx, ws, a.Asset.ID, a.Revision.ID, []identity.ID{r2.Revision.ID})
	})
	if err == nil {
		t.Fatal("rewiring an existing revision's ancestry must be refused")
	}
	// Same through the owner connection (trigger, not just grants).
	if _, err := e.db.Owner.Exec(ctx, `INSERT INTO content_revision_parents VALUES ($1,$2,$3,$4)`,
		wsA, a.Asset.ID.String(), a.Revision.ID.String(), r2.Revision.ID.String()); err == nil {
		t.Fatal("owner must be refused too")
	}
}

// Property test: IsAncestor equals the in-memory transitive closure on random DAGs.
func TestIsAncestorMatchesTransitiveClosureOnRandomDAGs(t *testing.T) {
	e := setup(t)
	ws := identity.MustParse(wsA)
	rr := postgres.RevisionRepo{DB: e.db.Runtime}
	for seed := int64(1); seed <= 3; seed++ {
		rng := rand.New(rand.NewSource(seed))
		a := e.newAsset(t, wsA, fmt.Sprintf("dag-%d", seed))
		asset := a.Asset.ID
		nodes := []identity.ID{a.Revision.ID}
		parents := map[identity.ID][]identity.ID{a.Revision.ID: nil}
		gen := identity.NewSystemGenerator()
		const n = 30
		for i := 1; i < n; i++ {
			k := 1 + rng.Intn(3)
			if k > len(nodes) {
				k = len(nodes)
			}
			set := map[identity.ID]bool{}
			for len(set) < k {
				set[nodes[rng.Intn(len(nodes))]] = true
			}
			var ps []identity.ID
			for p := range set {
				ps = append(ps, p)
			}
			id := gen.New()
			rev := content.Revision{ID: id, WorkspaceID: ws, AssetID: asset, Sequence: int64(i + 1), Parents: ps, SchemaVersion: 1,
				CanonicalizationVer: 1, Document: docText(fmt.Sprint(i)), Original: content.OriginalRepresentation{Format: content.FormatNative},
				ContentHash: strings.Repeat("e", 64), CreatedBy: content.Actor{Type: "user", ID: "u"}, CreatedAt: e.clk.Now()}
			if err := e.db.Runtime.WithinTransaction(ctx, func(ctx2 context.Context, tx uow.Tx) error { return rr.Create(ctx2, tx, rev) }); err != nil {
				t.Fatal(err)
			}
			nodes = append(nodes, id)
			parents[id] = ps
		}
		// Closure by DFS.
		anc := map[identity.ID]map[identity.ID]bool{}
		var visit func(identity.ID) map[identity.ID]bool
		visit = func(x identity.ID) map[identity.ID]bool {
			if m, ok := anc[x]; ok {
				return m
			}
			m := map[identity.ID]bool{}
			for _, p := range parents[x] {
				m[p] = true
				for q := range visit(p) {
					m[q] = true
				}
			}
			anc[x] = m
			return m
		}
		var mism []string
		for _, d := range nodes {
			for _, x := range nodes {
				got, err := rr.IsAncestor(ctx, nil, ws, asset, x, d)
				if err != nil {
					t.Fatal(err)
				}
				if got != visit(d)[x] {
					mism = append(mism, x.String()+"->"+d.String())
				}
			}
		}
		sort.Strings(mism)
		if len(mism) > 0 {
			t.Fatalf("seed %d: %d mismatches, first %s", seed, len(mism), mism[0])
		}
		// Irreflexive.
		if ok, _ := rr.IsAncestor(ctx, nil, ws, asset, nodes[5], nodes[5]); ok {
			t.Fatal("a revision is not its own ancestor")
		}
	}
}

package app_test

import (
	"errors"
	"math/rand"
	"testing"

	"github.com/dhawalhost/hci/internal/adapters/devto"
	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

const canonical = "https://blog.example.test/posts/original"

func (d denv) draftOp(t *testing.T, pubID identity.ID, typ publishing.OperationType, rev identity.ID, key string) publishing.Operation {
	t.Helper()
	r, err := d.pub.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice, RequestID: "r",
		IdempotencyKey: key, PublicationID: pubID, Type: typ, DesiredRevisionID: &rev, Draft: true})
	if err != nil {
		t.Fatalf("enqueue draft %s: %v", typ, err)
	}
	return r.Operation
}

func (d denv) bindCanonical(t *testing.T, asset identity.ID, url string) (publishing.Publication, error) {
	t.Helper()
	return d.pub.CreatePublication(ctx, publishing.CreatePublicationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "r", AssetID: asset, DestinationID: d.dest.ID, CanonicalURL: url})
}

func TestDevToDraftThenPublishWithCanonicalURL(t *testing.T) {
	d := setupDev(t)
	asset, r1, r2 := d.devRevs(t, "m6-draft")
	pub, err := d.bindCanonical(t, asset, canonical)
	if err != nil {
		t.Fatal(err)
	}
	d.draftOp(t, pub.ID, publishing.OpCreate, r1, "m6-create-d1")
	d.runAll(t)
	s := d.pubState(t, pub.ID)
	if s.Status != publishing.StatusDraft || !s.Draft || *s.DeliveredRevisionID != r1 || s.CanonicalURL != canonical ||
		d.dev.articles[0].Published || d.dev.articles[0].Canonical != canonical {
		t.Fatalf("%+v article=%+v", s, d.dev.articles[0])
	}
	d.draftOp(t, pub.ID, publishing.OpUpdate, r2, "m6-update-d1")
	d.runAll(t)
	if s = d.pubState(t, pub.ID); s.Status != publishing.StatusDraft || *s.DeliveredRevisionID != r2 || d.dev.articles[0].Published {
		t.Fatalf("%+v", s)
	}
	d.must(t, pub.ID, publishing.OpReconcile, nil, "m6-recon-d01")
	d.runAll(t)
	if s = d.pubState(t, pub.ID); s.Status != publishing.StatusDraft {
		t.Fatalf("reconcile of untouched draft: %+v", s)
	}
	d.must(t, pub.ID, publishing.OpUpdate, &r2, "m6-publish-01")
	d.runAll(t)
	if s = d.pubState(t, pub.ID); s.Status != publishing.StatusPublished || s.Draft || !d.dev.articles[0].Published {
		t.Fatalf("%+v", s)
	}
	_, err = d.pub.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice, RequestID: "r",
		IdempotencyKey: "m6-undraft-01", PublicationID: pub.ID, Type: publishing.OpUpdate, DesiredRevisionID: &r2, Draft: true})
	if !errors.Is(err, publishing.ErrStateInvalid) {
		t.Fatalf("published to draft: %v", err)
	}
	if d.dev.posts != 1 {
		t.Fatalf("posts=%d", d.dev.posts)
	}
}

func TestDevToAmbiguousDraftCreateNeverDuplicates(t *testing.T) {
	d := setupDev(t)
	asset, r1, _ := d.devRevs(t, "m6-amb")
	pub := d.bind(t, asset)
	d.draftOp(t, pub.ID, publishing.OpCreate, r1, "m6-create-amb")
	d.dev.faults = []string{"drop"}
	d.step(t)
	d.step(t)
	if s := d.pubState(t, pub.ID); s.Status != publishing.StatusDraft || d.dev.posts != 1 {
		t.Fatalf("%+v posts=%d", s, d.dev.posts)
	}
}

func TestDevToDraftPublishedOrCanonicalChangedRemotelyIsDrift(t *testing.T) {
	d := setupDev(t)
	asset, r1, r2 := d.devRevs(t, "m6-drift")
	pub, err := d.bindCanonical(t, asset, canonical)
	if err != nil {
		t.Fatal(err)
	}
	d.draftOp(t, pub.ID, publishing.OpCreate, r1, "m6-create-drf")
	d.runAll(t)
	d.dev.articles[0].Published = true // someone pressed publish on DEV
	d.must(t, pub.ID, publishing.OpReconcile, nil, "m6-recon-pub1")
	d.runAll(t)
	if s := d.pubState(t, pub.ID); s.Status != publishing.StatusOutOfSync {
		t.Fatalf("%+v", s)
	}
	puts := d.dev.puts
	op := d.draftOp(t, pub.ID, publishing.OpUpdate, r2, "m6-update-drf")
	d.runAll(t)
	if o := d.opState(t, op.ID); o.LastErrorCode != "remote_changed" || d.dev.puts != puts || !d.dev.articles[0].Published {
		t.Fatalf("draft update must not unpublish: %+v", o)
	}
	d.dev.articles[0].Published = false
	d.dev.articles[0].Canonical = "https://elsewhere.example.test/x"
	d.must(t, pub.ID, publishing.OpReconcile, nil, "m6-recon-can1")
	d.runAll(t)
	if s := d.pubState(t, pub.ID); s.Status != publishing.StatusOutOfSync {
		t.Fatalf("canonical change not detected: %+v", s)
	}
}

func TestDraftAndCanonicalNeedCapabilityAndValidInput(t *testing.T) {
	d := setupDev(t)
	asset, _, _ := d.devRevs(t, "m6-valid")
	for _, u := range []string{"http://x.test/a", "/relative", "https://user:pw@x.test/a", "https://x.test/a#frag"} {
		_, err := d.bindCanonical(t, asset, u)
		var ve *content.ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("%q: %v", u, err)
		}
	}
	p := setupPub(t) // owned blog: no drafts, no requested canonical URL
	a, r1, _ := p.assetWithRevs(t, "m6-blog")
	_, err := p.pub.CreatePublication(ctx, publishing.CreatePublicationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "r", AssetID: a, DestinationID: p.dest.ID, CanonicalURL: canonical})
	if !errors.Is(err, publishing.ErrCapability) {
		t.Fatalf("canonical on blog: %v", err)
	}
	pub := p.bind(t, a)
	_, err = p.pub.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice, RequestID: "r",
		IdempotencyKey: "m6-blog-draft", PublicationID: pub.ID, Type: publishing.OpCreate, DesiredRevisionID: &r1, Draft: true})
	if !errors.Is(err, publishing.ErrCapability) {
		t.Fatalf("draft on blog: %v", err)
	}
}

// One destination succeeds, the other fails, the worker restarts: nothing is duplicated.
func TestPartialFailureAcrossDestinationsSurvivesRestart(t *testing.T) {
	d := setupDev(t)
	ids := identity.NewGenerator(d.clk.Now, rand.New(rand.NewSource(61)))
	reg := publishing.Registry{
		devto.Kind:     d.worker.Adapters[devto.Kind],
		ownedblog.Kind: &ownedblog.Adapter{DB: d.db.Runtime, IDs: ids, Clock: d.clk.Now, BaseURL: "https://blog.test"},
	}
	d.pub = app.NewPublishingService(d.db.Runtime, ids, d.clk.Now, reg)
	d.worker = app.NewPublishingWorker(d.db.Runtime, ids, d.clk.Now, reg, "before-restart")
	d.worker.Jitter = func() float64 { return 1 }
	blog, err := d.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "r", Kind: ownedblog.Kind, AccountID: "second"})
	if err != nil {
		t.Fatal(err)
	}
	asset, r1, _ := d.devRevs(t, "m6-partial")
	onDev := d.bind(t, asset)
	devDest := d.dest
	d.dest = blog
	onBlog := d.bind(t, asset)
	d.dest = devDest

	d.dev.faults = []string{"500commit"} // DEV stores the article, then errors
	d.must(t, onDev.ID, publishing.OpCreate, &r1, "m6-part-dev")
	d.must(t, onBlog.ID, publishing.OpCreate, &r1, "m6-part-blog")
	d.runAll(t)
	if s := d.pubState(t, onBlog.ID); s.Status != publishing.StatusPublished {
		t.Fatalf("blog: %+v", s)
	}
	if s := d.pubState(t, onDev.ID); s.Status != publishing.StatusUnknown {
		t.Fatalf("dev: %+v", s)
	}

	d.worker = app.NewPublishingWorker(d.db.Runtime, ids, d.clk.Now, reg, "after-restart")
	d.step(t)
	if s := d.pubState(t, onDev.ID); s.Status != publishing.StatusPublished {
		t.Fatalf("dev after restart: %+v", s)
	}
	// Re-sending the same requests creates nothing new.
	for _, x := range []struct {
		pub identity.ID
		key string
	}{{onDev.ID, "m6-part-dev"}, {onBlog.ID, "m6-part-blog"}} {
		if r, err := d.enqueue(x.pub, publishing.OpCreate, &r1, x.key); err != nil || !r.Replayed {
			t.Fatalf("replay: %v %+v", err, r)
		}
	}
	if n := d.blogPosts(t); d.dev.posts != 1 || len(d.dev.articles) != 1 || n != 1 {
		t.Fatalf("duplicates: dev posts=%d blog=%d", d.dev.posts, n)
	}
}

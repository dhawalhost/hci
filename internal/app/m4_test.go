package app_test

import (
	"context"
	"errors"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/uow"
)

// faultAdapter decorates the real owned-blog adapter with scripted failures.
// Faults apply AFTER the inner call where "after" is true, so the remote has
// really changed while the worker sees an error (the dangerous case).
type faultAdapter struct {
	publishing.Adapter
	mu          sync.Mutex
	createErr   []error // consumed one per Create call; nil entry = pass through
	createAfter bool
	updateErr   []error
	getErr      []error
	findErr     []error
	noDedupe    bool
	creates     int32
}

func pop(mu *sync.Mutex, q *[]error) (error, bool) {
	mu.Lock()
	defer mu.Unlock()
	if len(*q) == 0 {
		return nil, false
	}
	e := (*q)[0]
	*q = (*q)[1:]
	return e, true
}

func (f *faultAdapter) Capabilities(ctx context.Context) (publishing.Capabilities, error) {
	c, err := f.Adapter.Capabilities(ctx)
	if f.noDedupe {
		c.IdempotencyReference = false
	}
	return c, err
}

func (f *faultAdapter) Create(ctx context.Context, r publishing.PublishRequest) (publishing.RemotePublication, error) {
	atomic.AddInt32(&f.creates, 1)
	e, ok := pop(&f.mu, &f.createErr)
	if ok && e != nil && !f.createAfter {
		return publishing.RemotePublication{}, e
	}
	rp, err := f.Adapter.Create(ctx, r)
	if ok && e != nil && f.createAfter {
		return publishing.RemotePublication{}, e
	}
	return rp, err
}

func (f *faultAdapter) Update(ctx context.Context, r publishing.PublishRequest) (publishing.RemotePublication, error) {
	if e, ok := pop(&f.mu, &f.updateErr); ok && e != nil {
		return publishing.RemotePublication{}, e
	}
	return f.Adapter.Update(ctx, r)
}

func (f *faultAdapter) Get(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	if e, ok := pop(&f.mu, &f.getErr); ok && e != nil {
		return publishing.RemotePublication{}, e
	}
	return f.Adapter.Get(ctx, t, id)
}

func (f *faultAdapter) FindByIdempotencyReference(ctx context.Context, t publishing.Target, ref string) (publishing.RemotePublication, bool, error) {
	if e, ok := pop(&f.mu, &f.findErr); ok && e != nil {
		return publishing.RemotePublication{}, false, e
	}
	return f.Adapter.FindByIdempotencyReference(ctx, t, ref)
}

type penv struct {
	env
	pub    *publishing.Service
	worker *publishing.Worker
	fault  *faultAdapter
	dest   publishing.Destination
}

func setupPub(t *testing.T) penv {
	t.Helper()
	e := setup(t)
	ids := identity.NewGenerator(e.clk.Now, rand.New(rand.NewSource(7)))
	real := &ownedblog.Adapter{DB: e.db.Runtime, IDs: ids, Clock: e.clk.Now, BaseURL: "https://blog.test"}
	f := &faultAdapter{Adapter: real}
	reg := publishing.Registry{ownedblog.Kind: f}
	p := penv{env: e, fault: f}
	p.pub = app.NewPublishingService(e.db.Runtime, ids, e.clk.Now, reg)
	p.worker = app.NewPublishingWorker(e.db.Runtime, ids, e.clk.Now, reg, "w1")
	p.worker.Jitter = func() float64 { return 1 }
	d, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: identity.MustParse(wsA),
		Actor: publishing.Actor{Type: "user", ID: "alice"}, RequestID: "r", Kind: ownedblog.Kind, AccountID: "main"})
	if err != nil {
		t.Fatal(err)
	}
	p.dest = d
	return p
}

var alice = publishing.Actor{Type: "user", ID: "alice"}

func (p penv) bind(t *testing.T, asset identity.ID) publishing.Publication {
	t.Helper()
	pub, err := p.pub.CreatePublication(ctx, publishing.CreatePublicationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "r", AssetID: asset, DestinationID: p.dest.ID})
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func (p penv) enqueue(pubID identity.ID, typ publishing.OperationType, rev *identity.ID, key string) (publishing.EnqueueResult, error) {
	return p.pub.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice, RequestID: "r",
		IdempotencyKey: key, PublicationID: pubID, Type: typ, DesiredRevisionID: rev})
}

func (p penv) must(t *testing.T, pubID identity.ID, typ publishing.OperationType, rev *identity.ID, key string) publishing.Operation {
	t.Helper()
	r, err := p.enqueue(pubID, typ, rev, key)
	if err != nil {
		t.Fatalf("enqueue %s: %v", typ, err)
	}
	return r.Operation
}

func (p penv) runAll(t *testing.T) {
	t.Helper()
	for i := 0; i < 20; i++ {
		did, err := p.worker.RunOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !did {
			return
		}
	}
	t.Fatal("worker did not go idle")
}

func (p penv) pubState(t *testing.T, id identity.ID) publishing.Publication {
	t.Helper()
	x, err := p.pub.GetPublication(ctx, identity.MustParse(wsA), id)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func (p penv) opState(t *testing.T, id identity.ID) publishing.Operation {
	t.Helper()
	o, err := p.pub.GetOperation(ctx, identity.MustParse(wsA), id)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func (p penv) blogPosts(t *testing.T) int {
	return count(t, p.env, `SELECT count(*) FROM owned_blog_posts`)
}

// assetWithRevs makes an asset with two revisions; returns asset, r1, r2.
func (p penv) assetWithRevs(t *testing.T, slug string) (identity.ID, identity.ID, identity.ID) {
	t.Helper()
	res := p.newAsset(t, wsA, slug)
	r1 := res.Revision.ID
	r2, err := p.propose(wsA, res.Asset.ID, r1, nil, false, "second version", "upd-"+slug)
	if err != nil {
		t.Fatal(err)
	}
	return res.Asset.ID, r1, r2.Revision.ID
}

func TestPublishCreateThenUpdateDeliversOnlyAfterVerification(t *testing.T) {
	p := setupPub(t)
	asset, r1, r2 := p.assetWithRevs(t, "hello-world")
	pub := p.bind(t, asset)
	if pub.Status != publishing.StatusNotPublished {
		t.Fatal(pub.Status)
	}
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "pub-create-1")
	// Before the worker runs nothing is delivered.
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusPublishing || s.DeliveredRevisionID != nil {
		t.Fatalf("pre-worker: %+v", s)
	}
	p.runAll(t)
	s := p.pubState(t, pub.ID)
	if s.Status != publishing.StatusPublished || s.DeliveredRevisionID == nil || *s.DeliveredRevisionID != r1 ||
		s.RemoteContentID == "" || s.RemoteVersionToken != "1" || s.LastVerifiedAt == nil ||
		s.RemoteURL != "https://blog.test/posts/hello-world" {
		t.Fatalf("after create: %+v", s)
	}
	if o := p.opState(t, op.ID); o.Status != publishing.OpSucceeded || o.AttemptCount != 1 {
		t.Fatalf("op: %+v", o)
	}
	// Update to r2.
	p.must(t, pub.ID, publishing.OpUpdate, &r2, "pub-update-1")
	p.runAll(t)
	s = p.pubState(t, pub.ID)
	if *s.DeliveredRevisionID != r2 || s.RemoteVersionToken != "2" || s.Status != publishing.StatusPublished {
		t.Fatalf("after update: %+v", s)
	}
	if p.blogPosts(t) != 1 {
		t.Fatal("update must not duplicate the post")
	}
	// Outbox + audit evidence.
	if count(t, p.env, `SELECT count(*) FROM outbox_events WHERE event_type='publication.delivered'`) != 2 {
		t.Fatal("expected two delivered events")
	}
	if count(t, p.env, `SELECT count(*) FROM audit_events WHERE action='publication.delivered'`) != 2 {
		t.Fatal("expected two delivered audit rows")
	}
	// Delete.
	p.must(t, pub.ID, publishing.OpDelete, nil, "pub-delete-1")
	p.runAll(t)
	s = p.pubState(t, pub.ID)
	if s.Status != publishing.StatusNotPublished || s.RemoteContentID != "" || s.DeliveredRevisionID != nil {
		t.Fatalf("after delete: %+v", s)
	}
	// Re-publish is allowed after unpublish (new post, slug freed).
	p.must(t, pub.ID, publishing.OpCreate, &r2, "pub-create-2")
	p.runAll(t)
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusPublished {
		t.Fatalf("republish: %+v", s)
	}
}

func TestEnqueueIdempotencyAndSingleActiveOperation(t *testing.T) {
	p := setupPub(t)
	asset, r1, r2 := p.assetWithRevs(t, "idem")
	pub := p.bind(t, asset)
	if _, err := p.pub.CreatePublication(ctx, publishing.CreatePublicationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "r", AssetID: asset, DestinationID: p.dest.ID}); !errors.Is(err, publishing.ErrPublicationExists) {
		t.Fatalf("duplicate publication: %v", err)
	}
	a := p.must(t, pub.ID, publishing.OpCreate, &r1, "same-key-1")
	again, err := p.enqueue(pub.ID, publishing.OpCreate, &r1, "same-key-1")
	if err != nil || !again.Replayed || again.Operation.ID != a.ID {
		t.Fatalf("replay: %+v %v", again, err)
	}
	if _, err := p.enqueue(pub.ID, publishing.OpCreate, &r2, "same-key-1"); !errors.Is(err, idempotency.ErrKeyReused) {
		t.Fatalf("different payload same key: %v", err)
	}
	var inprog *publishing.OperationInProgressError
	if _, err := p.enqueue(pub.ID, publishing.OpCreate, &r1, "other-key-22"); !errors.As(err, &inprog) || inprog.OperationID != a.ID {
		t.Fatalf("second active op: %v", err)
	}
	if n := count(t, p.env, `SELECT count(*) FROM publication_operations`); n != 1 {
		t.Fatalf("operations %d", n)
	}
	// Replay stays valid after the operation completed.
	p.runAll(t)
	if r, err := p.enqueue(pub.ID, publishing.OpCreate, &r1, "same-key-1"); err != nil || !r.Replayed {
		t.Fatalf("replay after completion: %v", err)
	}
	// State validation.
	if _, err := p.enqueue(pub.ID, publishing.OpCreate, &r1, "create-again1"); !errors.Is(err, publishing.ErrStateInvalid) {
		t.Fatalf("create on published: %v", err)
	}
	if _, err := p.enqueue(pub.ID, publishing.OpUpdate, nil, "update-nil-rev"); err == nil {
		t.Fatal("update must require desired_revision_id")
	}
	// Revision from another asset is rejected.
	other := p.newAsset(t, wsA, "other-asset")
	if _, err := p.enqueue(pub.ID, publishing.OpUpdate, &other.Revision.ID, "update-foreign"); err == nil {
		t.Fatal("foreign revision accepted")
	}
	// Short keys are rejected.
	if _, err := p.enqueue(pub.ID, publishing.OpDelete, nil, "x"); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestConcurrentEnqueueYieldsOneActiveOperation(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "race")
	pub := p.bind(t, asset)
	var wg sync.WaitGroup
	var ok, inprog int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := p.enqueue(pub.ID, publishing.OpCreate, &r1, "race-key-"+string(rune('a'+i)))
			var ip *publishing.OperationInProgressError
			switch {
			case err == nil:
				atomic.AddInt32(&ok, 1)
			case errors.As(err, &ip):
				atomic.AddInt32(&inprog, 1)
			default:
				t.Errorf("unexpected: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok != 1 || inprog != 7 {
		t.Fatalf("ok=%d inprog=%d", ok, inprog)
	}
}

func TestConcurrentWorkersNeverDoubleClaim(t *testing.T) {
	p := setupPub(t)
	ids := identity.NewGenerator(p.clk.Now, rand.New(rand.NewSource(11)))
	reg := publishing.Registry{ownedblog.Kind: p.fault}
	for i := 0; i < 6; i++ {
		asset, r1, _ := p.assetWithRevs(t, "w-"+string(rune('a'+i)))
		pub := p.bind(t, asset)
		p.must(t, pub.ID, publishing.OpCreate, &r1, "wk-create-"+string(rune('a'+i)))
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		w := app.NewPublishingWorker(p.db.Runtime, ids, p.clk.Now, reg, "wk"+string(rune('0'+i)))
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				did, err := w.RunOnce(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				if !did {
					return
				}
			}
		}()
	}
	wg.Wait()
	if p.blogPosts(t) != 6 || atomic.LoadInt32(&p.fault.creates) != 6 {
		t.Fatalf("posts=%d creates=%d", p.blogPosts(t), p.fault.creates)
	}
	if count(t, p.env, `SELECT count(*) FROM publication_operations WHERE status='succeeded' AND attempt_count=1`) != 6 {
		t.Fatal("each op must succeed on exactly one attempt")
	}
}

func TestRetryableBackoffRateLimitAndAuthPause(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "retry")
	pub := p.bind(t, asset)
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "retry-create")
	p.fault.createErr = []error{
		publishing.NewAdapterError(publishing.ClassRetryable, "http_503", "unavailable"),
		&publishing.AdapterError{Class: publishing.ClassRateLimited, Code: "http_429", Message: "slow down", RetryAfter: 90 * time.Second},
		publishing.NewAdapterError(publishing.ClassAuth, "http_401", "token rejected"),
	}
	step := func(wantStatus publishing.OperationStatus, wantCode string, wantWait time.Duration) {
		t.Helper()
		did, err := p.worker.RunOnce(ctx)
		if err != nil || !did {
			t.Fatalf("run: %v %v", did, err)
		}
		o := p.opState(t, op.ID)
		if o.Status != wantStatus || o.LastErrorCode != wantCode {
			t.Fatalf("got %s/%s want %s/%s", o.Status, o.LastErrorCode, wantStatus, wantCode)
		}
		if wantWait > 0 {
			if got := o.NextAttemptAt.Sub(p.clk.Now()); got != wantWait {
				t.Fatalf("wait %v want %v", got, wantWait)
			}
			// Not due yet: nothing is claimed.
			if did, _ := p.worker.RunOnce(ctx); did {
				t.Fatal("claimed before next_attempt_at")
			}
			p.clk.Advance(wantWait)
		}
	}
	step(publishing.OpRetryWait, "http_503", 2*time.Second)  // base, jitter=1
	step(publishing.OpRetryWait, "http_429", 90*time.Second) // honours Retry-After
	step(publishing.OpRetryWait, "credentials_expired", 15*time.Minute)
	// Publication is not marked delivered or failed during retries.
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusPublishing || s.DeliveredRevisionID != nil {
		t.Fatalf("pub: %+v", s)
	}
	p.runAll(t)
	if o := p.opState(t, op.ID); o.Status != publishing.OpSucceeded || o.AttemptCount != 4 {
		t.Fatalf("final: %+v", o)
	}
	if p.blogPosts(t) != 1 {
		t.Fatal("exactly one post expected")
	}
}

func TestTerminalFailureAndMaxAttempts(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "terminal")
	pub := p.bind(t, asset)
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "term-create-1")
	p.fault.createErr = []error{publishing.NewAdapterError(publishing.ClassTerminal, "validation", "bad")}
	p.runAll(t)
	if o := p.opState(t, op.ID); o.Status != publishing.OpFailedTerminal || o.LastErrorCode != "validation" {
		t.Fatalf("%+v", o)
	}
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusFailed {
		t.Fatalf("pub %s", s.Status)
	}
	// Failed publications can be retried with a new operation.
	op2 := p.must(t, pub.ID, publishing.OpCreate, &r1, "term-create-2")
	p.worker.MaxAttempts = 2
	p.fault.createErr = []error{
		publishing.NewAdapterError(publishing.ClassRetryable, "http_500", "x"),
		publishing.NewAdapterError(publishing.ClassRetryable, "http_500", "x"),
	}
	for i := 0; i < 5; i++ {
		_, _ = p.worker.RunOnce(ctx)
		p.clk.Advance(time.Hour)
	}
	if o := p.opState(t, op2.ID); o.Status != publishing.OpFailedTerminal || o.LastErrorCode != "max_attempts_exceeded" {
		t.Fatalf("%+v", o)
	}
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusFailed {
		t.Fatalf("pub %s", s.Status)
	}
}

// Acceptance E: remote committed the create but the response was lost.
func TestAmbiguousCreateReconcilesWithoutDuplicate(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "ambiguous")
	pub := p.bind(t, asset)
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "amb-create-1")
	p.fault.createAfter = true
	p.fault.createErr = []error{errors.New("connection reset by peer")} // unclassified => ambiguous
	did, err := p.worker.RunOnce(ctx)
	if err != nil || !did {
		t.Fatal(err)
	}
	if o := p.opState(t, op.ID); o.Status != publishing.OpNeedsReconcile {
		t.Fatalf("op %+v", o)
	}
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusUnknown || s.DeliveredRevisionID != nil || s.RemoteContentID != "" {
		t.Fatalf("pub must be unknown and undelivered: %+v", s)
	}
	if p.blogPosts(t) != 1 {
		t.Fatal("remote has the post")
	}
	p.clk.Advance(time.Minute)
	p.runAll(t)
	s := p.pubState(t, pub.ID)
	if s.Status != publishing.StatusPublished || s.DeliveredRevisionID == nil || *s.DeliveredRevisionID != r1 || s.RemoteContentID == "" {
		t.Fatalf("after reconcile: %+v", s)
	}
	if p.blogPosts(t) != 1 || atomic.LoadInt32(&p.fault.creates) != 1 {
		t.Fatalf("duplicate create: posts=%d creates=%d", p.blogPosts(t), p.fault.creates)
	}
	if o := p.opState(t, op.ID); o.Status != publishing.OpSucceeded || o.AttemptCount != 2 {
		t.Fatalf("%+v", o)
	}
}

func TestAmbiguousCreateThatNeverLandedIsResent(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "never-landed")
	pub := p.bind(t, asset)
	p.must(t, pub.ID, publishing.OpCreate, &r1, "nl-create-01")
	p.fault.createErr = []error{publishing.NewAdapterError(publishing.ClassAmbiguous, "timeout", "no response")}
	_, _ = p.worker.RunOnce(ctx)
	p.clk.Advance(time.Minute)
	p.runAll(t)
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusPublished {
		t.Fatalf("%+v", s)
	}
	if p.blogPosts(t) != 1 || atomic.LoadInt32(&p.fault.creates) != 2 {
		t.Fatalf("posts=%d creates=%d", p.blogPosts(t), p.fault.creates)
	}
}

func TestAmbiguousCreateWithoutDedupeNeedsManualRecovery(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "no-dedupe")
	// Re-register capabilities without idempotency reference.
	p.fault.noDedupe = true
	d, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "r", Kind: ownedblog.Kind, AccountID: "second"})
	if err != nil {
		t.Fatal(err)
	}
	p.dest = d
	pub := p.bind(t, asset)
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "nd-create-01")
	p.fault.createAfter = true
	p.fault.createErr = []error{errors.New("eof")}
	_, _ = p.worker.RunOnce(ctx)
	p.clk.Advance(time.Minute)
	p.runAll(t)
	o := p.opState(t, op.ID)
	if o.Status != publishing.OpFailedTerminal || o.LastErrorCode != "reconciliation_unsupported" {
		t.Fatalf("%+v", o)
	}
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusUnknown {
		t.Fatalf("pub %s", s.Status)
	}
	if atomic.LoadInt32(&p.fault.creates) != 1 {
		t.Fatal("must not resend when the earlier attempt cannot be ruled out")
	}
}

func TestLeaseExpiryReclaimAndFencing(t *testing.T) {
	p := setupPub(t)
	ids := identity.NewGenerator(p.clk.Now, rand.New(rand.NewSource(21)))
	asset, r1, _ := p.assetWithRevs(t, "lease")
	pub := p.bind(t, asset)
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "lease-create1")
	// Worker A claims the operation and "crashes" (we simulate by claiming directly).
	store := p.worker.Store
	var c publishing.Claimed
	err := p.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		var e error
		var ok bool
		c, ok, e = store.ClaimOperation(ctx, tx, p.clk.Now(), "dead-worker", 2*time.Minute)
		if !ok {
			t.Fatal("not claimed")
		}
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	// While the lease is live, nobody else gets it.
	if did, _ := p.worker.RunOnce(ctx); did {
		t.Fatal("claimed a live lease")
	}
	p.clk.Advance(3 * time.Minute)
	reg := publishing.Registry{ownedblog.Kind: p.fault}
	w2 := app.NewPublishingWorker(p.db.Runtime, ids, p.clk.Now, reg, "w2")
	if did, err := w2.RunOnce(ctx); err != nil || !did {
		t.Fatalf("reclaim: %v %v", did, err)
	}
	o := p.opState(t, op.ID)
	if o.Status != publishing.OpSucceeded || o.AttemptCount != 2 {
		t.Fatalf("%+v", o)
	}
	// The dead worker wakes up and tries to record a (stale) result: rejected.
	stale := c.Operation
	stale.Status = publishing.OpFailedTerminal
	err = p.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		return store.UpdateOperationFenced(ctx, tx, stale)
	})
	if !errors.Is(err, publishing.ErrLeaseLost) {
		t.Fatalf("stale write: %v", err)
	}
	if p.blogPosts(t) != 1 {
		t.Fatal("duplicate post after reclaim")
	}
}

func TestVerifyUnavailableDoesNotResend(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "verify-down")
	pub := p.bind(t, asset)
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "vd-create-001")
	p.fault.getErr = []error{publishing.NewAdapterError(publishing.ClassRetryable, "http_503", "read failed")}
	_, _ = p.worker.RunOnce(ctx)
	o := p.opState(t, op.ID)
	if o.Status != publishing.OpNeedsReconcile || o.LastErrorCode != "verify_unavailable" {
		t.Fatalf("%+v", o)
	}
	if s := p.pubState(t, pub.ID); s.DeliveredRevisionID != nil {
		t.Fatal("delivered advanced without verification")
	}
	p.clk.Advance(time.Minute)
	p.runAll(t)
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusPublished || p.blogPosts(t) != 1 || p.fault.creates != 1 {
		t.Fatalf("%+v posts=%d creates=%d", s, p.blogPosts(t), p.fault.creates)
	}
}

func TestVerificationMismatchFailsAndKeepsDeliveredRevision(t *testing.T) {
	p := setupPub(t)
	asset, r1, r2 := p.assetWithRevs(t, "mismatch")
	pub := p.bind(t, asset)
	p.must(t, pub.ID, publishing.OpCreate, &r1, "mm-create-001")
	p.runAll(t)
	// A tampering adapter: Update succeeds but the remote then differs from r2.
	p.must(t, pub.ID, publishing.OpUpdate, &r2, "mm-update-001")
	tamper := &tamperAdapter{Adapter: p.fault, db: p.db}
	ids := identity.NewGenerator(p.clk.Now, rand.New(rand.NewSource(31)))
	w := app.NewPublishingWorker(p.db.Runtime, ids, p.clk.Now, publishing.Registry{ownedblog.Kind: tamper}, "wt")
	if did, err := w.RunOnce(ctx); err != nil || !did {
		t.Fatal(err)
	}
	s := p.pubState(t, pub.ID)
	if s.Status != publishing.StatusOutOfSync || s.DeliveredRevisionID == nil || *s.DeliveredRevisionID != r1 {
		t.Fatalf("%+v", s)
	}
	if !strings.Contains(string(s.LastObservation), "verification_failed") {
		t.Fatalf("observation: %s", s.LastObservation)
	}
	if count(t, p.env, `SELECT count(*) FROM outbox_events WHERE event_type='publication.verification_failed'`) != 1 {
		t.Fatal("missing verification_failed event")
	}
}

type tamperAdapter struct {
	publishing.Adapter
	db interface{}
}

func (a *tamperAdapter) Update(ctx context.Context, r publishing.PublishRequest) (publishing.RemotePublication, error) {
	rp, err := a.Adapter.Update(ctx, r)
	rp.ContentHash = "x"
	return rp, err
}

func (a *tamperAdapter) Get(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	rp, err := a.Adapter.Get(ctx, t, id)
	rp.ContentHash = "tampered"
	return rp, err
}

// Acceptance D: remote edited out of band; reconcile detects it, history untouched.
func TestReconcileDetectsOutOfBandEditAndMissingRemote(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "drift")
	pub := p.bind(t, asset)
	p.must(t, pub.ID, publishing.OpCreate, &r1, "dr-create-001")
	p.runAll(t)
	revBefore := count(t, p.env, `SELECT count(*) FROM content_revisions`)

	// In-sync reconcile keeps it published and refreshes last_verified_at.
	p.clk.Advance(time.Hour)
	p.must(t, pub.ID, publishing.OpReconcile, nil, "dr-recon-0001")
	p.runAll(t)
	s := p.pubState(t, pub.ID)
	if s.Status != publishing.StatusPublished || !s.LastVerifiedAt.Equal(p.clk.Now()) {
		t.Fatalf("%+v", s)
	}

	// Out-of-band edit straight into the blog table.
	if _, err := p.db.Owner.Exec(ctx, `UPDATE owned_blog_posts SET html='<p>defaced</p>', version=version+1`); err != nil {
		t.Fatal(err)
	}
	p.must(t, pub.ID, publishing.OpReconcile, nil, "dr-recon-0002")
	p.runAll(t)
	s = p.pubState(t, pub.ID)
	if s.Status != publishing.StatusOutOfSync || len(s.LastObservation) == 0 || *s.DeliveredRevisionID != r1 {
		t.Fatalf("%+v", s)
	}
	if count(t, p.env, `SELECT count(*) FROM outbox_events WHERE event_type='publication.out_of_sync'`) != 1 {
		t.Fatal("missing out_of_sync event")
	}
	if count(t, p.env, `SELECT count(*) FROM content_revisions`) != revBefore {
		t.Fatal("remote edits must not create revisions")
	}
	// A normal update is refused as remote_changed unless overwrite is explicit.
	_, r2 := func() (int, identity.ID) {
		rr, err := p.propose(wsA, asset, r1, nil, false, "after drift", "drift-next")
		if err != nil {
			t.Fatal(err)
		}
		return 0, rr.Revision.ID
	}()
	up := p.must(t, pub.ID, publishing.OpUpdate, &r2, "dr-update-001")
	p.runAll(t)
	if o := p.opState(t, up.ID); o.Status != publishing.OpFailedTerminal || o.LastErrorCode != "remote_changed" {
		t.Fatalf("%+v", o)
	}
	ow, err := p.pub.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice, RequestID: "r",
		IdempotencyKey: "dr-update-002", PublicationID: pub.ID, Type: publishing.OpUpdate, DesiredRevisionID: &r2, OverwriteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	p.runAll(t)
	if o := p.opState(t, ow.Operation.ID); o.Status != publishing.OpSucceeded {
		t.Fatalf("%+v", o)
	}
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusPublished || *s.DeliveredRevisionID != r2 {
		t.Fatalf("%+v", s)
	}
	// Remote removed entirely.
	if _, err := p.db.Owner.Exec(ctx, `UPDATE owned_blog_posts SET removed_at=now()`); err != nil {
		t.Fatal(err)
	}
	p.must(t, pub.ID, publishing.OpReconcile, nil, "dr-recon-0003")
	p.runAll(t)
	s = p.pubState(t, pub.ID)
	if s.Status != publishing.StatusOutOfSync || !strings.Contains(string(s.LastObservation), "remote_missing") {
		t.Fatalf("%+v", s)
	}
}

func TestOutboxDrainAtLeastOnce(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "outbox")
	pub := p.bind(t, asset)
	p.must(t, pub.ID, publishing.OpCreate, &r1, "ob-create-001")
	p.runAll(t)
	total := count(t, p.env, `SELECT count(*) FROM outbox_events`)
	if total < 2 {
		t.Fatalf("outbox %d", total)
	}
	// Failing sink: nothing is marked processed, events are deferred.
	n, err := p.worker.DrainOutbox(ctx, func(context.Context, publishing.OutboxEvent) error { return errors.New("down") }, 100)
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if count(t, p.env, `SELECT count(*) FROM outbox_events WHERE processed_at IS NULL`) != total {
		t.Fatal("events processed despite sink failure")
	}
	// Not due yet.
	if n, _ := p.worker.DrainOutbox(ctx, func(context.Context, publishing.OutboxEvent) error { return nil }, 100); n != 0 {
		t.Fatalf("drained deferred events early: %d", n)
	}
	p.clk.Advance(time.Hour)
	var seen []string
	n, err = p.worker.DrainOutbox(ctx, func(_ context.Context, e publishing.OutboxEvent) error { seen = append(seen, e.EventType); return nil }, 100)
	if err != nil || n != total || len(seen) != total {
		t.Fatalf("n=%d seen=%v err=%v", n, seen, err)
	}
	if n, _ := p.worker.DrainOutbox(ctx, func(context.Context, publishing.OutboxEvent) error { return nil }, 100); n != 0 {
		t.Fatal("processed events delivered twice")
	}
}

func TestEnqueueIsAtomicWithAudit(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "atomic")
	pub := p.bind(t, asset)
	ids := identity.NewGenerator(p.clk.Now, rand.New(rand.NewSource(41)))
	svc := app.NewPublishingService(p.db.Runtime, ids, p.clk.Now, publishing.Registry{ownedblog.Kind: p.fault})
	svc.Audit = failingAudit{failOn: "publication.operation_enqueued"}
	_, err := svc.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice, RequestID: "r",
		IdempotencyKey: "atomic-key-01", PublicationID: pub.ID, Type: publishing.OpCreate, DesiredRevisionID: &r1})
	if err == nil {
		t.Fatal("expected audit failure")
	}
	if count(t, p.env, `SELECT count(*) FROM publication_operations`) != 0 || count(t, p.env, `SELECT count(*) FROM outbox_events WHERE event_type LIKE 'publication.%'`) != 0 {
		t.Fatal("partial state leaked")
	}
	if s := p.pubState(t, pub.ID); s.Status != publishing.StatusNotPublished {
		t.Fatalf("publication status leaked: %s", s.Status)
	}
}

func TestPublishingTenantIsolation(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "tenant")
	pub := p.bind(t, asset)
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "tn-create-001")
	b := identity.MustParse(wsB)
	if _, err := p.pub.GetPublication(ctx, b, pub.ID); !errors.Is(err, publishing.ErrPublicationNotFound) {
		t.Fatalf("pub: %v", err)
	}
	if _, err := p.pub.GetOperation(ctx, b, op.ID); !errors.Is(err, publishing.ErrOperationNotFound) {
		t.Fatalf("op: %v", err)
	}
	if _, err := p.pub.CreatePublication(ctx, publishing.CreatePublicationCommand{WorkspaceID: b, Actor: alice, RequestID: "r",
		AssetID: asset, DestinationID: p.dest.ID}); err == nil {
		t.Fatal("cross-tenant publication created")
	}
	ds, err := p.pub.ListDestinations(ctx, b)
	if err != nil || len(ds) != 0 {
		t.Fatalf("%v %v", ds, err)
	}
	if _, err := p.pub.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: b, Actor: alice, RequestID: "r",
		IdempotencyKey: "tn-cross-0001", PublicationID: pub.ID, Type: publishing.OpDelete}); !errors.Is(err, publishing.ErrPublicationNotFound) {
		t.Fatalf("cross-tenant enqueue: %v", err)
	}
	if _, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: b, Actor: alice, RequestID: "r",
		Kind: "nonexistent", AccountID: "x"}); !errors.Is(err, publishing.ErrUnknownKind) {
		t.Fatalf("unknown kind: %v", err)
	}
	if _, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "r", Kind: ownedblog.Kind, AccountID: "main"}); !errors.Is(err, publishing.ErrDestinationExists) {
		t.Fatalf("dup destination: %v", err)
	}
}

func TestPublishingDBGuards(t *testing.T) {
	p := setupPub(t)
	asset, r1, _ := p.assetWithRevs(t, "guards")
	pub := p.bind(t, asset)
	op := p.must(t, pub.ID, publishing.OpCreate, &r1, "gd-create-001")
	p.runAll(t)
	rt := func(q string, args ...any) error {
		conn, err := p.db.Runtime.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		_, err = conn.Exec(ctx, q, args...)
		return err
	}
	for _, q := range []string{
		`DELETE FROM publication_operations`, `DELETE FROM publications`, `DELETE FROM destinations`, `DELETE FROM outbox_events`,
		`UPDATE publication_operations SET desired_revision_id=desired_revision_id WHERE id='` + op.ID.String() + `' AND false`,
		`UPDATE publication_operations SET operation_type='delete' WHERE id='` + op.ID.String() + `'`,
		`UPDATE publication_operations SET status='queued' WHERE id='` + op.ID.String() + `'`, // final status is immutable
		`UPDATE outbox_events SET payload='{}'`,
	} {
		if strings.Contains(q, "AND false") {
			continue
		}
		if err := rt(q); err == nil {
			t.Errorf("runtime role allowed: %s", q)
		}
	}
}

func TestOwnedBlogRendererEscapesEverything(t *testing.T) {
	doc := content.CanonicalDocument{SchemaVersion: 1, Blocks: []content.Block{
		{ID: "1", Type: "heading", Text: "<script>alert(1)</script>", Attributes: []byte(`{"level":2}`)},
		{ID: "2", Type: "paragraph", Text: `a "quote" & <b>bold</b>`},
		{ID: "3", Type: "code", Text: "x := 1 < 2", Attributes: []byte(`{"language":"go\"><script>"}`)},
		{ID: "4", Type: content.BlockUnsupported, Text: "<iframe src=x></iframe>"},
	}}
	out := ownedblog.Render(doc)
	if strings.Contains(out, "<script") || strings.Contains(out, "<iframe") || strings.Contains(out, "<b>") {
		t.Fatalf("unescaped output: %s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;") || !strings.Contains(out, `class="unsupported"`) {
		t.Fatalf("output: %s", out)
	}
}

package publishing

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand"
	"time"

	"github.com/dhawalhost/hci/internal/audit"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// Worker executes publication operations. It claims a lease in one transaction,
// talks to the destination outside any transaction, then records the outcome in
// a fenced transaction (a worker that lost its lease cannot overwrite the result).
//
// Reconciliation rule: whenever an earlier attempt may have reached the remote
// (ambiguous failure, or the worker died holding a lease) the remote is asked
// before anything is sent again; delivered_revision_id advances only on
// verified remote state.
type Worker struct {
	UoW       uow.UnitOfWork
	Store     Store
	Assets    content.AssetRepository
	Revisions content.RevisionRepository
	Audit     audit.Recorder
	Adapters  Registry
	Dynamic   Dynamic // adapters that plugins provide; optional
	IDs       *identity.Generator
	Clock     func() time.Time
	Log       *slog.Logger

	Owner       string
	Lease       time.Duration // how long a claim holds the operation
	CallTimeout time.Duration // per adapter call; must be well below Lease
	MaxAttempts int
	BackoffBase time.Duration
	BackoffCap  time.Duration
	AuthPause   time.Duration
	Jitter      func() float64 // in [0,1)

	// Wake ends the sleep early (a request just queued work). After runs when
	// an operation was processed, so a sender can follow up at once.
	Wake  <-chan struct{}
	After func()
	// Drained runs after outbox events were handed to the sink and that is
	// committed. A sink that woke somebody itself would do so too early: they
	// would look, find nothing, and sleep.
	Drained func()
}

// nextDuer is implemented by stores that can say when the next operation falls
// due. With it a worker can poll rarely and still run scheduled and retried
// operations on time.
type nextDuer interface {
	NextDue(ctx context.Context) (time.Time, bool, error)
}

// DefaultWorker fills production defaults for unset tunables.
func (w *Worker) defaults() {
	if w.Lease == 0 {
		w.Lease = 2 * time.Minute
	}
	if w.CallTimeout == 0 {
		w.CallTimeout = 30 * time.Second
	}
	if w.MaxAttempts == 0 {
		w.MaxAttempts = 8
	}
	if w.BackoffBase == 0 {
		w.BackoffBase = 2 * time.Second
	}
	if w.BackoffCap == 0 {
		w.BackoffCap = 15 * time.Minute
	}
	if w.AuthPause == 0 {
		w.AuthPause = 15 * time.Minute
	}
	if w.Jitter == nil {
		w.Jitter = rand.Float64
	}
	if w.Log == nil {
		w.Log = slog.Default()
	}
	if w.Owner == "" {
		w.Owner = "worker-" + w.IDs.New().String()
	}
}

// RunOnce claims and processes at most one operation. It reports whether one was claimed.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	w.defaults()
	var c Claimed
	var ok bool
	err := w.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		var err error
		c, ok, err = w.Store.ClaimOperation(ctx, tx, w.Clock().UTC(), w.Owner, w.Lease)
		return err
	})
	if err != nil || !ok {
		return false, err
	}
	return true, w.process(ctx, c)
}

const outboxBatch = 100

// Run drains due work, then the outbox, then sleeps, until ctx ends.
func (w *Worker) Run(ctx context.Context, poll time.Duration, sink func(context.Context, OutboxEvent) error) {
	w.defaults()
	for ctx.Err() == nil {
		for {
			did, err := w.RunOnce(ctx)
			if err != nil {
				w.Log.Error("worker: run once", "err", err)
				break
			}
			if !did {
				break
			}
			if w.After != nil {
				w.After()
			}
		}
		if sink != nil {
			for {
				n, err := w.DrainOutbox(ctx, sink, outboxBatch)
				if err != nil {
					w.Log.Error("worker: drain outbox", "err", err)
				}
				if n > 0 && w.Drained != nil {
					w.Drained()
				}
				if n < outboxBatch || ctx.Err() != nil {
					break
				}
			}
		}
		timer := time.NewTimer(w.sleepFor(ctx, poll))
		select {
		case <-ctx.Done():
		case <-w.Wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// sleepFor is poll, shortened to the next due operation when the store knows it.
func (w *Worker) sleepFor(ctx context.Context, poll time.Duration) time.Duration {
	nd, ok := w.Store.(nextDuer)
	if !ok {
		return poll
	}
	due, found, err := nd.NextDue(ctx)
	if err != nil || !found {
		return poll
	}
	if until := due.Sub(w.Clock().UTC()); until < poll {
		return max(until, 0) + 50*time.Millisecond
	}
	return poll
}

// result is the outcome of one attempt, applied atomically by finish.
type result struct {
	status OperationStatus
	next   *time.Time
	code   string
	msg    string
	apply  func(p *Publication, now time.Time)
	events []pubEvent
}

type pubEvent struct {
	action string         // audit action (also the outbox event type)
	md     map[string]any // never content bodies
}

func (w *Worker) backoff(attempt int) time.Duration {
	d := w.BackoffBase
	for i := 1; i < attempt && d < w.BackoffCap; i++ {
		d *= 2
	}
	if d > w.BackoffCap {
		d = w.BackoffCap
	}
	return time.Duration(float64(d) * (0.5 + 0.5*w.Jitter()))
}

func (w *Worker) at(d time.Duration) *time.Time { t := w.Clock().UTC().Add(d); return &t }

func (w *Worker) process(ctx context.Context, c Claimed) error {
	pub, err := w.Store.GetPublication(ctx, nil, c.WorkspaceID, c.PublicationID, false)
	if err != nil {
		return err
	}
	dest, err := w.Store.GetDestination(ctx, nil, c.WorkspaceID, pub.DestinationID)
	if err != nil {
		return err
	}
	rev, err := w.Revisions.Get(ctx, c.WorkspaceID, c.AssetID, c.DesiredRevisionID)
	if err != nil {
		return err
	}
	asset, err := w.Assets.Get(ctx, c.WorkspaceID, c.AssetID)
	if err != nil {
		return err
	}
	ad, ok, lerr := lookup(ctx, w.Adapters, w.Dynamic, c.WorkspaceID, dest.Kind)
	if lerr != nil {
		return lerr // the operation keeps its lease and is found again
	}
	var res result
	switch {
	case !ok:
		res = result{status: OpFailedTerminal, code: "adapter_missing", msg: "no adapter registered for " + dest.Kind}
	default:
		var caps Capabilities
		_ = json.Unmarshal(dest.Capabilities, &caps)
		x := &exec{w: w, c: c, pub: pub, ad: ad, rev: rev, asset: asset, caps: caps,
			target: Target{WorkspaceID: c.WorkspaceID, DestinationID: dest.ID, AccountID: dest.AccountID, ConfigRef: dest.ConfigRef}}
		res = x.run(ctx)
	}
	return w.finish(ctx, c, res)
}

// finish records the attempt outcome. The publication lock orders it against enqueues;
// the fenced operation update rejects a worker that lost its lease.
func (w *Worker) finish(ctx context.Context, c Claimed, res result) error {
	err := w.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := w.Clock().UTC()
		pub, err := w.Store.GetPublication(ctx, tx, c.WorkspaceID, c.PublicationID, true)
		if err != nil {
			return err
		}
		op := c.Operation
		op.Status, op.NextAttemptAt, op.LastErrorCode, op.LastErrorMessage, op.UpdatedAt = res.status, res.next, res.code, res.msg, now
		if res.status == OpSucceeded {
			op.LastErrorCode, op.LastErrorMessage = "", ""
		}
		if err := w.Store.UpdateOperationFenced(ctx, tx, op); err != nil {
			return err
		}
		if res.apply != nil {
			res.apply(&pub, now)
			pub.UpdatedAt = now
			if err := w.Store.UpdatePublication(ctx, tx, pub); err != nil {
				return err
			}
		}
		base := map[string]any{"operation_id": c.ID.String(), "publication_id": pub.ID.String(), "asset_id": pub.AssetID.String(),
			"operation_type": c.Type, "attempt": c.AttemptCount, "operation_status": res.status, "error_code": res.code}
		for _, ev := range res.events {
			md := map[string]any{}
			for k, v := range base {
				md[k] = v
			}
			for k, v := range ev.md {
				md[k] = v
			}
			md["publication_status"] = pub.Status
			b, _ := json.Marshal(md)
			if err := w.Audit.Record(ctx, tx, audit.Event{ID: w.IDs.New(), WorkspaceID: c.WorkspaceID, ActorType: "system", ActorID: w.Owner,
				Action: ev.action, ResourceType: "publication", ResourceID: pub.ID, RequestID: c.RequestID, Metadata: b, CreatedAt: now}); err != nil {
				return err
			}
			if err := w.Store.InsertOutbox(ctx, tx, OutboxEvent{ID: w.IDs.New(), WorkspaceID: c.WorkspaceID, AggregateType: "publication",
				AggregateID: pub.ID, EventType: ev.action, Payload: b, AvailableAt: now, CreatedAt: now}); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, ErrLeaseLost) {
		// Another worker owns this operation now; its reconciliation decides the truth.
		w.Log.Warn("worker: lease lost, discarding result", "operation_id", c.ID.String())
		return nil
	}
	return err
}

// ---- one attempt ---------------------------------------------------------

type exec struct {
	w      *Worker
	c      Claimed
	pub    Publication
	ad     Adapter
	rev    content.Revision
	asset  content.Asset
	caps   Capabilities
	target Target
}

func (x *exec) call(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, x.w.CallTimeout)
}

func (x *exec) run(ctx context.Context) result {
	if x.c.Type == OpReconcile {
		return x.reconcileRemote(ctx)
	}
	if x.c.ReconcileFirst {
		if r, done := x.reconcileAmbiguous(ctx); done {
			return r
		}
	}
	return x.perform(ctx)
}

func (x *exec) request() PublishRequest {
	slug := x.asset.Slug
	if slug == "" {
		slug = x.rev.Document.Metadata.Slug
	}
	// The title belongs to the content, so an edit reaches the destination. The
	// slug stays the asset's, so a post keeps its address.
	title := x.rev.Document.Metadata.Title
	if title == "" {
		title = x.asset.Title
	}
	req := PublishRequest{Target: x.target, AssetID: x.c.AssetID, RemoteID: x.pub.RemoteContentID, OperationRef: x.c.ID.String(),
		Title: title, Slug: slug, Document: x.rev.Document, ContentHash: x.rev.ContentHash,
		CanonicalURL: x.pub.RequestedCanonical, Draft: x.c.Draft}
	if x.c.Type == OpUpdate && !x.c.OverwriteRemote {
		req.ExpectedVersionToken = x.pub.RemoteVersionToken
	}
	return req
}

func (x *exec) perform(ctx context.Context) result {
	cctx, cancel := x.call(ctx)
	defer cancel()
	switch x.c.Type {
	case OpCreate:
		rem, err := x.ad.Create(cctx, x.request())
		if err != nil {
			return x.failure(err, false)
		}
		return x.verify(ctx, rem)
	case OpUpdate:
		rem, err := x.ad.Update(cctx, x.request())
		if err != nil {
			return x.failure(err, false)
		}
		return x.verify(ctx, rem)
	case OpDelete:
		if err := x.ad.Delete(cctx, DeleteRequest{Target: x.target, RemoteID: x.pub.RemoteContentID, OperationRef: x.c.ID.String()}); err != nil {
			return x.failure(err, false)
		}
		return x.verifyGone(ctx)
	}
	return result{status: OpFailedTerminal, code: "unsupported_operation", msg: string(x.c.Type)}
}

// failure classifies an adapter error into the next operation state.
// reconciling=true keeps retries in needs_reconciliation so the remote is asked first.
func (x *exec) failure(err error, reconciling bool) result {
	ae := classify(err)
	retry := func(status OperationStatus, after time.Duration, pubUnknown bool) result {
		if reconciling && status == OpRetryWait {
			status = OpNeedsReconcile
		}
		if x.c.AttemptCount >= x.w.MaxAttempts {
			code := "max_attempts_exceeded"
			if status == OpNeedsReconcile {
				code = "reconciliation_exhausted"
			}
			return result{status: OpFailedTerminal, code: code, msg: ae.Error(), events: []pubEvent{{action: "publication.operation_failed"}},
				apply: func(p *Publication, _ time.Time) {
					if status == OpNeedsReconcile {
						p.Status = StatusUnknown // surfaced for manual recovery
					} else if p.RemoteContentID == "" {
						p.Status = StatusFailed
					}
				}}
		}
		r := result{status: status, next: x.w.at(after), code: ae.Code, msg: ae.Message}
		if pubUnknown {
			r.apply = func(p *Publication, _ time.Time) { p.Status = StatusUnknown }
			r.events = []pubEvent{{action: "publication.status_unknown", md: map[string]any{"reason": ae.Code}}}
		}
		return r
	}
	terminal := func(code string, st PublicationStatus, obs map[string]any) result {
		return result{status: OpFailedTerminal, code: code, msg: ae.Message, events: []pubEvent{{action: "publication.operation_failed", md: obs}},
			apply: func(p *Publication, now time.Time) {
				if st != "" {
					p.Status = st
				}
				if obs != nil {
					o := map[string]any{"observed_at": now.Format(time.RFC3339Nano), "reason": code}
					b, _ := json.Marshal(o)
					p.LastObservation = b
				}
			}}
	}
	switch ae.Class {
	case ClassRetryable:
		return retry(OpRetryWait, x.w.backoff(x.c.AttemptCount), false)
	case ClassRateLimited:
		d := ae.RetryAfter
		if d < time.Second {
			d = time.Second
		}
		return retry(OpRetryWait, d, false)
	case ClassAuth:
		r := retry(OpRetryWait, x.w.AuthPause, false)
		r.code = "credentials_expired"
		return r
	case ClassAmbiguous:
		d := x.w.backoff(x.c.AttemptCount)
		if ae.RetryAfter > d {
			d = ae.RetryAfter // let an in-flight remote write settle before looking for it
		}
		return retry(OpNeedsReconcile, d, true)
	case ClassRemoteChanged:
		return terminal("remote_changed", StatusOutOfSync, map[string]any{"remote_changed": true})
	case ClassNotFound:
		if x.c.Type == OpCreate {
			return terminal(ae.Code, StatusFailed, nil)
		}
		return terminal("remote_missing", StatusOutOfSync, map[string]any{"remote_missing": true})
	case ClassUnsupported:
		return terminal("capability_unsupported", x.createFailedStatus(), nil)
	default:
		return terminal(nonEmpty(ae.Code, "terminal_error"), x.createFailedStatus(), nil)
	}
}

func nonEmpty(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func (x *exec) createFailedStatus() PublicationStatus {
	if x.c.Type == OpCreate {
		return StatusFailed
	}
	return "" // an update/delete failure leaves the live publication as it was
}

// verify is the read-after-write check: delivered_revision advances only if the
// remote, read back, holds exactly the desired content.
func (x *exec) verify(ctx context.Context, rem RemotePublication) result {
	exp, err := x.ad.Fingerprint(x.request())
	if err != nil {
		return x.failure(err, false)
	}
	cctx, cancel := x.call(ctx)
	defer cancel()
	got, err := x.read(cctx, rem.RemoteID, x.c.Draft)
	if err != nil {
		// The write may well have landed; do not resend, reconcile instead.
		r := x.failure(asAmbiguous(err), true)
		if r.status == OpNeedsReconcile {
			r.code = "verify_unavailable"
		}
		return r
	}
	mismatch := ""
	switch {
	case got.ContentHash != exp:
		mismatch = "remote content differs from the desired revision"
	case x.pub.RequestedCanonical != "" && got.CanonicalURL != x.pub.RequestedCanonical:
		mismatch = "remote canonical URL differs from the requested one"
	case x.c.Draft && !got.Draft:
		mismatch = "remote object is public but a draft was requested"
	}
	if mismatch != "" {
		return result{status: OpFailedTerminal, code: "verification_failed", msg: mismatch,
			events: []pubEvent{{action: "publication.verification_failed", md: map[string]any{"expected_content_hash": exp, "remote_content_hash": got.ContentHash}}},
			apply: func(p *Publication, now time.Time) {
				p.RemoteContentID, p.RemoteURL, p.CanonicalURL, p.RemoteVersionToken = got.RemoteID, got.URL, got.CanonicalURL, got.VersionToken
				p.Status = StatusOutOfSync // delivered_revision_id deliberately unchanged
				p.Draft = got.Draft
				b, _ := json.Marshal(map[string]any{"observed_at": now.Format(time.RFC3339Nano), "reason": "verification_failed",
					"expected_content_hash": exp, "remote_content_hash": got.ContentHash, "remote_version_token": got.VersionToken})
				p.LastObservation = b
			}}
	}
	revID := x.rev.ID
	return result{status: OpSucceeded, events: []pubEvent{{action: "publication.delivered", md: map[string]any{
		"revision_id": revID.String(), "content_hash": x.rev.ContentHash, "remote_content_id": got.RemoteID, "remote_version_token": got.VersionToken}}},
		apply: func(p *Publication, now time.Time) {
			p.RemoteContentID, p.RemoteURL, p.CanonicalURL, p.RemoteVersionToken = got.RemoteID, got.URL, got.CanonicalURL, got.VersionToken
			p.DeliveredRevisionID, p.Status, p.LastVerifiedAt, p.LastObservation = &revID, liveStatus(got.Draft), &now, nil
			p.Draft = got.Draft
		}}
}

func liveStatus(draft bool) PublicationStatus {
	if draft {
		return StatusDraft
	}
	return StatusPublished
}

// read fetches the remote object. draft=true also sees objects that are not public.
func (x *exec) read(ctx context.Context, id string, draft bool) (RemotePublication, error) {
	if !draft {
		return x.ad.Get(ctx, x.target, id)
	}
	d, ok := x.ad.(Drafter)
	if !ok {
		return RemotePublication{}, NewAdapterError(ClassUnsupported, "drafts_unsupported", "adapter cannot read drafts")
	}
	return d.GetDraft(ctx, x.target, id)
}

// asAmbiguous downgrades any verify failure to "unknown effect": the write was accepted.
func asAmbiguous(err error) error {
	ae := classify(err)
	if ae.Class == ClassRateLimited || ae.Class == ClassAuth {
		return ae
	}
	return NewAdapterError(ClassAmbiguous, "verify_unavailable", ae.Message)
}

func (x *exec) verifyGone(ctx context.Context) result {
	cctx, cancel := x.call(ctx)
	defer cancel()
	_, err := x.ad.Get(cctx, x.target, x.pub.RemoteContentID)
	if err == nil {
		return result{status: OpFailedTerminal, code: "verification_failed", msg: "remote object still exists after delete",
			events: []pubEvent{{action: "publication.verification_failed", md: map[string]any{"expected": "removed"}}},
			apply:  func(p *Publication, _ time.Time) { p.Status = StatusOutOfSync }}
	}
	if classify(err).Class != ClassNotFound {
		r := x.failure(asAmbiguous(err), true)
		return r
	}
	return x.unpublished()
}

func (x *exec) unpublished() result {
	return result{status: OpSucceeded, events: []pubEvent{{action: "publication.unpublished", md: map[string]any{"remote_content_id": x.pub.RemoteContentID}}},
		apply: func(p *Publication, _ time.Time) {
			p.RemoteContentID, p.RemoteURL, p.CanonicalURL, p.RemoteVersionToken = "", "", "", ""
			p.Draft = false
			p.DeliveredRevisionID, p.Status, p.LastVerifiedAt, p.LastObservation = nil, StatusNotPublished, nil, nil
		}}
}

// reconcileAmbiguous asks the remote whether an earlier attempt landed.
// done=false means "it did not; sending again is safe".
func (x *exec) reconcileAmbiguous(ctx context.Context) (result, bool) {
	cctx, cancel := x.call(ctx)
	defer cancel()
	if x.caps.IdempotencyReference {
		rem, found, err := x.ad.FindByIdempotencyReference(cctx, x.target, x.c.ID.String())
		if err != nil {
			return x.failure(err, true), true
		}
		if found {
			if x.c.Type == OpDelete {
				return x.verifyGone(ctx), true
			}
			return x.verify(ctx, rem), true
		}
	}
	switch x.c.Type {
	case OpCreate:
		if !x.caps.IdempotencyReference {
			// Cannot prove the create did not land: resending could duplicate. Manual recovery.
			return result{status: OpFailedTerminal, code: "reconciliation_unsupported",
				msg:    "destination cannot confirm whether the earlier create landed",
				events: []pubEvent{{action: "publication.operation_failed"}},
				apply:  func(p *Publication, _ time.Time) { p.Status = StatusUnknown }}, true
		}
		return result{}, false
	case OpUpdate:
		got, err := x.read(cctx, x.pub.RemoteContentID, x.pub.Draft)
		if err != nil {
			return x.failure(err, true), true
		}
		if x.c.OverwriteRemote || got.VersionToken == x.pub.RemoteVersionToken {
			return result{}, false // remote still at our baseline: the update did not land
		}
		// Remote moved and it was not our operation (reference lookup said no).
		return x.failure(NewAdapterError(ClassRemoteChanged, "remote_changed", "remote changed since the last verified delivery"), true), true
	case OpDelete:
		_, err := x.ad.Get(cctx, x.target, x.pub.RemoteContentID)
		if err != nil && classify(err).Class == ClassNotFound {
			return x.unpublished(), true
		}
		if err != nil {
			return x.failure(err, true), true
		}
		return result{}, false
	}
	return result{}, false
}

// reconcileRemote (explicit reconcile operation) compares the remote with what was delivered.
func (x *exec) reconcileRemote(ctx context.Context) result {
	cctx, cancel := x.call(ctx)
	defer cancel()
	got, err := x.read(cctx, x.pub.RemoteContentID, x.pub.Draft)
	if err != nil {
		if classify(err).Class == ClassNotFound {
			return result{status: OpSucceeded, events: []pubEvent{{action: "publication.out_of_sync", md: map[string]any{"reason": "remote_missing"}}},
				apply: func(p *Publication, now time.Time) {
					p.Status = StatusOutOfSync
					b, _ := json.Marshal(map[string]any{"observed_at": now.Format(time.RFC3339Nano), "reason": "remote_missing"})
					p.LastObservation = b
				}}
		}
		return x.failure(err, false)
	}
	exp, err := x.ad.Fingerprint(x.request())
	if err != nil {
		return x.failure(err, false)
	}
	switch {
	case x.pub.DeliveredRevisionID == nil:
		return result{status: OpFailedTerminal, code: "nothing_delivered", msg: "publication has no delivered revision to compare with"}
	case got.ContentHash == exp && got.VersionToken == x.pub.RemoteVersionToken && got.Draft == x.pub.Draft &&
		(x.pub.RequestedCanonical == "" || got.CanonicalURL == x.pub.RequestedCanonical):
		was := x.pub.Status
		r := result{status: OpSucceeded, apply: func(p *Publication, now time.Time) {
			p.Status, p.LastVerifiedAt, p.LastObservation = liveStatus(p.Draft), &now, nil
		}}
		if was != liveStatus(x.pub.Draft) {
			r.events = []pubEvent{{action: "publication.verified", md: map[string]any{"previous_status": was}}}
		}
		return r
	default:
		reason := "version_mismatch"
		switch {
		case x.pub.Draft && !got.Draft:
			reason = "published_remotely"
		case got.ContentHash != exp:
			reason = "content_mismatch"
		case x.pub.RequestedCanonical != "" && got.CanonicalURL != x.pub.RequestedCanonical:
			reason = "canonical_url_mismatch"
		}
		return result{status: OpSucceeded, events: []pubEvent{{action: "publication.out_of_sync", md: map[string]any{
			"reason": reason, "expected_content_hash": exp, "remote_content_hash": got.ContentHash, "remote_version_token": got.VersionToken}}},
			apply: func(p *Publication, now time.Time) {
				p.Status = StatusOutOfSync
				b, _ := json.Marshal(map[string]any{"observed_at": now.Format(time.RFC3339Nano), "reason": reason,
					"expected_content_hash": exp, "remote_content_hash": got.ContentHash,
					"expected_version_token": p.RemoteVersionToken, "remote_version_token": got.VersionToken})
				p.LastObservation = b
			}}
	}
}

// ---- outbox --------------------------------------------------------------

// DrainOutbox hands unprocessed events to sink with at-least-once delivery:
// an event is marked processed only after sink succeeds, in the claiming transaction.
func (w *Worker) DrainOutbox(ctx context.Context, sink func(context.Context, OutboxEvent) error, limit int) (int, error) {
	w.defaults()
	n := 0
	err := w.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := w.Clock().UTC()
		evs, err := w.Store.ClaimOutbox(ctx, tx, now, limit)
		if err != nil {
			return err
		}
		for _, e := range evs {
			if serr := sink(ctx, e); serr != nil {
				w.Log.Warn("outbox: sink failed", "event_id", e.ID.String(), "err", serr)
				if err := w.Store.DeferOutbox(ctx, tx, e.ID, now.Add(w.backoff(e.Attempts+1))); err != nil {
					return err
				}
				continue
			}
			if err := w.Store.MarkOutboxProcessed(ctx, tx, e.ID, now); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// Package conformance checks that a destination adapter keeps the promises the
// publishing worker relies on. It runs against any publishing.Adapter, so the
// same checks cover a plugin reached over HTTP, and slice 5's `hci plugin test`
// runs them against a plugin an author is building.
package conformance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// Result is the outcome of one check.
type Result struct {
	Name    string
	Err     error  // nil: passed
	Skipped string // why the check does not apply, when it does not
}

// Failed lists the checks that did not pass.
func Failed(rs []Result) []Result {
	var out []Result
	for _, r := range rs {
		if r.Err != nil {
			out = append(out, r)
		}
	}
	return out
}

type run struct {
	ad   publishing.Adapter
	t    publishing.Target
	caps publishing.Capabilities
	ids  *identity.Generator
	docs int
}

// Run exercises ad. Each check uses its own article and operation reference, so
// a failure in one does not hide the others. Articles it creates are removed
// when the adapter can delete.
func Run(ctx context.Context, ad publishing.Adapter, t publishing.Target) []Result {
	r := &run{ad: ad, t: t, ids: identity.NewSystemGenerator()}
	var out []Result
	add := func(name string, f func(context.Context) (string, error)) {
		skip, err := f(ctx)
		out = append(out, Result{Name: name, Err: err, Skipped: skip})
	}
	add("capabilities are readable", r.capabilities)
	add("fingerprint is stable", r.fingerprint)
	add("create then get reports the fingerprint", r.createGet)
	add("repeating a create does not duplicate", r.idempotentCreate)
	add("find locates what a reference wrote", r.find)
	add("update changes what get reports", r.update)
	add("a stale version is refused", r.conflict)
	add("a draft is hidden from get and found by get_draft", r.draft)
	add("delete removes the article", r.delete)
	add("get of an unknown id says not found", r.unknown)
	return out
}

func (r *run) request(title string) publishing.PublishRequest {
	r.docs++
	doc := content.CanonicalDocument{SchemaVersion: 1, Metadata: content.DocumentMetadata{Title: title},
		Blocks: []content.Block{{ID: "b1", Type: "paragraph", Text: fmt.Sprintf("Conformance article %d", r.docs)}}}
	hash, _ := content.ContentHash(doc, content.CanonicalizationVer)
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return publishing.PublishRequest{Target: r.t, AssetID: r.ids.New(), OperationRef: "conformance-" + hex.EncodeToString(b),
		Title: title, Slug: "conformance-" + hex.EncodeToString(b), Document: doc, ContentHash: hash}
}

func (r *run) cleanup(ctx context.Context, id string) {
	if r.caps.Delete && id != "" {
		_ = r.ad.Delete(ctx, publishing.DeleteRequest{Target: r.t, RemoteID: id, OperationRef: "conformance-cleanup-" + id})
	}
}

func class(err error, want publishing.Class) error {
	var ae *publishing.AdapterError
	if !errors.As(err, &ae) {
		return fmt.Errorf("want a %s error, got %v", want, err)
	}
	if ae.Class != want {
		return fmt.Errorf("want class %s, got %s (%s)", want, ae.Class, ae.Message)
	}
	return nil
}

func (r *run) capabilities(ctx context.Context) (string, error) {
	c, err := r.ad.Capabilities(ctx)
	r.caps = c
	return "", err
}

func (r *run) fingerprint(context.Context) (string, error) {
	req := r.request("Fingerprint")
	a, err := r.ad.Fingerprint(req)
	if err != nil {
		return "", err
	}
	b, err := r.ad.Fingerprint(req)
	if err != nil {
		return "", err
	}
	if a == "" || a != b {
		return "", fmt.Errorf("fingerprint of the same request differs: %q and %q", a, b)
	}
	return "", nil
}

func (r *run) createGet(ctx context.Context) (string, error) {
	req := r.request("Create and get")
	want, err := r.ad.Fingerprint(req)
	if err != nil {
		return "", err
	}
	got, err := r.ad.Create(ctx, req)
	if err != nil {
		return "", err
	}
	defer r.cleanup(ctx, got.RemoteID)
	if got.RemoteID == "" || got.URL == "" {
		return "", errors.New("create must return remote_id and url")
	}
	back, err := r.ad.Get(ctx, r.t, got.RemoteID)
	if err != nil {
		return "", err
	}
	if back.ContentHash != want {
		return "", fmt.Errorf("get reports content_hash %q, fingerprint said %q", back.ContentHash, want)
	}
	return "", nil
}

func (r *run) idempotentCreate(ctx context.Context) (string, error) {
	if !r.caps.IdempotencyReference {
		return "plugin does not claim idempotency_reference", nil
	}
	req := r.request("Idempotent create")
	first, err := r.ad.Create(ctx, req)
	if err != nil {
		return "", err
	}
	defer r.cleanup(ctx, first.RemoteID)
	second, err := r.ad.Create(ctx, req)
	if err != nil {
		return "", err
	}
	if first.RemoteID != second.RemoteID {
		return "", fmt.Errorf("the same operation_ref made two articles: %s and %s", first.RemoteID, second.RemoteID)
	}
	return "", nil
}

func (r *run) find(ctx context.Context) (string, error) {
	if !r.caps.IdempotencyReference {
		return "plugin does not claim idempotency_reference", nil
	}
	req := r.request("Find")
	made, err := r.ad.Create(ctx, req)
	if err != nil {
		return "", err
	}
	defer r.cleanup(ctx, made.RemoteID)
	found, ok, err := r.ad.FindByIdempotencyReference(ctx, r.t, req.OperationRef)
	if err != nil {
		return "", err
	}
	if !ok || found.RemoteID != made.RemoteID {
		return "", errors.New("find did not return the article written with this operation_ref")
	}
	if _, ok, err := r.ad.FindByIdempotencyReference(ctx, r.t, "conformance-never-used"); err != nil || ok {
		return "", fmt.Errorf("find invented an article for an unused reference (found=%v, err=%v)", ok, err)
	}
	return "", nil
}

func (r *run) update(ctx context.Context) (string, error) {
	if !r.caps.Update {
		return "plugin does not claim update", nil
	}
	req := r.request("Update")
	made, err := r.ad.Create(ctx, req)
	if err != nil {
		return "", err
	}
	defer r.cleanup(ctx, made.RemoteID)
	next := r.request("Update, second version")
	next.RemoteID, next.Slug, next.OperationRef = made.RemoteID, req.Slug, req.OperationRef+"-2"
	next.ExpectedVersionToken = made.VersionToken
	want, err := r.ad.Fingerprint(next)
	if err != nil {
		return "", err
	}
	if _, err := r.ad.Update(ctx, next); err != nil {
		return "", err
	}
	back, err := r.ad.Get(ctx, r.t, made.RemoteID)
	if err != nil {
		return "", err
	}
	if back.ContentHash != want {
		return "", fmt.Errorf("after update get reports %q, fingerprint said %q", back.ContentHash, want)
	}
	return "", nil
}

func (r *run) conflict(ctx context.Context) (string, error) {
	if !r.caps.Update || !r.caps.OptimisticConcurrency {
		return "plugin does not claim optimistic_concurrency", nil
	}
	req := r.request("Conflict")
	made, err := r.ad.Create(ctx, req)
	if err != nil {
		return "", err
	}
	defer r.cleanup(ctx, made.RemoteID)
	first := r.request("Conflict, edited")
	first.RemoteID, first.Slug, first.OperationRef, first.ExpectedVersionToken = made.RemoteID, req.Slug, req.OperationRef+"-2", made.VersionToken
	if _, err := r.ad.Update(ctx, first); err != nil {
		return "", err
	}
	stale := r.request("Conflict, stale")
	stale.RemoteID, stale.Slug, stale.OperationRef, stale.ExpectedVersionToken = made.RemoteID, req.Slug, req.OperationRef+"-3", made.VersionToken
	_, err = r.ad.Update(ctx, stale)
	return "", class(err, publishing.ClassRemoteChanged)
}

func (r *run) draft(ctx context.Context) (string, error) {
	d, ok := r.ad.(publishing.Drafter)
	if !r.caps.Draft || !ok {
		return "plugin does not claim draft", nil
	}
	req := r.request("Draft")
	req.Draft = true
	made, err := r.ad.Create(ctx, req)
	if err != nil {
		return "", err
	}
	defer r.cleanup(ctx, made.RemoteID)
	if _, err := r.ad.Get(ctx, r.t, made.RemoteID); class(err, publishing.ClassNotFound) != nil {
		return "", fmt.Errorf("get must not show a draft: %v", err)
	}
	got, err := d.GetDraft(ctx, r.t, made.RemoteID)
	if err != nil {
		return "", err
	}
	if !got.Draft {
		return "", errors.New("get_draft must report draft=true")
	}
	return "", nil
}

func (r *run) delete(ctx context.Context) (string, error) {
	if !r.caps.Delete {
		return "plugin does not claim delete", nil
	}
	req := r.request("Delete")
	made, err := r.ad.Create(ctx, req)
	if err != nil {
		return "", err
	}
	if err := r.ad.Delete(ctx, publishing.DeleteRequest{Target: r.t, RemoteID: made.RemoteID, OperationRef: req.OperationRef + "-del"}); err != nil {
		return "", err
	}
	_, err = r.ad.Get(ctx, r.t, made.RemoteID)
	return "", class(err, publishing.ClassNotFound)
}

func (r *run) unknown(ctx context.Context) (string, error) {
	_, err := r.ad.Get(ctx, r.t, "conformance-no-such-id")
	return "", class(err, publishing.ClassNotFound)
}

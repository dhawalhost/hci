package app_test

import (
	"encoding/json"
	"errors"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/devto"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

const fakeKey = "test-api-key-not-real"

type fakeArticle struct {
	ID        int      `json:"id"`
	Title     string   `json:"title"`
	Body      string   `json:"body_markdown"`
	Published bool     `json:"published"`
	URL       string   `json:"url"`
	Tags      []string `json:"tag_list"`
	Canonical string   `json:"canonical_url"`
}

// fakeDev imitates the parts of the Forem v1 API the adapter uses. faults are
// consumed one per write: "drop" commits then cuts the connection, "500commit"
// commits then fails, "429"/"401"/"422" refuse without committing.
type fakeDev struct {
	mu       sync.Mutex
	articles []*fakeArticle
	faults   []string
	posts    int
	puts     int
}

func (f *fakeDev) next() string {
	if len(f.faults) == 0 {
		return ""
	}
	v := f.faults[0]
	f.faults = f.faults[1:]
	return v
}

func (f *fakeDev) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": msg, "status": code})
	}
	if r.Header.Get("api-key") != fakeKey || r.Header.Get("Accept") != "application/vnd.forem.api-v1+json" {
		fail(401, "unauthorized")
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/articles/me/all" {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		out := []*fakeArticle{}
		for i := (page - 1) * per; i < page*per && i < len(f.articles); i++ {
			out = append(out, f.articles[i])
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	var in struct {
		Article struct {
			Title     *string   `json:"title"`
			Body      *string   `json:"body_markdown"`
			Published bool      `json:"published"`
			Tags      *[]string `json:"tags"`
			Canonical string    `json:"canonical_url"`
		} `json:"article"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	fault := f.next()
	switch fault {
	case "429":
		w.Header().Set("Retry-After", "45")
		fail(429, "Retry later")
		return
	case "401":
		fail(401, "unauthorized")
		return
	case "422":
		fail(422, "Tag list exceed the maximum of 4 tags")
		return
	}
	var a *fakeArticle
	status := 200
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/articles":
		f.posts++
		a = &fakeArticle{ID: 1000 + len(f.articles), URL: "https://dev.to/u/" + strconv.Itoa(len(f.articles))}
		f.articles = append(f.articles, a)
		status = 201
	case r.Method == http.MethodPut:
		f.puts++
		for _, x := range f.articles {
			if "/api/articles/"+strconv.Itoa(x.ID) == r.URL.Path {
				a = x
			}
		}
	}
	if a == nil {
		fail(404, "not found")
		return
	}
	if in.Article.Title != nil {
		a.Title = *in.Article.Title
	}
	if in.Article.Body != nil {
		a.Body = *in.Article.Body
	}
	if in.Article.Tags != nil {
		a.Tags = *in.Article.Tags
	}
	a.Published = in.Article.Published
	if in.Article.Canonical != "" {
		a.Canonical = in.Article.Canonical
	}
	switch fault {
	case "drop":
		panic(http.ErrAbortHandler)
	case "500commit":
		fail(500, "boom")
		return
	}
	w.WriteHeader(status)
	// Real DEV answers writes in the single-article shape, where tag_list is a
	// string. Only the list endpoint returns it as an array.
	_ = json.NewEncoder(w).Encode(map[string]any{"id": a.ID, "title": a.Title, "body_markdown": a.Body,
		"url": a.URL, "canonical_url": a.Canonical, "tag_list": strings.Join(a.Tags, ", "), "tags": a.Tags})
}

type denv struct {
	penv
	dev *fakeDev
}

func setupDev(t *testing.T) denv {
	t.Helper()
	p := setupPub(t)
	dev := &fakeDev{}
	srv := httptest.NewServer(dev)
	t.Cleanup(srv.Close)
	ad := devto.New(srv.URL, secrets.Env{Getenv: func(k string) string {
		if k == "HCI_SECRET_"+wsA+"_DEVTO" {
			return fakeKey
		}
		return ""
	}})
	ad.WriteInterval = 0
	ad.PerPage = 2
	ids := identity.NewGenerator(p.clk.Now, rand.New(rand.NewSource(51)))
	reg := publishing.Registry{devto.Kind: ad}
	p.pub = app.NewPublishingService(p.db.Runtime, ids, p.clk.Now, reg)
	p.worker = app.NewPublishingWorker(p.db.Runtime, ids, p.clk.Now, reg, "dev-worker")
	p.worker.Jitter = func() float64 { return 1 }
	d, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "r", Kind: devto.Kind, AccountID: "u", ConfigRef: "env:DEVTO"})
	if err != nil {
		t.Fatal(err)
	}
	p.dest = d
	return denv{p, dev}
}

// step runs the worker once, far enough ahead that any delayed op is due.
func (d denv) step(t *testing.T) {
	t.Helper()
	d.clk.Advance(time.Hour)
	if did, err := d.worker.RunOnce(ctx); err != nil || !did {
		t.Fatalf("run: %v %v", did, err)
	}
}

func TestDevToPublishUpdateUnpublish(t *testing.T) {
	d := setupDev(t)
	// Two older unrelated articles force pagination (PerPage=2).
	d.dev.articles = []*fakeArticle{{ID: 1, Published: true}, {ID: 2, Published: true}}
	asset, r1, r2 := d.devRevs(t, "dev-flow")
	pub := d.bind(t, asset)
	// A clean write must succeed on the first attempt, without reconciliation.
	create := d.must(t, pub.ID, publishing.OpCreate, &r1, "dv-create-001")
	d.step(t)
	if o := d.opState(t, create.ID); o.Status != publishing.OpSucceeded || o.AttemptCount != 1 {
		t.Fatalf("create: %+v", o)
	}
	s := d.pubState(t, pub.ID)
	if s.Status != publishing.StatusPublished || *s.DeliveredRevisionID != r1 || s.RemoteContentID != "1002" {
		t.Fatalf("%+v", s)
	}
	d.must(t, pub.ID, publishing.OpUpdate, &r2, "dv-update-001")
	d.runAll(t)
	if s = d.pubState(t, pub.ID); *s.DeliveredRevisionID != r2 || !strings.Contains(d.dev.articles[2].Body, "third version") {
		t.Fatalf("%+v body=%q", s, d.dev.articles[2].Body)
	}
	d.must(t, pub.ID, publishing.OpReconcile, nil, "dv-recon-0001")
	d.runAll(t)
	if s = d.pubState(t, pub.ID); s.Status != publishing.StatusPublished {
		t.Fatalf("reconcile of untouched article: %+v", s)
	}
	d.must(t, pub.ID, publishing.OpDelete, nil, "dv-delete-001")
	d.runAll(t)
	if s = d.pubState(t, pub.ID); s.Status != publishing.StatusNotPublished || d.dev.articles[2].Published {
		t.Fatalf("%+v", s)
	}
}

func TestDevToAmbiguousCreateFindsMarkerAndNeverDuplicates(t *testing.T) {
	for _, fault := range []string{"drop", "500commit"} {
		t.Run(fault, func(t *testing.T) {
			d := setupDev(t)
			asset, r1, _ := d.devRevs(t, "dev-amb")
			pub := d.bind(t, asset)
			op := d.must(t, pub.ID, publishing.OpCreate, &r1, "dv-create-amb")
			d.dev.faults = []string{fault}
			d.step(t)
			o := d.opState(t, op.ID)
			if o.Status != publishing.OpNeedsReconcile || o.NextAttemptAt.Sub(d.clk.Now()) < time.Minute {
				t.Fatalf("%+v", o)
			}
			if s := d.pubState(t, pub.ID); s.Status != publishing.StatusUnknown || s.DeliveredRevisionID != nil {
				t.Fatalf("%+v", s)
			}
			d.step(t)
			if s := d.pubState(t, pub.ID); s.Status != publishing.StatusPublished || *s.DeliveredRevisionID != r1 {
				t.Fatalf("%+v", s)
			}
			if d.dev.posts != 1 || len(d.dev.articles) != 1 {
				t.Fatalf("duplicate: posts=%d", d.dev.posts)
			}
		})
	}
}

func TestDevToRateLimitAuthAndValidation(t *testing.T) {
	d := setupDev(t)
	asset, r1, _ := d.devRevs(t, "dev-errors")
	pub := d.bind(t, asset)
	op := d.must(t, pub.ID, publishing.OpCreate, &r1, "dv-create-err")
	d.dev.faults = []string{"429", "401", "422"}
	d.step(t)
	if o := d.opState(t, op.ID); o.Status != publishing.OpRetryWait || o.LastErrorCode != "rate_limited" || o.NextAttemptAt.Sub(d.clk.Now()) != 45*time.Second {
		t.Fatalf("429: %+v", o)
	}
	d.step(t)
	if o := d.opState(t, op.ID); o.Status != publishing.OpRetryWait || o.LastErrorCode != "credentials_expired" {
		t.Fatalf("401: %+v", o)
	}
	d.step(t)
	if o := d.opState(t, op.ID); o.Status != publishing.OpFailedTerminal || o.LastErrorCode != "rejected" {
		t.Fatalf("422: %+v", o)
	}
	if s := d.pubState(t, pub.ID); s.Status != publishing.StatusFailed || d.dev.posts != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestDevToRemoteEditIsDetectedAndNotOverwritten(t *testing.T) {
	d := setupDev(t)
	asset, r1, r2 := d.devRevs(t, "dev-drift")
	pub := d.bind(t, asset)
	d.must(t, pub.ID, publishing.OpCreate, &r1, "dv-create-drf")
	d.runAll(t)
	d.dev.articles[0].Body = "edited on dev.to"
	d.must(t, pub.ID, publishing.OpReconcile, nil, "dv-recon-drft")
	d.runAll(t)
	if s := d.pubState(t, pub.ID); s.Status != publishing.StatusOutOfSync || *s.DeliveredRevisionID != r1 {
		t.Fatalf("%+v", s)
	}
	puts := d.dev.puts
	op := d.must(t, pub.ID, publishing.OpUpdate, &r2, "dv-update-drf")
	d.runAll(t)
	if o := d.opState(t, op.ID); o.LastErrorCode != "remote_changed" || d.dev.puts != puts {
		t.Fatalf("%+v puts=%d", o, d.dev.puts)
	}
}

func TestDevToDestinationNeedsSecretReference(t *testing.T) {
	d := setupDev(t)
	for _, ref := range []string{"", "raw-api-key-value", "env:lower", "vault:x"} {
		_, err := d.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
			RequestID: "r", Kind: devto.Kind, AccountID: "x" + ref, ConfigRef: ref})
		var ve *content.ValidationError
		if !asValidation(err, &ve) || strings.Contains(err.Error(), "raw-api-key-value") {
			t.Errorf("ref %q: %v", ref, err)
		}
	}
	if n := count(t, d.env, `SELECT count(*) FROM destinations WHERE config_ref LIKE '%raw-api%'`); n != 0 {
		t.Fatal("raw credential stored")
	}
}

func asValidation(err error, target **content.ValidationError) bool { return errors.As(err, target) }

// devRevs returns an asset with two revisions that both have a body.
func (d denv) devRevs(t *testing.T, slug string) (identity.ID, identity.ID, identity.ID) {
	t.Helper()
	asset, _, r1 := d.assetWithRevs(t, slug)
	r2, err := d.propose(wsA, asset, r1, nil, false, "third version", "third-"+slug)
	if err != nil {
		t.Fatal(err)
	}
	return asset, r1, r2.Revision.ID
}

func TestDevToAmbiguousUpdateAndUnpublishDoNotRepeatTheWrite(t *testing.T) {
	d := setupDev(t)
	asset, r1, r2 := d.devRevs(t, "dev-amb-upd")
	pub := d.bind(t, asset)
	d.must(t, pub.ID, publishing.OpCreate, &r1, "dv-create-au1")
	d.runAll(t)

	d.must(t, pub.ID, publishing.OpUpdate, &r2, "dv-update-au1")
	d.dev.faults = []string{"drop"}
	d.step(t)
	d.step(t)
	if s := d.pubState(t, pub.ID); s.Status != publishing.StatusPublished || *s.DeliveredRevisionID != r2 || d.dev.puts != 1 {
		t.Fatalf("%+v puts=%d", s, d.dev.puts)
	}

	d.must(t, pub.ID, publishing.OpDelete, nil, "dv-delete-au1")
	d.dev.faults = []string{"drop"}
	d.step(t)
	d.step(t)
	if s := d.pubState(t, pub.ID); s.Status != publishing.StatusNotPublished || d.dev.puts != 2 {
		t.Fatalf("%+v puts=%d", s, d.dev.puts)
	}
}

package app_test

import (
	"math/rand"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/devto"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// TestLiveDevTo runs the whole publication path against the real dev.to. It is
// skipped unless HCI_LIVE_DEVTO_KEY is set; run it with `make live-devto`.
//
// By default the article stays a draft. HCI_LIVE_DEVTO_PUBLISH=1 also makes it
// public for a moment and then unpublishes it.
func TestLiveDevTo(t *testing.T) {
	key := os.Getenv("HCI_LIVE_DEVTO_KEY")
	if key == "" {
		t.Skip("HCI_LIVE_DEVTO_KEY not set")
	}
	publish := os.Getenv("HCI_LIVE_DEVTO_PUBLISH") == "1"

	p := setupPub(t)
	ids := identity.NewGenerator(p.clk.Now, rand.New(rand.NewSource(time.Now().UnixNano())))
	reg := publishing.Registry{devto.Kind: devto.New("https://dev.to", secrets.Env{Getenv: func(k string) string {
		if k == "HCI_SECRET_"+wsA+"_DEVTO" {
			return key
		}
		return ""
	}})}
	p.pub = app.NewPublishingService(p.db.Runtime, ids, p.clk.Now, reg)
	p.worker = app.NewPublishingWorker(p.db.Runtime, ids, p.clk.Now, reg, "live")
	var err error
	p.dest, err = p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice,
		RequestID: "live", Kind: devto.Kind, AccountID: "live", ConfigRef: "env:DEVTO"})
	if err != nil {
		t.Fatal(err)
	}

	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	c := cmd(wsA, "live-"+stamp)
	c.Title, c.Slug = "HCI connectivity test "+stamp, "hci-live-"+stamp
	c.Original, c.Document = nil, liveDoc(t, c.Title, "First version.")
	created, err := p.svc.CreateAsset(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	asset, r1 := created.Asset.ID, created.Revision.ID
	second, err := p.svc.CreateRevision(ctx, content.CreateRevisionCommand{WorkspaceID: identity.MustParse(wsA),
		Actor: content.Actor{Type: "user", ID: "alice"}, RequestID: "live", IdempotencyKey: "live-r2-" + stamp, AssetID: asset,
		BaseRevisionID: r1, Document: liveDoc(t, c.Title, "Second version."), Message: "update"})
	if err != nil {
		t.Fatal(err)
	}
	r2 := second.Revision.ID
	pub := p.bind(t, asset)

	run := func(typ publishing.OperationType, rev *identity.ID, draft bool, want publishing.PublicationStatus) {
		t.Helper()
		res, err := p.pub.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: identity.MustParse(wsA), Actor: alice, RequestID: "live",
			IdempotencyKey: ids.New().String(), PublicationID: pub.ID, Type: typ, DesiredRevisionID: rev, Draft: draft})
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		for try := 0; try < 8; try++ {
			p.clk.Advance(time.Hour)
			if _, err := p.worker.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			o := p.opState(t, res.Operation.ID)
			s := p.pubState(t, pub.ID)
			t.Logf("%s attempt %d: operation=%s publication=%s article=%q url=%s error=%q %s", typ, o.AttemptCount, o.Status,
				s.Status, s.RemoteContentID, s.RemoteURL, o.LastErrorCode, o.LastErrorMessage)
			if o.Status == publishing.OpSucceeded && s.Status == want {
				return
			}
			if !o.Status.Active() {
				break
			}
			t.Log("waiting 65s before the next attempt; do not interrupt")
			time.Sleep(65 * time.Second) // real time for DEV rate limits and slow writes
		}
		t.Fatalf("%s did not reach %s; check your DEV dashboard before running again", typ, want)
	}

	run(publishing.OpCreate, &r1, true, publishing.StatusDraft)
	run(publishing.OpUpdate, &r2, true, publishing.StatusDraft)
	run(publishing.OpReconcile, nil, false, publishing.StatusDraft)
	if !publish {
		t.Log("draft left on DEV; delete it from your dashboard")
		return
	}
	run(publishing.OpUpdate, &r2, false, publishing.StatusPublished)
	run(publishing.OpUpdate, &r1, false, publishing.StatusPublished)
	run(publishing.OpReconcile, nil, false, publishing.StatusPublished)
	run(publishing.OpDelete, nil, false, publishing.StatusNotPublished)
	t.Log("article unpublished; it remains as a draft in your DEV dashboard")
}

func liveDoc(t *testing.T, title, line string) content.CanonicalDocument {
	t.Helper()
	src := "# " + title + "\n\n" + line + " This article tests a publishing tool and will be removed.\n\n" +
		"```go\nfmt.Println(\"hci\")\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n"
	m, err := content.ParseMarkdown([]byte(src), content.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	m.Document.Metadata.Title = title
	return m.Document
}

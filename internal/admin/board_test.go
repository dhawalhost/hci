package admin

import (
	"net/url"
	"testing"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

func TestBoardStandingAndActions(t *testing.T) {
	cols := []column{{Key: "blog", Name: "Blog", Kind: "owned_blog"}, {Key: "dev", Name: "DEV.to", Kind: "devto"}, {Key: emailPlace, Name: "Email", Kind: emailPlace}}
	id := identity.MustParse("01ARZ3NDEKTSV4RRFFQ69G5FAV")
	entry := Entry{ID: id, Title: "A post", Version: 4, Head: "head", States: []State{
		{ID: "blog", Status: publishing.StatusPublished, Behind: true, Live: 3, URL: "https://blog.test/posts/a"},
	}}
	rows := makeRows([]Entry{entry}, cols)
	for i, want := range []string{"behind", "none", "none"} {
		if got := rows[0].Cells[i].Code; got != want {
			t.Errorf("cell %d: %s, want %s", i, got, want)
		}
	}
	if headline(rows) != "1 post needs you" || headline(nil) != "Nothing is out of step" {
		t.Errorf("headline: %s", headline(rows))
	}

	// With nothing asked for, the first square that needs the writer is picked.
	p := pick(rows, cols, "", url.Values{"show": {"needs"}})
	if p == nil || p.Place != "Blog" || p.Send != "Send version 4" || p.Draft || p.Open == "" || p.Base != "head" {
		t.Fatalf("behind: %+v", p)
	}
	if got := rows[0].Cells[1].URL; got != "/?pick="+url.QueryEscape(id.String()+":dev")+"&show=needs#panel" {
		t.Errorf("square link: %s", got)
	}

	// A first send to DEV.to must arrive as a draft.
	p = pick(rows, cols, id.String()+":dev", url.Values{})
	if !p.Draft || p.Send != "Send as a draft" || p.SendTo != "dev" {
		t.Errorf("new on DEV.to: %+v", p)
	}
	if p = pick(rows, cols, id.String()+":"+emailPlace, url.Values{}); p.Send != "" || p.Link == "" {
		t.Errorf("email: %+v", p)
	}

	// Retrying a first send that failed must not turn a draft public.
	entry.States = []State{{ID: "dev", Status: publishing.StatusFailed}}
	if p = pick(makeRows([]Entry{entry}, cols), cols, "", url.Values{}); p.Send != "Try again" || !p.Draft {
		t.Errorf("failed first send: %+v", p)
	}

	// Nothing is offered for resending when a second copy could result.
	for status, code := range map[publishing.PublicationStatus]string{publishing.StatusUnknown: "unknown", publishing.StatusOutOfSync: "differs"} {
		entry.States = []State{{ID: "blog", Status: status, URL: "javascript:alert(1)"}}
		rows = makeRows([]Entry{entry}, cols)
		p = pick(rows, cols, "", url.Values{})
		if p.Code != code || p.Send != "" || p.Open != "" {
			t.Errorf("%s: %+v", status, p)
		}
	}

	entry.States = []State{{ID: "blog", Status: publishing.StatusPublished}}
	rows = makeRows([]Entry{entry}, cols)
	if pick(rows, cols, "", url.Values{}) != nil {
		t.Error("a settled board picked a square by itself")
	}
}

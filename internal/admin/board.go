// The board is the editor's home: posts down, places across, and in each square
// how that copy stands. Picking a square says what happened and offers the one
// thing to do about it. It works without scripts: a square is a link.
package admin

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/publishing"
)

const emailPlace = "email" // the column that is not a destination

type column struct {
	Key, Name string // Key is a destination id, or emailPlace
	Kind      string
}

// standing is how one post stands at one place.
type standing struct{ Code, Mark, Name string }

var (
	stLive    = standing{"live", "●", "Live"}
	stBehind  = standing{"behind", "◐", "Behind"}
	stDiffers = standing{"differs", "◆", "Differs"}
	stFailed  = standing{"failed", "✕", "Failed"}
	stUnknown = standing{"unknown", "?", "Unconfirmed"}
	stDraft   = standing{"draft", "○", "Draft there"}
	stSending = standing{"sending", "…", "Sending"}
	stSent    = standing{"live", "●", "Sent"}
	stPlanned = standing{"planned", "◷", "Scheduled"}
	stNone    = standing{"none", "+", "Not sent"}
	legend    = []standing{stLive, stBehind, stDiffers, stFailed, stUnknown, stDraft, stNone}
)

func (s standing) needsYou() bool {
	switch s.Code {
	case "behind", "differs", "failed", "unknown":
		return true
	}
	return false
}

func standingOf(st *State) standing {
	switch {
	case st == nil:
		return stNone
	case st.Status == publishing.StatusPublishing:
		return stSending
	case st.Status == publishing.StatusFailed:
		return stFailed
	case st.Status == publishing.StatusUnknown:
		return stUnknown
	case st.Status == publishing.StatusOutOfSync:
		return stDiffers
	case st.Behind:
		return stBehind
	case st.Status == publishing.StatusDraft:
		return stDraft
	case st.Status == publishing.StatusPublished:
		return stLive
	}
	return stNone
}

type cell struct {
	standing
	Place, URL string
	Picked     bool
}

type row struct {
	Entry
	Cells []cell
}

func (r row) needsYou() bool {
	for _, c := range r.Cells {
		if c.needsYou() {
			return true
		}
	}
	return false
}

// pickedCell is the panel beside the board.
type pickedCell struct {
	standing
	Title, Place, Note string
	Send               string // the button that publishes this post there, if any
	SendTo             string // destination id for that button
	Draft              bool   // that button must not make it public
	Base, Back         string
	Post               string // the post's page in the editor
	Open               string // the copy on the other site
	Link, LinkText     string // a second place to go
}

type board struct {
	Columns  []column
	Rows     []row
	Legend   []standing
	Picked   *pickedCell
	Headline string
	Nonce    string
	Filter   filter
	Clear    string // the board without filters
	Bulk     string // where a change to several posts goes; empty: not for this role
}

// columns are the workspace's destinations, the blog first, then email.
func (s *server) columns(ctx context.Context) ([]column, error) {
	dests, err := s.svc.Publishing.ListDestinations(ctx, s.ws)
	if err != nil {
		return nil, err
	}
	var blog, rest []column
	for _, d := range dests {
		name := destinationNames[d.Kind]
		if name == "" {
			name = d.Kind
		}
		c := column{Key: d.ID.String(), Name: name, Kind: d.Kind}
		if d.Kind == ownedblog.Kind {
			blog = append(blog, c)
		} else {
			rest = append(rest, c)
		}
	}
	return append(append(blog, rest...), column{Key: emailPlace, Name: "Email", Kind: emailPlace}), nil
}

func makeRows(entries []Entry, cols []column) []row {
	out := make([]row, 0, len(entries))
	for _, e := range entries {
		r := row{Entry: e}
		for _, c := range cols {
			st := standingOf(e.at(c.Key))
			if c.Key == emailPlace {
				if st = stNone; e.Emailed {
					st = stSent
				}
			}
			if e.At != nil && st != stLive && st != stSending && (slices.Contains(e.For, c.Key) || c.Key == emailPlace && e.Mailed && !e.Emailed) {
				st = stPlanned
			}
			r.Cells = append(r.Cells, cell{standing: st, Place: c.Name})
		}
		out = append(out, r)
	}
	return out
}

func (e Entry) at(destination string) *State {
	for i := range e.States {
		if e.States[i].ID == destination {
			return &e.States[i]
		}
	}
	return nil
}

func headline(rows []row) string {
	n := 0
	for _, r := range rows {
		if r.needsYou() {
			n++
		}
	}
	switch n {
	case 0:
		return "Nothing is out of step"
	case 1:
		return "1 post needs you"
	}
	return strconv.Itoa(n) + " posts need you"
}

// pick chooses the square the panel describes: the one asked for, or the first
// that needs the writer. It links every square while it is at it.
func pick(rows []row, cols []column, want string, query url.Values) *pickedCell {
	ri, ci := -1, -1
	for i := range rows {
		for j := range rows[i].Cells {
			id := rows[i].ID.String() + ":" + cols[j].Key
			rows[i].Cells[j].URL = boardURL(query, url.Values{"pick": {id}}) + "#panel"
			if id == want {
				ri, ci = i, j
			}
		}
	}
	for i := 0; ri < 0 && i < len(rows); i++ {
		for j := range rows[i].Cells {
			if rows[i].Cells[j].needsYou() {
				ri, ci = i, j
				break
			}
		}
	}
	if ri < 0 {
		return nil
	}
	rows[ri].Cells[ci].Picked = true
	return describe(rows[ri], cols, ci)
}

func describe(r row, cols []column, ci int) *pickedCell {
	c, col, st := r.Cells[ci], cols[ci], r.at(cols[ci].Key)
	post := "/posts/" + r.ID.String()
	p := &pickedCell{standing: c.standing, Title: r.Title, Place: col.Name, Post: post, Base: r.Head,
		SendTo: col.Key, Back: r.ID.String() + ":" + col.Key}
	if st != nil && (strings.HasPrefix(st.URL, "https://") || strings.HasPrefix(st.URL, "http://")) {
		p.Open = st.URL
	}
	if c.Code == stPlanned.Code {
		p.Note = "Goes out by itself on " + r.At.UTC().Format("2 January at 15:04") + " UTC."
		p.Link, p.LinkText = post, "Change or cancel"
		return p
	}
	if r.Page && st == nil && col.Kind != ownedblog.Kind {
		p.Note = "This is a page. Pages belong on your blog."
		p.Link, p.LinkText = post, "Go to the page"
		return p
	}
	version := "version " + strconv.FormatInt(r.Version, 10)
	if col.Key == emailPlace {
		p.Open = ""
		if r.Emailed {
			p.Note = "This post was emailed to your subscribers. An email cannot be taken back."
			return p
		}
		if r.Page {
			p.Note = "This is a page. Only posts go out by email."
			p.Link, p.LinkText = post, "Go to the page"
			return p
		}
		p.Note = "Choose who gets it and see how it will look before you send it."
		p.Link, p.LinkText = post+"/email", "Prepare the email"
		return p
	}
	// Anywhere but the blog, a DEV article starts, and stays, a draft until the
	// writer says otherwise on the post's page.
	// A send that failed before anything was delivered is still a first send.
	keepDraft := col.Kind == "devto" && (st == nil || st.Draft || st.Live == 0)
	switch c.Code {
	case stNone.Code:
		p.Note = "This post has not been sent here."
		p.Send = "Publish " + version
		if keepDraft {
			p.Note += " It will arrive as a draft."
			p.Send = "Send as a draft"
		}
	case stBehind.Code:
		p.Note = "You changed the post after it was sent here."
		if st.Live > 0 {
			p.Note = "This place still has version " + strconv.FormatInt(st.Live, 10) + ". Yours is " + version + "."
		}
		p.Send = "Send " + version
	case stDiffers.Code:
		p.Note = "The copy here does not match what you sent. Check it before sending again."
		p.Link, p.LinkText = "/activity", "See what happened"
	case stFailed.Code:
		p.Note = "The last send did not go through."
		p.Send = "Try again"
		p.Link, p.LinkText = "/activity", "See the error"
	case stUnknown.Code:
		p.Note = "The site did not confirm the last send, so it may or may not be there. Sending again could make a second copy."
		p.Link, p.LinkText = "/activity", "Check it"
	case stDraft.Code:
		p.Note = "This place holds it as a draft, not public yet."
		p.Link, p.LinkText = post, "Publish it from the post"
	case stSending.Code:
		p.Note = "On its way. Reload in a moment."
	default:
		p.Note = "This copy matches your latest saved version."
		p.Link, p.LinkText = post, "Take down or change"
	}
	p.Draft = p.Send != "" && keepDraft
	return p
}

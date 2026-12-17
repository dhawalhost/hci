package admin

import (
	"context"
	"regexp"
	"strconv"
	"strings"
)

type month struct {
	Name  string
	Posts []Entry
}

type deskDraft struct {
	Entry
	Excerpt string
}

// Standing says in plain words where a post can be read.
func (e Entry) Standing() string {
	var on []string
	for _, st := range e.States {
		if published(Entry{States: []State{st}}) && !st.Behind {
			on = append(on, "on "+placeName(st.Destination))
		}
	}
	if e.Emailed {
		on = append(on, "emailed")
	}
	if len(on) == 0 && e.Mark() == "" {
		return "draft"
	}
	return strings.Join(on, ", ")
}

// Mark is the proofreader's note: what readers have is not what is written here.
func (e Entry) Mark() string {
	var out []string
	for _, st := range e.States {
		switch {
		case st.Behind && st.Live > 0:
			out = append(out, placeName(st.Destination)+" still shows v"+strconv.FormatInt(st.Live, 10))
		case st.Behind:
			out = append(out, st.Destination+" is behind")
		case st.Status == "failed":
			out = append(out, st.Destination+" failed")
		case st.Status == "unknown":
			out = append(out, st.Destination+" needs checking")
		}
	}
	return strings.Join(out, ", ")
}

var markdownMarks = regexp.MustCompile(`(?m)^\s{0,3}(#{1,6}\s+.*$|[>*+-]\s+|\d+\.\s+)|!\[[^\]]*\]\([^)]*\)|[*_` + "`" + `]+|\]\([^)]*\)|\[`)

// excerpt is the opening of a draft as running text.
func excerpt(body string) string {
	words := strings.Fields(markdownMarks.ReplaceAllString(body, ""))
	if len(words) > 55 {
		return strings.Join(words[:55], " ") + "…"
	}
	return strings.Join(words, " ")
}

// desk picks the newest draft that is not already waiting on a decision.
func (s *server) desk(ctx context.Context, all []Entry, waiting map[string]bool) (*deskDraft, error) {
	for _, e := range all {
		if published(e) || waiting[e.ID.String()] {
			continue
		}
		asset, err := s.svc.Content.GetAsset(ctx, s.ws, e.ID)
		if err != nil || asset.HeadRevisionID == nil {
			return nil, err
		}
		rev, err := s.svc.Content.GetRevision(ctx, s.ws, e.ID, *asset.HeadRevisionID)
		if err != nil {
			return nil, err
		}
		return &deskDraft{Entry: e, Excerpt: excerpt(formOf(rev, asset.Slug).Body)}, nil
	}
	return nil, nil
}

func byMonth(entries []Entry) []month {
	var out []month
	for _, e := range entries {
		name := e.Updated.Format("January 2006")
		if len(out) == 0 || out[len(out)-1].Name != name {
			out = append(out, month{Name: name})
		}
		out[len(out)-1].Posts = append(out[len(out)-1].Posts, e)
	}
	return out
}

func placeName(destination string) string {
	if destination == "Blog" {
		return "your blog"
	}
	return destination
}

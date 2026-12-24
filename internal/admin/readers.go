package admin

import (
	"context"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/identity"
)

// Span is the days a report covers, first and last included, in UTC like the
// figures themselves.
type Span struct{ From, To time.Time }

func (s Span) days() int { return int(s.To.Sub(s.From).Hours()/24) + 1 }

// before is the same number of days just before, to compare with.
func (s Span) before() Span {
	return Span{s.From.AddDate(0, 0, -s.days()), s.From.AddDate(0, 0, -1)}
}

// ReaderFilter narrows a report. An empty field means all.
type ReaderFilter struct{ Path, Source, Country, Device, Who string }

// notKnown is how a filter names an empty source or country.
const notKnown = "unknown"

// Share is one line of a list: how many people, and how often.
type Share struct {
	Key             string
	Visitors, Views int
}

// Day is one point of a chart.
type Day struct {
	Day             time.Time
	Visitors, Views int
}

const visitFilter = ` v.workspace_id=$1 AND v.day BETWEEN $2 AND $3 AND ($4='' OR v.path=$4)
	AND ($5='' OR v.source=CASE $5 WHEN 'unknown' THEN '' ELSE $5 END)
	AND ($6='' OR v.country=CASE $6 WHEN 'unknown' THEN '' ELSE $6 END) AND ($7='' OR v.device=$7)
	AND ($8='' OR v.member=($8='members')) `

func visitArgs(ws identity.ID, s Span, f ReaderFilter) []any {
	return []any{ws.String(), s.From, s.To, f.Path, f.Source, f.Country, f.Device, f.Who}
}

// VisitDays gives every day of the span, empty ones too.
func (q Queries) VisitDays(ctx context.Context, ws identity.ID, s Span, f ReaderFilter) ([]Day, error) {
	rows, err := q.Pool.Query(ctx, `SELECT d::date, count(DISTINCT v.visitor), COALESCE(sum(v.views),0)
		FROM generate_series($2::date, $3::date, interval '1 day') d
		LEFT JOIN visits v ON v.day=d::date AND `+visitFilter+` GROUP BY d ORDER BY d`, visitArgs(ws, s, f)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Day])
}

// VisitShares splits the visits of a span by one column. A person counts once a day.
func (q Queries) VisitShares(ctx context.Context, ws identity.ID, s Span, f ReaderFilter, by string) ([]Share, error) {
	if !slices.Contains([]string{"path", "source", "country", "device", "who"}, by) {
		return nil, fmt.Errorf("admin: cannot split visits by %q", by)
	}
	column := "v." + by
	if by == "who" {
		column = "CASE WHEN v.member THEN 'members' ELSE 'visitors' END"
	}
	rows, err := q.Pool.Query(ctx, `SELECT `+column+`, count(DISTINCT (v.day, v.visitor)), sum(v.views) FROM visits v
		WHERE `+visitFilter+` GROUP BY 1 ORDER BY 2 DESC, 3 DESC, 1 LIMIT 10`, visitArgs(ws, s, f)...) // #nosec G202 -- one of five columns
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Share])
}

// Reading counts who opened a page in the last five minutes.
func (q Queries) Reading(ctx context.Context, ws identity.ID) (n int, err error) {
	err = q.Pool.QueryRow(ctx, `SELECT count(DISTINCT visitor) FROM visits
		WHERE workspace_id=$1 AND day >= (now() AT TIME ZONE 'UTC')::date - 1 AND last_at > now() - interval '5 minutes'`, ws.String()).Scan(&n)
	return n, err
}

// SubscriberDays gives the number of subscribers at the end of each day.
func (q Queries) SubscriberDays(ctx context.Context, ws identity.ID, s Span) ([]Day, error) {
	rows, err := q.Pool.Query(ctx, `SELECT d::date, count(n.id), 0
		FROM generate_series($2::date, $3::date, interval '1 day') d
		LEFT JOIN newsletter_subscribers n ON n.workspace_id=$1 AND (n.confirmed_at AT TIME ZONE 'UTC')::date <= d::date
			AND (n.status='active' OR (n.left_at AT TIME ZONE 'UTC')::date > d::date)
		GROUP BY d ORDER BY d`, ws.String(), s.From, s.To)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Day])
}

// Joined lists what brought the people who confirmed in the span, by page or by site.
func (q Queries) Joined(ctx context.Context, ws identity.ID, s Span, path, by string) ([]Share, error) {
	column := "joined_path"
	if by == "source" {
		column = "joined_source"
	}
	rows, err := q.Pool.Query(ctx, `SELECT `+column+`, count(*), 0 FROM newsletter_subscribers
		WHERE workspace_id=$1 AND (confirmed_at AT TIME ZONE 'UTC')::date BETWEEN $2 AND $3 AND ($4='' OR joined_path=$4)
		GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 10`, ws.String(), s.From, s.To, path) // #nosec G202 -- one of two columns
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Share])
}

// Left counts who unsubscribed in the span.
func (q Queries) Left(ctx context.Context, ws identity.ID, s Span) (n int, err error) {
	err = q.Pool.QueryRow(ctx, `SELECT count(*) FROM newsletter_subscribers
		WHERE workspace_id=$1 AND (left_at AT TIME ZONE 'UTC')::date BETWEEN $2 AND $3`, ws.String(), s.From, s.To).Scan(&n)
	return n, err
}

// Mailing is how one emailed post did.
type Mailing struct {
	Slug, Title            string
	At                     time.Time
	Sent, Failed, Clickers int
	Links                  []MailLink
}

type MailLink struct {
	URL    string
	Clicks int
}

func (m Mailing) Rate() string {
	if m.Sent == 0 {
		return ""
	}
	return fmt.Sprintf("%d%%", int(math.Round(100*float64(min(m.Clickers, m.Sent))/float64(m.Sent))))
}

// Mailings lists the emails sent in the span, or the one for a post whatever its date.
func (q Queries) Mailings(ctx context.Context, ws identity.ID, s Span, path string) ([]Mailing, error) {
	slug, one := strings.CutPrefix(path, "/posts/")
	if path != "" && !one {
		return nil, nil
	}
	rows, err := q.Pool.Query(ctx, `SELECT i.post_id, COALESCE(p.slug,''), COALESCE(p.title, i.title, ''), i.created_at,
			(SELECT count(*) FROM newsletter_deliveries d WHERE d.workspace_id=i.workspace_id AND d.post_id=i.post_id AND d.state='sent'),
			(SELECT count(*) FROM newsletter_deliveries d WHERE d.workspace_id=i.workspace_id AND d.post_id=i.post_id AND d.state='failed'),
			(SELECT count(DISTINCT (c.day, c.visitor)) FROM newsletter_links l JOIN newsletter_clicks c ON c.workspace_id=l.workspace_id AND c.code=l.code
				WHERE l.workspace_id=i.workspace_id AND l.post_id=i.post_id)
		FROM newsletter_issues i LEFT JOIN owned_blog_posts p ON i.on_blog AND p.workspace_id=i.workspace_id AND p.id=i.post_id
		WHERE i.workspace_id=$1 AND (p.slug=$4 OR $4='' AND (i.created_at AT TIME ZONE 'UTC')::date BETWEEN $2 AND $3)
		ORDER BY i.created_at DESC LIMIT 20`, ws.String(), s.From, s.To, slug)
	var ids []string
	out, err := collect(rows, err, func(r pgx.Rows, m *Mailing) error {
		var id string
		err := r.Scan(&id, &m.Slug, &m.Title, &m.At, &m.Sent, &m.Failed, &m.Clickers)
		ids = append(ids, id)
		return err
	})
	if err != nil || len(out) == 0 {
		return out, err
	}
	rows, err = q.Pool.Query(ctx, `SELECT l.post_id, l.url, count(*) FROM newsletter_links l
		JOIN newsletter_clicks c ON c.workspace_id=l.workspace_id AND c.code=l.code
		WHERE l.workspace_id=$1 AND l.post_id=ANY($2) GROUP BY 1, 2 ORDER BY 3 DESC, 2`, ws.String(), ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var l MailLink
		if err := rows.Scan(&id, &l.URL, &l.Clicks); err != nil {
			return nil, err
		}
		if m := &out[slices.Index(ids, id)]; len(m.Links) < 10 {
			m.Links = append(m.Links, l)
		}
	}
	return out, rows.Err()
}

// CommentCounts says how many comments each post got in the span.
func (q Queries) CommentCounts(ctx context.Context, ws identity.ID, s Span, path string) ([]Share, error) {
	rows, err := q.Pool.Query(ctx, `SELECT '/posts/'||p.slug, count(*), 0 FROM comments c
		JOIN owned_blog_posts p ON p.workspace_id=c.workspace_id AND p.id=c.post_id
		WHERE c.workspace_id=$1 AND (c.created_at AT TIME ZONE 'UTC')::date BETWEEN $2 AND $3 AND ($4='' OR '/posts/'||p.slug=$4)
		GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 10`, ws.String(), s.From, s.To, path)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Share])
}

// Titles names the blog's posts and pages by address.
func (q Queries) Titles(ctx context.Context, ws identity.ID) (map[string]string, error) {
	rows, err := q.Pool.Query(ctx, `SELECT slug, title, COALESCE(document->'metadata'->>'kind','')='page' FROM owned_blog_posts
		WHERE workspace_id=$1 ORDER BY removed_at NULLS LAST`, ws.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{"/": "Home page", "/about": "About", "/archive": "Archive", "/search": "Search", "/subscribe": "Subscribe page"}
	for rows.Next() {
		var slug, title string
		var isPage bool
		if err := rows.Scan(&slug, &title, &isPage); err != nil {
			return nil, err
		}
		at := "/posts/" + slug
		if isPage {
			at = "/" + slug
		}
		if out[at] == "" {
			out[at] = title
		}
	}
	return out, rows.Err()
}

// Counting reports whether visits are counted.
func (q Queries) Counting(ctx context.Context, ws identity.ID) (on bool, err error) {
	err = q.Pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM site_keys WHERE workspace_id=$1 AND name=$2 AND value='off')`, ws.String(), blog.VisitsSetting).Scan(&on)
	return on, err
}

// SetCounting turns the counting of visits and email clicks on or off.
func (q Queries) SetCounting(ctx context.Context, ws identity.ID, on bool) error {
	v := "off"
	if on {
		v = "on"
	}
	_, err := q.Pool.Exec(ctx, `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, ws.String(), blog.VisitsSetting, v)
	return err
}

// ---- charts ------------------------------------------------------------------

// chart is a line over days, drawn on the server: the pages run no scripts for it.
type chart struct {
	Width, Height, Base int
	Line, Area          string
	Ticks               []tick
	Marks               []tick
	Points              []point
	What                string // what is counted
}

type tick struct {
	At    int
	Label string
}

type point struct {
	X, Y        float64
	Left, Wide  float64 // the strip that answers to the pointer
	When, Value string
	TextX       float64
	Anchor      string
}

// thousands writes 1234567 as 1,234,567.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// top is a round number at or above n that splits in two whole halves.
func top(n int) int {
	for step := 2; ; step *= 10 {
		for _, k := range []int{1, 2, 3, 5} {
			if t := step * k; t >= n && t%2 == 0 {
				return t
			}
		}
	}
}

// drawing is a chart in two sizes, so its words stay readable on a phone.
type drawing struct{ Large, Small chart }

func draw(days []Day, what string) drawing {
	return drawing{lineChart(days, what, 720, 220), lineChart(days, what, 340, 200)}
}

func lineChart(days []Day, what string, width, height int) chart {
	const above, under, right = 24, 24, 4
	c := chart{Width: width, Height: height, Base: height - under, What: what}
	most := 0
	for _, d := range days {
		most = max(most, d.Visitors)
	}
	most = top(most)
	left := float64(8 + 8*len(strconv.Itoa(most)))
	y := func(n int) float64 {
		return math.Round(10*(above+float64(c.Base-above)*(1-float64(n)/float64(most)))) / 10
	}
	for _, n := range []int{0, most / 2, most} {
		c.Ticks = append(c.Ticks, tick{int(y(n)), strconv.Itoa(n)})
	}
	step := 0.0
	if len(days) > 1 {
		step = (float64(width) - left - right) / float64(len(days)-1)
	}
	var line strings.Builder
	for i, d := range days {
		x := math.Round(10*(left+step*float64(i))) / 10
		p := point{X: x, Y: y(d.Visitors), When: d.Day.Format("2 Jan"), Value: strconv.Itoa(d.Visitors),
			Left: max(0, x-step/2), Wide: max(step, 4), TextX: x, Anchor: "middle"}
		// Words near an edge turn inwards.
		if x < 70 {
			p.Anchor, p.TextX = "start", left
		} else if x > float64(width)-70 {
			p.Anchor, p.TextX = "end", float64(width-right)
		}
		c.Points = append(c.Points, p)
		verb := " L"
		if i == 0 {
			verb = "M"
		}
		fmt.Fprintf(&line, "%s%g %g", verb, p.X, p.Y)
	}
	c.Line = line.String()
	if n := len(c.Points); n > 0 {
		c.Area = fmt.Sprintf("%s L%g %d L%g %d Z", c.Line, c.Points[n-1].X, c.Base, c.Points[0].X, c.Base)
		c.Marks = []tick{{int(left), c.Points[0].When}, {int(c.Points[n/2].X), c.Points[n/2].When}, {width - right, c.Points[n-1].When}}
	}
	return c
}

// ---- the page ------------------------------------------------------------------

type shareRow struct {
	Name, URL       string
	Visitors, Views int
	Part            int // of a hundred: the length of the bar
}

type shareList struct {
	Title, First, Empty string
	Views               bool
	Rows                []shareRow
}

type chip struct {
	Name, URL string
	On        bool
}

type readersPage struct {
	On                        bool
	Any                       bool // something was ever counted in this span
	Now                       int
	Visitors, Views           int
	Change                    string
	Range                     int
	From, To                  string
	Ranges                    []chip
	Chips                     []chip // what the report is narrowed to
	Filter                    ReaderFilter
	Visits, Growth            drawing
	Days                      []Day
	Lists                     []shareList
	JoinedFrom                []shareList
	Subscribers, Gained, Left int
	Mail                      []Mailing
	Comments                  shareList
	CommentTotal              int
	HasMail                   bool
	Grew                      bool // there was a subscriber to draw
	Problem                   string
}

var spans = []int{7, 30, 90, 365}

// span reads the days asked for. A bad or reversed pair falls back to 30 days.
func span(q url.Values, now time.Time) (Span, int, string) {
	today := now.UTC().Truncate(24 * time.Hour)
	n, err := strconv.Atoi(q.Get("days"))
	if err != nil || !slices.Contains(spans, n) {
		n = 30
	}
	last := Span{today.AddDate(0, 0, 1-n), today}
	if q.Get("from") == "" && q.Get("to") == "" {
		return last, n, ""
	}
	from, err1 := time.Parse(time.DateOnly, q.Get("from"))
	to, err2 := time.Parse(time.DateOnly, q.Get("to"))
	if to.After(today) {
		to = today
	}
	switch {
	case err1 != nil || err2 != nil || to.Before(from):
		return last, n, "Choose a first and a last day, in that order."
	case to.Sub(from) > 731*24*time.Hour:
		return last, n, "Choose at most two years."
	}
	return Span{from, to}, 0, ""
}

var regions = display.English.Regions()

func regionName(code string) string {
	r, err := language.ParseRegion(code)
	if err != nil {
		return code
	}
	if name := regions.Name(r); name != "" {
		return name
	}
	return code
}

func change(now, before int) string {
	switch {
	case before == 0:
		return ""
	case now == before:
		return "same as the days before"
	case now > before:
		return fmt.Sprintf("%d%% more than the days before", max(1, 100*(now-before)/before))
	}
	return fmt.Sprintf("%d%% fewer than the days before", max(1, 100*(before-now)/before))
}

func (s *server) readers(w http.ResponseWriter, r *http.Request, sess session) {
	p, err := s.report(r.Context(), r.URL.Query())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.render(w, http.StatusOK, "readers", page{Title: "Readers", Email: sess.Email, CSRF: sess.CSRF, Section: "readers", Readers: p})
}

func (s *server) report(ctx context.Context, q url.Values) (*readersPage, error) {
	days, n, problem := span(q, time.Now())
	f := ReaderFilter{Path: q.Get("path"), Source: q.Get("source"), Country: q.Get("country"), Device: q.Get("device"), Who: q.Get("who")}
	if f.Who != "members" && f.Who != "visitors" {
		f.Who = ""
	}
	p := &readersPage{Range: n, Filter: f, Problem: problem, HasMail: s.svc.Newsletter != nil}
	if n == 0 {
		p.From, p.To = days.From.Format(time.DateOnly), days.To.Format(time.DateOnly)
	}
	// link keeps the choices made so far and changes one.
	link := func(key, value string) string {
		v := url.Values{}
		for k, now := range map[string]string{"path": f.Path, "source": f.Source, "country": f.Country, "device": f.Device, "who": f.Who, "from": p.From, "to": p.To} {
			if now != "" {
				v.Set(k, now)
			}
		}
		if n != 0 {
			v.Set("days", strconv.Itoa(n))
		}
		if key == "days" {
			v.Del("from")
			v.Del("to")
		}
		if v.Set(key, value); value == "" {
			v.Del(key)
		}
		return "/readers?" + v.Encode()
	}
	data, ws := s.svc.Data, s.ws
	titles, err := data.Titles(ctx, ws)
	if err != nil {
		return nil, err
	}
	name := func(kind, key string) string {
		switch {
		case kind == "path":
			if t := titles[key]; t != "" {
				return t
			}
			if t, ok := strings.CutPrefix(key, "/topics/"); ok {
				return "Topic: " + t
			}
			if t, ok := strings.CutPrefix(key, "/series/"); ok {
				return "Series: " + t
			}
			return key
		case key == "" && kind == "source", key == notKnown && kind == "source":
			return "Direct or unknown"
		case key == "" || key == notKnown:
			return "Unknown"
		case kind == "source":
			switch key {
			case "newsletter":
				return "Your newsletter"
			case "google":
				return "Google"
			}
			return key
		case kind == "country":
			return regionName(key)
		case kind == "who":
			return map[string]string{"members": "Members", "visitors": "Not signed in"}[key]
		}
		return strings.ToUpper(key[:1]) + key[1:]
	}
	for _, d := range spans {
		label := strconv.Itoa(d) + " days"
		if d == 365 {
			label = "1 year"
		}
		p.Ranges = append(p.Ranges, chip{label, link("days", strconv.Itoa(d)), d == n})
	}
	for _, c := range [][2]string{{"path", f.Path}, {"source", f.Source}, {"country", f.Country}, {"device", f.Device}, {"who", f.Who}} {
		if c[1] != "" {
			p.Chips = append(p.Chips, chip{Name: name(c[0], c[1]), URL: link(c[0], "")})
		}
	}
	if p.On, err = data.Counting(ctx, ws); err != nil {
		return nil, err
	}
	if p.Now, err = data.Reading(ctx, ws); err != nil {
		return nil, err
	}
	sum := func(list []Day) (visitors, views int) {
		for _, d := range list {
			visitors, views = visitors+d.Visitors, views+d.Views
		}
		return visitors, views
	}
	if p.Days, err = data.VisitDays(ctx, ws, days, f); err != nil {
		return nil, err
	}
	p.Visitors, p.Views = sum(p.Days)
	p.Any = p.Views > 0
	past, err := data.VisitDays(ctx, ws, days.before(), f)
	if err != nil {
		return nil, err
	}
	was, _ := sum(past)
	p.Change = change(p.Visitors, was)
	p.Visits = draw(p.Days, "visitors")

	fill := func(kind string, shares []Share) []shareRow {
		var out []shareRow
		for _, one := range shares {
			row := shareRow{Name: name(kind, one.Key), Visitors: one.Visitors, Views: one.Views, Part: 100 * one.Visitors / max(1, shares[0].Visitors)}
			key := one.Key
			if key == "" {
				key = notKnown
			}
			if kind != "path" || one.Key != "" {
				row.URL = link(kind, key)
			}
			out = append(out, row)
		}
		return out
	}
	for _, l := range []struct{ kind, title, first string }{{"path", "Pages", "Page"}, {"source", "Where they came from", "Place"},
		{"country", "Countries", "Country"}, {"device", "Devices", "Device"}, {"who", "Members", "Reader"}} {
		shares, err := data.VisitShares(ctx, ws, days, f, l.kind)
		if err != nil {
			return nil, err
		}
		if l.kind == "path" && f.Path != "" || l.kind == "source" && f.Source != "" || l.kind == "country" && f.Country != "" || l.kind == "device" && f.Device != "" || l.kind == "who" && f.Who != "" {
			continue // one line saying what was already chosen
		}
		if l.kind == "who" && (len(shares) == 0 || len(shares) == 1 && shares[0].Key == "visitors") {
			continue // no members read yet
		}
		p.Lists = append(p.Lists, shareList{Title: l.title, First: l.first, Views: true, Rows: fill(l.kind, shares)})
	}
	if p.HasMail && f.Source == "" && f.Country == "" && f.Device == "" && f.Who == "" {
		if f.Path == "" {
			grown, err := data.SubscriberDays(ctx, ws, days)
			if err != nil {
				return nil, err
			}
			p.Growth, p.Subscribers = draw(grown, "subscribers"), grown[len(grown)-1].Visitors
			p.Grew = slices.ContainsFunc(grown, func(d Day) bool { return d.Visitors > 0 })
			if p.Left, err = data.Left(ctx, ws, days); err != nil {
				return nil, err
			}
		}
		for _, l := range []struct{ kind, title, first string }{{"path", "Sign-ups by page", "Page"}, {"source", "Sign-ups by place", "Place"}} {
			joined, err := data.Joined(ctx, ws, days, f.Path, l.kind)
			if err != nil {
				return nil, err
			}
			rows := fill(l.kind, joined)
			if l.kind == "path" {
				for i, one := range joined {
					p.Gained += one.Visitors
					if one.Key == "" {
						rows[i].Name, rows[i].URL = "Unknown", ""
					}
				}
			}
			p.JoinedFrom = append(p.JoinedFrom, shareList{Title: l.title, First: l.first, Rows: rows})
		}
		if p.Mail, err = data.Mailings(ctx, ws, days, f.Path); err != nil {
			return nil, err
		}
	}
	if f.Source == "" && f.Country == "" && f.Device == "" && f.Who == "" {
		counts, err := data.CommentCounts(ctx, ws, days, f.Path)
		if err != nil {
			return nil, err
		}
		p.Comments = shareList{Title: "Comments", First: "Post", Rows: fill("path", counts)}
		for _, c := range counts {
			p.CommentTotal += c.Visitors
		}
	}
	return p, nil
}

func (s *server) setCounting(w http.ResponseWriter, r *http.Request, sess session) {
	if err := s.svc.Data.SetCounting(r.Context(), s.ws, r.PostForm.Get("on") == "1"); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/readers", http.StatusSeeOther)
}

// readersOf links to the figures of what is live at an address on the blog.
func (s *server) readersOf(liveURL string) template.URL {
	at, ok := strings.CutPrefix(liveURL, strings.TrimRight(s.svc.BlogURL, "/")+"/")
	if !ok || s.svc.BlogURL == "" {
		return ""
	}
	return template.URL("/readers?path=" + url.QueryEscape("/"+at)) // #nosec G203 -- escaped just here
}

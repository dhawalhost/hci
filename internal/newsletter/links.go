package newsletter

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"html"
	"net/url"
	"regexp"
	"strings"
)

var anchor = regexp.MustCompile(`(<a [^>]*?href=")([^"]*)(")`)

// counted sends the links in an email (issue: a post's or an automation step's id) through the blog, which counts how
// many people followed each. A link is the same for every subscriber, so it does
// not say who clicked. When the owner has turned counting off, links go straight
// to where they lead.
func (s *Sender) counted(ctx context.Context, ws, post, body string) (string, error) {
	var off bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM site_keys WHERE workspace_id=$1 AND name='visits' AND value='off')`, ws).Scan(&off); err != nil {
		return "", err
	}
	base := strings.TrimRight(s.BlogBaseURL, "/")
	links := map[string]string{} // code to address
	body = anchor.ReplaceAllStringFunc(body, func(tag string) string {
		m := anchor.FindStringSubmatch(tag)
		to := html.UnescapeString(m[2])
		if strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//") {
			to = base + to // an email has no site to be relative to
		}
		if u, err := url.Parse(to); err == nil && strings.HasPrefix(to, base+"/") && !strings.HasPrefix(to, base+"/media/") && !strings.HasPrefix(to, base+"/files/") {
			q := u.Query()
			q.Set("ref", "newsletter")
			u.RawQuery = q.Encode()
			to = u.String()
		} else if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || len(to) > 2000 {
			return tag
		}
		if !off {
			sum := sha256.Sum256([]byte(ws + "\x00" + post + "\x00" + to))
			code := strings.ToLower(base32.StdEncoding.EncodeToString(sum[:10]))
			links[code] = to
			to = base + "/l/" + code
		}
		return m[1] + html.EscapeString(to) + m[3]
	})
	for code, to := range links {
		if _, err := s.Pool.Exec(ctx, `INSERT INTO newsletter_links (workspace_id, code, post_id, url) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, ws, code, post, to); err != nil {
			return "", err
		}
	}
	return body, nil
}

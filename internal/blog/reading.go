package blog

import (
	"html"
	"regexp"
	"slices"
	"strings"
)

var (
	tagRe     = regexp.MustCompile(`<[^>]*>`)
	headingRe = regexp.MustCompile(`(?s)<h2 id="([^"]+)">(.*?)</h2>`)
)

// Heading is one entry of a post's contents list.
type Heading struct{ ID, Text string }

// contents lists the second-level headings. body is ownedblog.Render output.
func contents(body string) []Heading {
	var out []Heading
	for _, m := range headingRe.FindAllStringSubmatch(body, -1) {
		out = append(out, Heading{ID: m[1], Text: html.UnescapeString(tagRe.ReplaceAllString(m[2], ""))})
	}
	return out
}

// minutes estimates reading time at 220 words a minute.
func minutes(body string) int {
	return max(1, (len(strings.Fields(tagRe.ReplaceAllString(body, " ")))+219)/220)
}

// related picks up to n other posts: most shared topics first, then newest.
// posts must be newest first.
func related(p Post, posts []Post, n int) []Post {
	score := func(o Post) (s int) {
		for _, t := range labels(o.Tags) {
			if slices.Contains(p.Tags, t) {
				s++
			}
		}
		return s
	}
	var out []Post
	for _, o := range posts {
		if o.Slug != p.Slug {
			out = append(out, o)
		}
	}
	slices.SortStableFunc(out, func(a, b Post) int { return score(b) - score(a) })
	return out[:min(n, len(out))]
}

// topics lists every tag, most used first.
func topics(posts []Post) []string {
	count := map[string]int{}
	var out []string
	for _, p := range posts {
		for _, t := range labels(p.Tags) {
			if count[t] == 0 {
				out = append(out, t)
			}
			count[t]++
		}
	}
	slices.SortStableFunc(out, func(a, b string) int { return count[b] - count[a] })
	return out
}

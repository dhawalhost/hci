package blog

import (
	"fmt"
	"slices"
)

// The Line theme draws the blog as one line with a stop for each post. Each of
// the main topics is a fine strand beside it, which bends into the stops of the
// posts about it. Everything here comes from the posts, so it fits any subject.
//
// All positions are percentages of the drawing's width, because the drawing is
// as tall as the words next to it.

const (
	maxStrands = 5  // more could not be told apart
	lineStops  = 24 // the home page's; the archive has the rest
	channel    = 18 // the drawing's share of the page's width, as in line.css
)

// Strand is one line at a stop, and its way to the next one.
type Strand struct {
	Class string // "main", or "s0" for the most used topic
	X     string
	On    string // path to the next stop; empty at the last
}

// Stop is a post with its piece of the drawing.
type Stop struct {
	Post
	X       string
	Strands []Strand
	Last    bool
}

func pct(x float64) string { return fmt.Sprintf("%.1f", x) }

// lanes is where each strand runs when it is not at a stop.
func lanes(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = 50
		if n > 1 {
			out[i] = 10 + 80*float64(i)/float64(n-1)
		}
	}
	return out
}

// strandsAt places the stop of p and every strand beside it. The first strand is
// the main line. At the last stop every strand comes in.
func strandsAt(i int, p Post, names []string, last bool) []float64 {
	lane := lanes(len(names))
	var in []int
	sum := 0.0
	for k, name := range names {
		if slices.Contains(labels(p.Tags), name) {
			in = append(in, k)
			sum += lane[k]
		}
	}
	x := 50.0
	if len(in) > 0 {
		x = sum / float64(len(in))
	}
	// A little sway, so that posts on one topic still make a curve.
	x = min(84, max(16, x+[]float64{-12, 10, -5, 14}[i%4]))
	if last {
		in = in[:0]
		for k := range names {
			in = append(in, k)
		}
	}
	out := append([]float64{x}, lane...)
	for j, k := range in {
		out[k+1] = x + 3*(float64(j)-float64(len(in)-1)/2)
	}
	return out
}

func strandClass(k int) string {
	if k == 0 {
		return "main"
	}
	return fmt.Sprintf("s%d", k-1)
}

// stops draws the line through posts. topics must be most used first.
func stops(posts []Post, topics []string) []Stop {
	names := topics[:min(maxStrands, len(topics))]
	out := make([]Stop, len(posts))
	for i, p := range posts {
		at := strandsAt(i, p, names, i == len(posts)-1)
		out[i] = Stop{Post: p, X: pct(at[0]), Last: i == len(posts)-1}
		var next []float64
		if !out[i].Last {
			next = strandsAt(i+1, posts[i+1], names, i+1 == len(posts)-1)
		}
		for k, x := range at {
			s := Strand{Class: strandClass(k), X: pct(x)}
			if next != nil {
				s.On = fmt.Sprintf("M%.1f 0C%.1f 55 %.1f 45 %.1f 100", x, x, next[k], next[k])
			}
			out[i].Strands = append(out[i].Strands, s)
		}
	}
	return out
}

// arrive draws the strands coming in from the right edge of the page and down to
// the first stop. With no posts there is one stop, still to come.
func arrive(posts []Post, topics []string) []Strand {
	names := topics[:min(maxStrands, len(topics))]
	at := []float64{50, 45, 47.5, 52.5, 55}
	if len(posts) > 0 {
		at = strandsAt(0, posts[0], names, len(posts) == 1)
	}
	out := make([]Strand, len(at))
	for k, x := range at {
		x = x * channel / 100
		// The strands start spread out, the main line in the middle of them.
		spread := float64((k+1)/2) * 3.4
		if k%2 == 1 {
			spread = -spread
		}
		from, turn := 14+spread, 88+spread*0.7
		out[k] = Strand{Class: strandClass(k), X: pct(x),
			On: fmt.Sprintf("M135 %.1fC108 %.1f %.1f 14 %.1f 40C%.1f 88 %.1f 66 %.1f 100", from, from, turn, turn, turn, x, x)}
	}
	return out
}

// firstStops is what the home page shows of a long list.
func firstStops(posts []Post) []Post { return posts[:min(lineStops, len(posts))] }

// turn leads the line from the right edge of a post into its list of contents.
func turn() []string {
	var out []string
	for _, d := range []float64{0, -16, -8, 8, 16} {
		out = append(out, fmt.Sprintf("M100 %.1fC62 %.1f 60 %.1f 30 %.1fC10 %.1f 0 72 0 100", 24+d, 24+d, 52+d*0.8, 52+d*0.6, 52+d*0.4))
	}
	return out
}

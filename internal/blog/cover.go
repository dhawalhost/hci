package blog

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"strings"
)

// coverVersion is part of every cover URL: raise it when the drawing changes, or
// readers keep the cached picture.
const coverVersion = "3"

const inkColour, white = "#141218", "#ffffff"

// hues are the post colours. Their order matches the .h0 to .h5 rules in
// style.css.
var hues = []string{"#2236e8", "#ff5436", "#ffc21a", "#12b98c", "#6d2fd0", "#ff8fc7"}

// hue is a post's colour number. It depends only on the slug, so a post keeps its
// colour on every page.
func hue(slug string) int {
	sum := sha256.Sum256([]byte("hue:" + slug))
	return int(sum[0]) % len(hues)
}

const (
	cell       = 200
	cols, rows = 6, 3
)

// coverSVG draws a post's cover: a mosaic of simple shapes in the post's colour.
// The slug is only hashed, never written into the output.
func coverSVG(slug string) string {
	r := rand.New(rand.NewChaCha8(sha256.Sum256([]byte(slug)))) // #nosec G404 -- decoration, not security
	main := hue(slug)
	second := hues[(main+1+r.IntN(len(hues)-1))%len(hues)]
	palette := []string{hues[main], hues[main], second, inkColour, white}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" preserveAspectRatio="xMidYMid slice" aria-hidden="true">`, cols*cell, rows*cell)
	for i := range cols * rows {
		x, y := i%cols*cell, i/cols*cell
		bg := r.IntN(len(palette))
		fg := (bg + 2 + r.IntN(len(palette)-2)) % len(palette)
		if palette[fg] == palette[bg] {
			fg = (fg + 1) % len(palette)
		}
		// The outer group places the tile; the inner one is what the stylesheet animates.
		fmt.Fprintf(&b, `<g transform="translate(%d %d)"><g class="tile d%d">`, x, y, (i%cols+i/cols)%8)
		fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="%s"/>`, cell, cell, palette[bg])
		fmt.Fprintf(&b, `<g transform="rotate(%d 100 100)" fill="%s">`, 90*r.IntN(4), palette[fg])
		switch r.IntN(6) {
		case 0: // quarter disc
			b.WriteString(`<path d="M0 0H200A200 200 0 0 1 0 200Z"/>`)
		case 1: // half disc
			b.WriteString(`<path d="M0 0H200A100 100 0 0 1 0 0Z"/>`)
		case 2:
			fmt.Fprintf(&b, `<circle cx="100" cy="100" r="%d"/>`, 50+r.IntN(35))
		case 3: // triangle
			b.WriteString(`<path d="M0 0L200 200H0Z"/>`)
		case 4: // stripes
			b.WriteString(`<path d="M0 20h200v36H0zM0 92h200v36H0zM0 164h200v36H0z"/>`)
		default: // leaf
			b.WriteString(`<path d="M0 200A200 200 0 0 1 200 0A200 200 0 0 1 0 200Z"/>`)
		}
		b.WriteString(`</g></g></g>`)
	}
	b.WriteString(`</svg>`)
	return b.String()
}

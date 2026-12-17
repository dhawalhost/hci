package blog

import "html/template"

// Hue is the colour class number of a post, so other programs can match the blog.
func Hue(slug string) int { return hue(slug) }

// Art is a post's cover as inline SVG. The slug is only hashed, never written out.
func Art(slug string) template.HTML {
	return template.HTML(coverSVG(slug)) // #nosec G203 -- generated from constants and a hash
}

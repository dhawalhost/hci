package blog

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/dhawalhost/hci/internal/media"
)

// sized asks for a smaller copy of an uploaded picture. Without such a copy the
// original is served, so this is always safe to ask.
func sized(address string, width int) string {
	if !strings.HasPrefix(address, media.Prefix) || strings.Contains(address, "?") {
		return address
	}
	return fmt.Sprintf("%s?w=%d", address, width)
}

// Shaper knows the shapes of uploaded pictures. media.Store is one.
type Shaper interface {
	Shapes(ctx context.Context, names []string) (map[string]media.Shape, error)
}

// shapes remembers them: a picture's name is the hash of its bytes, so its shape
// never changes.
type shapes struct {
	mu    sync.Mutex
	known map[string]media.Shape
}

const knownShapes = 5000

func (c *shapes) of(ctx context.Context, from Shaper, names []string) (map[string]media.Shape, error) {
	out := map[string]media.Shape{}
	var missing []string
	c.mu.Lock()
	for _, n := range names {
		if s, ok := c.known[n]; ok {
			out[n] = s
		} else {
			missing = append(missing, n)
		}
	}
	c.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	found, err := from.Shapes(ctx, missing)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known == nil || len(c.known)+len(found) > knownShapes {
		c.known = map[string]media.Shape{}
	}
	for n, s := range found {
		out[n], c.known[n] = s, s
	}
	return out, nil
}

var pictureTag = regexp.MustCompile(`(<figure class="[^"]*">)?<img src="/media/([0-9a-f]{64}\.(?:jpg|png|gif|webp))"`)

// fitted tells the browser each picture's shape, so the text does not jump while
// it loads, and offers smaller copies. Without them the page is as it was.
func (s *server) fitted(ctx context.Context, post string) string {
	from, ok := s.site.Media.(Shaper)
	tags := pictureTag.FindAllStringSubmatch(post, -1)
	if !ok || len(tags) == 0 {
		return post
	}
	names := make([]string, len(tags))
	for i, t := range tags {
		names[i] = t[2]
	}
	known, err := s.shapes.of(ctx, from, names)
	if err != nil {
		s.log.WarnContext(ctx, "picture shapes not read", "err", err.Error())
		return post
	}
	return pictureTag.ReplaceAllStringFunc(post, func(tag string) string {
		m := pictureTag.FindStringSubmatch(tag)
		sh, ok := known[m[2]]
		if !ok {
			return tag
		}
		var b strings.Builder
		b.WriteString(tag)
		fmt.Fprintf(&b, ` width="%d" height="%d" loading="lazy" decoding="async"`, sh.Width, sh.Height)
		if len(sh.Copies) > 0 {
			b.WriteString(` srcset="`)
			for _, w := range sh.Copies {
				fmt.Fprintf(&b, "%s%s?w=%d %dw, ", media.Prefix, m[2], w, w)
			}
			column := "44rem"
			if strings.Contains(m[1], " wide") {
				column = "62rem"
			}
			// The picture is never drawn wider than it is, so say so.
			fmt.Fprintf(&b, `%s%s %dw" sizes="(min-width: 48rem) min(%s, %dpx), min(100vw, %dpx)"`, media.Prefix, m[2], sh.Width, column, sh.Width, sh.Width)
		}
		return b.String()
	})
}

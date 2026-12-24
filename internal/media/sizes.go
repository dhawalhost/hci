package media

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strconv"
	"sync"
)

// widths are the smaller copies made of a picture, for phones and for lists.
var widths = []int{2000, 1280, 640}

// maxResize is the largest picture that is made smaller here. A larger one would
// not fit in the editor's memory once it is unpacked, so it stays as it is.
const maxResize = 24_000_000

var one sync.Mutex // one unpacked picture in memory at a time

type copyOf struct {
	width int
	kind  string
	data  []byte
}

// shape returns a prepared picture's size as people see it, and its smaller copies.
func shape(data []byte) (width, height int, copies []copyOf) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, nil
	}
	turn := uint16(1)
	if format == "jpeg" {
		turn = orientationOf(data)
	}
	width, height = cfg.Width, cfg.Height
	if turn >= 5 { // lying on its side
		width, height = height, width
	}
	// A GIF may move, and a copy would not.
	if format == "gif" || cfg.Width*cfg.Height > maxResize || width <= widths[len(widths)-1] {
		return width, height, nil
	}
	one.Lock()
	defer one.Unlock()
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return width, height, nil
	}
	opaque := false
	if o, ok := src.(interface{ Opaque() bool }); ok {
		opaque = o.Opaque()
	}
	for _, w := range widths {
		if w >= width {
			continue
		}
		tw, th := w, max(1, height*w/width)
		if turn >= 5 {
			tw, th = th, tw
		}
		small := shrink(src, tw, th)
		src = small // the next one is made from this one, which is quicker
		var out bytes.Buffer
		kind := "image/jpeg"
		if opaque {
			err = jpeg.Encode(&out, small, &jpeg.Options{Quality: 82})
		} else {
			kind, err = "image/png", png.Encode(&out, small)
		}
		if err != nil || out.Len() >= len(data) { // no smaller than the original
			continue
		}
		b := out.Bytes()
		if turn > 1 && kind == "image/jpeg" {
			b = append(append([]byte{0xFF, 0xD8}, turned(turn)...), b[2:]...)
		}
		copies = append(copies, copyOf{w, kind, b})
	}
	return width, height, copies
}

// shrink averages the pixels that fall into each new one.
func shrink(src image.Image, w, h int) *image.RGBA {
	b := src.Bounds()
	at, ok := src.(image.RGBA64Image)
	if !ok {
		at = slow{src}
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := b.Min.Y+y*b.Dy()/h, b.Min.Y+(y+1)*b.Dy()/h
		for x := range w {
			x0, x1 := b.Min.X+x*b.Dx()/w, b.Min.X+(x+1)*b.Dx()/w
			var r, g, bl, a, n uint64
			for sy := y0; sy < max(y1, y0+1); sy++ {
				for sx := x0; sx < max(x1, x0+1); sx++ {
					c := at.RGBA64At(sx, sy)
					r, g, bl, a, n = r+uint64(c.R), g+uint64(c.G), bl+uint64(c.B), a+uint64(c.A), n+1
				}
			}
			i := out.PixOffset(x, y)
			for k, v := range [4]uint64{r, g, bl, a} {
				out.Pix[i+k] = uint8(v / n >> 8) // #nosec G115 -- an average of 16-bit values
			}
		}
	}
	return out
}

type slow struct{ image.Image }

func (s slow) RGBA64At(x, y int) color.RGBA64 {
	r, g, b, a := s.At(x, y).RGBA()
	return color.RGBA64{R: uint16(r), G: uint16(g), B: uint16(b), A: uint16(a)} // #nosec G115 -- RGBA returns 16-bit values
}

// Shape is what a page needs to know to show a picture well.
type Shape struct {
	Width, Height int
	Copies        []int // widths, smallest first
}

// Shapes looks pictures up by name. Those without a known shape are left out.
func (s Store) Shapes(ctx context.Context, names []string) (map[string]Shape, error) {
	rows, err := s.Pool.Query(ctx, `SELECT m.name, m.width, m.height, ARRAY(SELECT z.width FROM media_sizes z WHERE z.workspace_id=m.workspace_id AND z.name=m.name ORDER BY z.width)
		FROM media m WHERE m.workspace_id=$1 AND m.name=ANY($2) AND m.width IS NOT NULL AND m.height IS NOT NULL`, s.WorkspaceID, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Shape{}
	for rows.Next() {
		var name string
		var sh Shape
		if err := rows.Scan(&name, &sh.Width, &sh.Height, &sh.Copies); err != nil {
			return nil, err
		}
		out[name] = sh
	}
	return out, rows.Err()
}

// wanted reads ?w= from an address: 0 is the original.
func wanted(q string) int {
	n, _ := strconv.Atoi(q)
	for _, w := range widths {
		if n == w {
			return n
		}
	}
	return 0
}

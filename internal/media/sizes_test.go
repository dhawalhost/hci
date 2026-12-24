package media

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// halves is orange on the left and blue on the right, so a turn shows.
func halves(w, h int, clear bool) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.NRGBA{255, 90, 40, 255}
			if x >= w/2 {
				c = color.NRGBA{20, 40, uint8(200 + (x*y)%50), 255}
			}
			if clear && y < h/2 {
				c.A = 0
			}
			m.SetNRGBA(x, y, c)
		}
	}
	return m
}

func TestShape(t *testing.T) {
	var j, p, tiny bytes.Buffer
	if err := jpeg.Encode(&j, halves(1500, 900, false), &jpeg.Options{Quality: 98}); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&p, halves(1500, 900, true)); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&tiny, halves(300, 200, false)); err != nil {
		t.Fatal(err)
	}
	w, h, copies := shape(j.Bytes())
	if w != 1500 || h != 900 || len(copies) != 2 || copies[0].width != 1280 || copies[1].width != 640 {
		t.Fatal(w, h, len(copies))
	}
	small, kind, err := image.Decode(bytes.NewReader(copies[1].data))
	if err != nil || kind != "jpeg" || small.Bounds().Dx() != 640 || small.Bounds().Dy() != 384 {
		t.Fatal(kind, err)
	}
	if r, _, b, _ := small.At(100, 100).RGBA(); r < b {
		t.Error("colours are wrong")
	}

	// Lying on its side: people see 900 by 1500, and the copy says so too.
	side := append(append([]byte{0xFF, 0xD8}, turned(6)...), j.Bytes()[2:]...)
	w, h, copies = shape(side)
	if w != 900 || h != 1500 || len(copies) != 1 || copies[0].width != 640 || orientationOf(copies[0].data) != 6 {
		t.Fatal("turned", w, h, len(copies))
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(copies[0].data)); err != nil || cfg.Height != 640 {
		t.Error("turned copy", cfg, err)
	}

	if _, _, copies = shape(p.Bytes()); len(copies) > 0 {
		m, kind, err := image.Decode(bytes.NewReader(copies[len(copies)-1].data))
		if err != nil || kind != "png" {
			t.Fatal(kind, err)
		}
		if _, _, _, a := m.At(10, 10).RGBA(); a != 0 {
			t.Error("see-through parts are filled")
		}
	}
	if w, h, copies = shape(tiny.Bytes()); w != 300 || h != 200 || copies != nil {
		t.Error("small pictures need no copies", w, h, len(copies))
	}
}

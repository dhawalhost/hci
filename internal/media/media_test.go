package media

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestPrepareStripsMetadataAndRejectsOthers(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	var j bytes.Buffer
	if err := jpeg.Encode(&j, img, nil); err != nil {
		t.Fatal(err)
	}
	// A phone photo: little-endian Exif with orientation 6 and something private.
	exif := []byte("Exif\x00\x00II\x2a\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00\x00GPS-SECRET")
	photo := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0, byte(len(exif) + 2)}, exif...)
	photo = append(photo, j.Bytes()[2:]...)
	out, name, ct, err := Prepare(photo)
	if err != nil || ct != "image/jpeg" || !nameRe.MatchString(name) {
		t.Fatal(name, ct, err)
	}
	if bytes.Contains(out, []byte("GPS-SECRET")) || exifOrientation(out[6:]) != 6 {
		t.Fatalf("metadata kept or orientation lost: %x", out[:40])
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatal(err)
	}

	var p bytes.Buffer
	if err := png.Encode(&p, img); err != nil {
		t.Fatal(err)
	}
	b := p.Bytes()
	chunk := append([]byte{0, 0, 0, 10}, []byte("tEXtGPS-SECRET\x00\x00\x00\x00")...)
	tagged := append(append(append([]byte{}, b[:33]...), chunk...), b[33:]...)
	tagged = append(tagged, []byte("TRAILING-SECRET")...)
	out, _, _, err = Prepare(tagged)
	if err != nil || bytes.Contains(out, []byte("SECRET")) {
		t.Fatal("png metadata kept", err)
	}
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		t.Fatal(err)
	}

	for name, bad := range map[string][]byte{
		"html": []byte("<html><script>alert(1)</script>"), "svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "empty": nil,
	} {
		if _, _, _, err := Prepare(bad); err == nil {
			t.Error(name, "accepted")
		}
	}
	if _, _, _, err := Prepare(make([]byte, MaxBytes+1)); err != ErrTooLarge {
		t.Error("size not limited", err)
	}
}

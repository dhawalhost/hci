package admin_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func (d *desk) addFile(name, token, origin string, data []byte) (int, map[string]string) {
	d.t.Helper()
	req, _ := http.NewRequest("POST", d.srv+"/files?name="+name, bytes.NewReader(data))
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Origin", origin)
	res, err := d.me.c.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	out := map[string]string{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (d *desk) addPicture(data []byte) (int, string) {
	d.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	f, _ := w.CreateFormFile("file", "a.jpg")
	_, _ = f.Write(data)
	_ = w.Close()
	req, _ := http.NewRequest("POST", d.srv+"/media", &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("X-CSRF-Token", d.csrf)
	req.Header.Set("Origin", d.srv)
	res, err := d.me.c.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out struct{ URL string }
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out.URL
}

func TestFilesFromUploadToReader(t *testing.T) {
	d := newDesk(t)
	if code, _ := d.addFile("a.mp3", "", d.srv, []byte("x")); code != 403 {
		t.Error("no token", code)
	}
	if code, _ := d.addFile("a.mp3", d.csrf, "https://evil.test", []byte("x")); code != 403 {
		t.Error("other site", code)
	}
	if code, out := d.addFile("a.mp3", d.csrf, d.srv, nil); code != 422 || out["error"] == "" {
		t.Error("empty", code, out)
	}
	code, song := d.addFile("My%20song.mp3", d.csrf, d.srv, []byte("la la la"))
	if code != 200 || song["kind"] != "audio" {
		t.Fatal(code, song)
	}
	_, book := d.addFile("book.pdf", d.csrf, d.srv, bytes.Repeat([]byte("%PDF"), 800))

	// A picture wide enough to have smaller copies.
	m := image.NewRGBA(image.Rect(0, 0, 1400, 700))
	for i := range m.Pix {
		m.Pix[i] = uint8(i * i >> 7)
	}
	m.Set(0, 0, color.White)
	var pic bytes.Buffer
	if err := jpeg.Encode(&pic, m, nil); err != nil {
		t.Fatal(err)
	}
	code, answer := d.addPicture(pic.Bytes())
	if code != 200 {
		t.Fatal("picture", code)
	}

	at, base := d.write("title", "Listen", "body", "![Waves]("+answer+"#wide)\n\n[My song]("+song["url"]+" \"audio\")\n\n[The book]("+book["url"]+" \"file: "+book["about"]+"\")\n")
	d.publish(at, base)
	_, page := d.read("/posts/listen")
	has(t, "post", page, `<audio controls preload="none" src="`+song["url"], `class="bookmark download" href="`+book["url"], "PDF, 3 KB",
		`width="1400" height="700" loading="lazy"`, answer+"?w=640 640w", answer+"?w=1280 1280w", answer+" 1400w")
	if code, got := d.read(song["url"]); code != 200 || got != "la la la" {
		t.Error("song on the blog", code, got)
	}
	if code, small := d.read(answer + "?w=640"); code != 200 || len(small) == 0 || len(small) >= pic.Len() {
		t.Error("smaller picture", code, len(small), pic.Len())
	}
	_, feed := d.read("/feed.xml")
	has(t, "feed", feed, d.site+song["url"], d.site+book["url"], d.site+answer)

	_, list, _ := d.me.do("GET", "/files", nil, "")
	has(t, "list", list, "My-song.mp3", "Used in", "Listen</a>", "of 250 MB")

	// Handing the file out in a welcome email.
	_, _, where := d.post("/automations", "do", "welcome")
	_, page, _ = d.me.do("GET", where, nil, "")
	id := regexp.MustCompile(`/files/([0-9a-f]{32})/`).FindStringSubmatch(book["url"])[1]
	has(t, "automation", page, "Hand out a file", id)
	_, page, _ = d.post(where+"/steps", "do", "save", "does", "email", "step", field(t, page, "step"), "subject", "Hi", "body", "Welcome!", "file", id)
	has(t, "step", page, "[Download book.pdf]("+book["url"])

	if code, _, _ := d.post("/files/" + id + "/remove"); code != 422 {
		t.Error("deleted without a tick", code)
	}
	if code, page, _ := d.post("/files/"+id+"/remove", "sure", "1"); code != 200 || strings.Contains(page, "book.pdf") {
		t.Error("not deleted", code)
	}
	if code, _ := d.read(book["url"]); code != 404 {
		t.Error("still on the blog", code)
	}
}

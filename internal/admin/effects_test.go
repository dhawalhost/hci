package admin_test

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestSnow(t *testing.T) {
	d := newDesk(t)
	const flakes = `<div class="effect" aria-hidden="true">`
	_, home := d.read("/")
	hasNot(t, "before", home, flakes, "Effects")
	_, home = d.read("/?effect=snow")
	has(t, "preview", home, flakes, "/effects/snow.css?v=", "noindex")
	if code, css := d.read("/effect"); code != 200 || css != "" {
		t.Errorf("no effect chosen: %d %q", code, css)
	}
	if code, js := d.read("/effect/script"); code != 200 || js != "" {
		t.Errorf("no effect chosen, script: %d %q", code, js)
	}

	if code, page, _ := d.post("/appearance/effect", "effect", "rain"); code != 422 || !strings.Contains(page, "from the list") {
		t.Errorf("no such effect: %d", code)
	}
	d.post("/appearance/effect", "effect", "snow", "when", "always", "desk", "1")
	d.post("/appearance/site", "announcement", "Hello") // the big form must not lose it
	_, home = d.read("/")
	has(t, "blog", home, flakes, "Effects", "Hello")
	hasNot(t, "blog", home, "noindex")
	if _, css := d.read("/effect"); !strings.Contains(css, ".effect i") {
		t.Errorf("for other sites: %q", css)
	}
	has(t, "editor", d.get("/appearance"), flakes, "/effects/snow.css?v=")
	hasNot(t, "while writing", d.get("/new"), flakes)
	if css := d.get("/effects/snow.css"); !strings.Contains(css, "prefers-reduced-motion") {
		t.Errorf("the editor's stylesheet: %q", css)
	}

	// Its script runs on the blog by its fingerprint alone, and only while the effect shows.
	policy := func(client *http.Client) (string, string) {
		res, err := client.Get(d.site + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		page, _ := io.ReadAll(res.Body)
		return res.Header.Get("Content-Security-Policy"), string(page)
	}
	csp, page := policy(http.DefaultClient)
	_, js, _ := strings.Cut(page, "<script>")
	js, _, _ = strings.Cut(js, "</script>")
	sum := sha256.Sum256([]byte(js))
	if want := "; script-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; js == "" || !strings.HasSuffix(csp, want) || !strings.HasPrefix(csp, "default-src 'none'") {
		t.Errorf("policy %q, want %q in it", csp, want)
	}
	if code, other := d.read("/effect/script"); code != 200 || other != js || d.get("/effects/snow.js") != js {
		t.Errorf("the script for other sites and the editor: %d", code)
	}
	has(t, "editor", d.get("/appearance"), `<script src="/effects/snow.js?v=`)

	// The drawings it asks for are there, on the blog and in the editor.
	drawings := regexp.MustCompile(`/effects/[a-z-]+\.svg`).FindAllString(d.get("/effects/snow.css"), -1)
	if len(drawings) < 4 {
		t.Errorf("drawings: %v", drawings)
	}
	for _, at := range drawings {
		if code, svg := d.read(at); code != 200 || !strings.HasPrefix(svg, "<svg") || d.get(at) != svg {
			t.Errorf("%s: %d", at, code)
		}
	}

	// A reader turns it off, and that lasts when they change something else.
	u, _ := url.Parse(d.site)
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: "reading", Value: "dark.large.still", Path: "/"}})
	reader := browser{t, d.site, &http.Client{Jar: jar}}
	_, home, _ = reader.do("GET", "/", nil, "")
	hasNot(t, "a reader who turned it off", home, flakes, "snow.css", "<script>")
	if csp, _ := policy(&http.Client{Jar: jar}); strings.Contains(csp, "script-src") {
		t.Errorf("a script allowed without an effect: %q", csp)
	}
	_, home, _ = reader.do("POST", "/appearance", url.Values{"mode": {"light"}, "back": {"/"}}, d.site)
	has(t, "their other choices", home, `data-mode="light"`, `data-size="large"`)
	hasNot(t, "still off", home, flakes)
	_, home, _ = reader.do("POST", "/appearance", url.Values{"effects": {"on"}, "back": {"/"}}, d.site)
	has(t, "on again", home, flakes, `data-mode="light"`)

	d.post("/appearance/effect", "effect", "snow", "when", "always")
	hasNot(t, "not in the editor", d.get("/appearance"), flakes)
	d.post("/appearance/effect", "effect", "")
	_, home = d.read("/")
	hasNot(t, "after", home, flakes)
}

package blog

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"time"
)

// Effect is something that moves over or behind the pages, on top of any theme.
// It is one stylesheet for <div class="effect"><i></i><i></i><i></i></div>. A new
// one needs a file in static/effects and a line in Effects. A small script may
// answer the pointer; the effect must be whole without it.
type Effect struct {
	Key, Name string
	Season    string // the days it is for, in words
	from, to  int    // the same as month*100+day, both included; it may pass the new year
	css, js   []byte
}

// Effects are the ones that come with the blog.
var Effects = []Effect{
	{Key: "snow", Name: "Snow", Season: "1 December to 6 January", from: 1201, to: 106, css: effectFile("snow.css"), js: effectFile("snow.js")},
}

func effectFile(name string) []byte {
	b, err := files.ReadFile("static/effects/" + name)
	if err != nil {
		panic(err) // embedded at build time
	}
	return b
}

// Style is the address of its stylesheet. It changes when the file does.
func (e Effect) Style() string { return "/effects/" + e.Key + ".css?v=" + StyleHash(string(e.css)) }

// Script is the address of its script, for the editor.
func (e Effect) Script() string { return "/effects/" + e.Key + ".js?v=" + StyleHash(string(e.js)) }

// Inline is its script inside the page. The blog allows no scripts, so this one
// is let through by its fingerprint and nothing else can run.
func (e Effect) Inline() template.HTML {
	return template.HTML("<script>" + string(e.js) + "</script>") // our own file, embedded at build time
}

// allow lets the script of the effect run on a page whose policy is csp.
func (e Effect) allow(csp string) string {
	sum := sha256.Sum256(e.js)
	return csp + "; script-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func (e Effect) inSeason(now time.Time) bool {
	day := int(now.Month())*100 + now.Day()
	if e.from <= e.to {
		return e.from <= day && day <= e.to
	}
	return day >= e.from || day <= e.to
}

// EffectChoice is the owner's choice of effect.
type EffectChoice struct {
	Key    string `json:"key"`
	Always bool   `json:"always,omitempty"` // not only in its season
	Desk   bool   `json:"desk,omitempty"`   // in the editor too
}

func effectNamed(key string) *Effect {
	i := slices.IndexFunc(Effects, func(e Effect) bool { return e.Key == key })
	if i < 0 {
		return nil
	}
	return &Effects[i]
}

func (c EffectChoice) check() error {
	if c.Key != "" && effectNamed(c.Key) == nil {
		return errors.New("choose an effect from the list")
	}
	return nil
}

// Now is the effect to show at this moment, or nil.
func (c EffectChoice) Now(now time.Time) *Effect {
	if e := effectNamed(c.Key); e != nil && (c.Always || e.inSeason(now)) {
		return e
	}
	return nil
}

// effect is the one for this request. ?effect= previews one.
func effect(r *http.Request, c EffectChoice) (e *Effect, preview bool) {
	if e := effectNamed(r.URL.Query().Get("effect")); e != nil {
		return e, true
	}
	return c.Now(time.Now()), false
}

func effectRoutes(mux *http.ServeMux) {
	// Drawings a stylesheet asks for. Their names do not change with what is in them, so they are kept for a day only.
	pictures, _ := fs.Glob(files, "static/effects/*.svg")
	for _, name := range pictures {
		b, err := files.ReadFile(name)
		if err != nil {
			panic(err) // embedded at build time
		}
		mux.HandleFunc("GET /effects/"+path.Base(name), func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Header().Set("Cache-Control", "public, max-age=86400")
			_, _ = w.Write(b)
		})
	}
	for _, e := range Effects {
		mux.HandleFunc("GET /effects/"+e.Key+".css", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			writeStyle(w, e.css)
		})
		mux.HandleFunc("GET /effects/"+e.Key+".js", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			writeScript(w, e.js)
		})
	}
}

// currentEffect is the stylesheet of the effect in use, or an empty one. The
// owner's other sites link to it, so one switch is enough for all of them. The
// address has no .css, because Cloudflare keeps such files for hours.
func (s *server) currentEffect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=60")
	var css []byte
	if e := s.settings(r.Context()).Effect.Now(time.Now()); e != nil {
		css = e.css
	}
	writeStyle(w, css)
}

// currentEffectScript is the script that goes with it, or an empty one.
func (s *server) currentEffectScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=60")
	var js []byte
	if e := s.settings(r.Context()).Effect.Now(time.Now()); e != nil {
		js = e.js
	}
	writeScript(w, js)
}

func writeScript(w http.ResponseWriter, js []byte) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = w.Write(js)
}

func writeStyle(w http.ResponseWriter, css []byte) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(css)
}

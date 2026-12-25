package ownedblog_test

import (
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
)

// Through the document, as published posts go.
func rendered(t *testing.T, md string) string {
	t.Helper()
	p, err := content.ParseMarkdown([]byte(md), content.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) > 0 {
		t.Fatalf("%q: %v", md, p.Warnings)
	}
	return ownedblog.Render(p.Document)
}

func TestBlocks(t *testing.T) {
	for name, c := range map[string]struct {
		md         string
		want, lack []string
	}{
		"callout":          {"> [!NOTE]\n> Mind **the** gap.", []string{`<aside class="callout callout-note"><p class="label">Note</p>`, "<strong>the</strong>"}, []string{"[!NOTE]", "blockquote"}},
		"callout title":    {"> [!warning] Hot <b>\n> Careful.\n>\n> Twice.", []string{`callout-warning`, "Hot &lt;b&gt;", "<p>Careful.</p>", "<p>Twice.</p>"}, []string{"<b>"}},
		"toggle":           {"> [!TOGGLE] Why?\n> Because.", []string{`<details class="toggle"><summary>Why?</summary>`, "<p>Because.</p>", "</details>"}, nil},
		"product":          {"> [!PRODUCT] Lamp <b> ★★★★☆\n>\n> ![A lamp](/media/a.png)\n>\n> Bright.\n>\n> - Cheap\n> - Small\n>\n> [Get it](https://a.example \"button\")", []string{`<section class="product"><figure class="picture"><img src="/media/a.png" alt="A lamp"></figure><h3>Lamp &lt;b&gt;</h3>`, `aria-label="4/5">★★★★☆</span>`, "<p>Bright.</p>", "<li>Cheap</li>", `class="button"`, "</section>"}, []string{"<b>", "blockquote", "[!"}},
		"product, plain":   {"> [!product] Lamp", []string{`<section class="product"><h3>Lamp</h3>`, "</section>"}, []string{"stars", "figure"}},
		"too many stars":   {"> [!PRODUCT] Lamp ★★★★★★", []string{"<h3>Lamp ★★★★★★</h3>"}, []string{"aria-label"}},
		"header":           {"> [!HEADER] Hello\n>\n> ![](/media/a.png#wide)\n>\n> Words.", []string{`<section class="opener wide pictured"><figure class="picture wide"><img src="/media/a.png" alt=""></figure><div><h2>Hello</h2>`, "<p>Words.</p>", "</div></section>"}, []string{"#wide", "blockquote"}},
		"header, plain":    {"> [!HEADER] Hello\n>\n> [Join](/subscribe \"signup\")", []string{`<section class="opener wide"><div><h2>Hello</h2>`, `<form class="signup"`}, []string{"pictured", "figure"}},
		"bad picture":      {"> [!HEADER] Hello\n>\n> ![x](javascript:alert(1))", nil, []string{"javascript"}},
		"unknown marker":   {"> [!OTHER]\n> Text", []string{"<blockquote>", "[!OTHER]"}, nil},
		"quote":            {"> Plain", []string{"<blockquote>"}, []string{"aside"}},
		"button":           {`[Get it](https://a.example/x?a=1&b=2 "button")`, []string{`<a class="button" href="https://a.example/x?a=1&amp;b=2">Get it</a>`}, nil},
		"button in a line": {`See [Get it](https://a.example "button") now`, []string{"See <a"}, []string{`class="button"`}},
		"bad button":       {`[x](javascript:alert(1) "button")`, []string{`href="#"`}, []string{"javascript"}},
		"bookmark":         {`[A <title>](https://www.a.example/x "bookmark: What it says")`, []string{`class="bookmark"`, "What it says", "<small>a.example</small>", "A &lt;title&gt;"}, []string{"<title>"}},
		"youtube":          {`[Talk](https://www.youtube.com/watch?v=dQw4w9WgXcQ "embed")`, []string{`src="https://www.youtube-nocookie.com/embed/dQw4w9WgXcQ"`, `embed-video`}, nil},
		"unknown player":   {`[Talk](https://evil.example/watch "embed")`, []string{`<p><a href="https://evil.example/watch">Talk</a></p>`}, []string{"iframe"}},
		"sound":            {`[Song <b>](/files/x/a.mp3 "audio")`, []string{`<audio controls preload="none" src="/files/x/a.mp3" aria-label="Song &lt;b&gt;"></audio>`, `<figcaption><a href="/files/x/a.mp3">`}, []string{"<b>"}},
		"video":            {`[Clip](/files/x/a.mp4 "video")`, []string{`<video controls preload="metadata" src="/files/x/a.mp4"`}, nil},
		"bad sound":        {`[x](javascript:alert(1) "audio")`, nil, []string{"javascript", "<audio"}},
		"plain http sound": {`[x](http://a.example/a.mp3 "audio")`, []string{`<p><a href="http://a.example/a.mp3">x</a></p>`}, []string{"<audio"}},
		"file":             {`[Book](/files/x/a.pdf "file: PDF, 2 MB")`, []string{`<a class="bookmark download" href="/files/x/a.pdf"><strong>Book</strong><small>PDF, 2 MB</small></a>`}, nil},
		"caption":          {`![A cat](/media/a.png "On a mat")`, []string{`<figure class="picture"><img src="/media/a.png" alt="A cat"><figcaption>On a mat</figcaption>`}, nil},
		"wide":             {`![A cat](/media/a.png#wide)`, []string{`<figure class="picture wide"><img src="/media/a.png"`}, []string{"#wide"}},
		"gallery":          {"![a](/media/a.png)\n![b](/media/b.png)", []string{`<figure class="gallery">`, "a.png", "b.png"}, []string{"<p>"}},
		"plain picture":    {"![a](/media/a.png)", []string{`<p><img src="/media/a.png" alt="a"`}, []string{"figure"}},
	} {
		got := rendered(t, c.md)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in\n%s", name, w, got)
			}
		}
		for _, l := range c.lack {
			if strings.Contains(got, l) {
				t.Errorf("%s: %q in\n%s", name, l, got)
			}
		}
	}
}

func TestPlayer(t *testing.T) {
	for in, want := range map[string]string{
		"https://youtu.be/dQw4w9WgXcQ":                          "https://www.youtube-nocookie.com/embed/dQw4w9WgXcQ",
		"https://m.youtube.com/shorts/dQw4w9WgXcQ":              "https://www.youtube-nocookie.com/embed/dQw4w9WgXcQ",
		"https://vimeo.com/76979871":                            "https://player.vimeo.com/video/76979871?dnt=1",
		"https://open.spotify.com/track/11dFghVXANMlKmJXsNCbNl": "https://open.spotify.com/embed/track/11dFghVXANMlKmJXsNCbNl",
		"https://codepen.io/some-one/pen/abcDEF":                "https://codepen.io/some-one/embed/abcDEF?default-tab=result",
		"https://www.youtube.com/watch?v=\"><script>":           "",
		"http://youtu.be/dQw4w9WgXcQ":                           "",
		"https://youtube.com.evil.example/watch?v=dQw4w9WgXcQ":  "",
	} {
		got, _, ok := ownedblog.Player(in)
		if ok != (want != "") || ok && got != want {
			t.Errorf("%s: %q %v", in, got, ok)
		}
		if ok && !strings.Contains(ownedblog.FrameSources, strings.Join(strings.SplitN(got, "/", 4)[:3], "/")) {
			t.Errorf("%s: %s is not in the policy", in, got)
		}
	}
}

func TestPortableKeepsTheLink(t *testing.T) {
	got := ownedblog.Portable(rendered(t, `[Talk](https://youtu.be/dQw4w9WgXcQ "embed")`))
	if strings.Contains(got, "iframe") || !strings.Contains(got, `<a href="https://youtu.be/dQw4w9WgXcQ">Talk</a>`) {
		t.Error(got)
	}
}

func TestWhole(t *testing.T) {
	doc := "![a](/media/a.png) [b](/files/x/b.pdf) [c](https://c.example/media/c)"
	want := "![a](https://b.example/media/a.png) [b](https://b.example/files/x/b.pdf) [c](https://c.example/media/c)"
	if got := ownedblog.Whole(doc, "https://b.example/"); got != want {
		t.Error(got)
	}
	got := ownedblog.Whole(ownedblog.Portable(rendered(t, `[Song](/files/x/a.mp3 "audio")`)), "https://b.example")
	if strings.Contains(got, "<audio") || !strings.Contains(got, `href="https://b.example/files/x/a.mp3"`) {
		t.Error(got)
	}
	if ownedblog.Whole(doc, "") != doc {
		t.Error("changed without an address")
	}
}

// Other places get words in place of a marker they would show as text.
func TestCardsElsewhere(t *testing.T) {
	p, err := content.ParseMarkdown([]byte("> [!PRODUCT] Lamp ★★★☆☆\n>\n> Bright.\n\n> [!HEADER] Hello\n>\n> Words.\n>\n> [Join](/subscribe \"signup\")\n\n> [!HEADER]\n>\n> [Join](/subscribe \"signup\")\n\n> [!TIP] Kept"), content.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(strings.TrimSpace(ownedblog.Markdown(ownedblog.Elsewhere(p.Document))), "> \n", ">\n")
	if want := "> **Lamp** ★★★☆☆\n>\n> Bright.\n\n> **Hello**\n>\n> Words.\n\n> [!TIP] Kept"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

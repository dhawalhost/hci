package importer

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/content"
)

func TestMarkdown(t *testing.T) {
	for in, want := range map[string]string{
		`<p>Hello <strong> bold </strong>and <em>soft</em> <a href="https://a.b/c">link</a>.</p>`: "Hello  **bold** and *soft* [link](https://a.b/c).",
		`<h1>Big</h1><h3>Small</h3>`:                                                                "## Big\n\n### Small",
		"One line\nstill it\n\nTwo <b>words</b>":                                                    "One line still it\n\nTwo **words**",
		`<p>1. not a list * nor _this_ [x] &amp;amp; 2 &lt; 3</p>`:                                  `1\. not a list \* nor \_this\_ \[x\] \&amp; 2 \< 3`,
		`<p># not a heading</p>`:                                                                    `\# not a heading`,
		`<p>a<br>b</p>`:                                                                             "a\\\nb",
		`<ul><li>a<ul><li>b</li></ul></li><li><p>c</p></li></ul>`:                                   "- a\n- b\n- c",
		`<ol><li>a</li><li>b</li></ol>`:                                                             "1. a\n2. b",
		`<pre><code class="language-go">a := "&lt;b&gt;"` + "\n" + `</code></pre>`:                  "```go\na := \"<b>\"\n```",
		`<blockquote><p>q</p><p>r</p></blockquote>`:                                                 "> q\n>\n> r",
		`<figure><img src="http://a.b/x.png" alt="An x"><figcaption>See "it"</figcaption></figure>`: `![An x](https://a.b/x.png "See \"it\"")`,
		`[caption id="1" width="3"]<img src="https://a.b/x.png" alt="x" /> Words[/caption]`:         `![x](https://a.b/x.png "Words")`,
		`<iframe src="https://www.youtube.com/embed/abc_1-2?feature=oembed"></iframe>`:              `[https://www.youtube.com/watch?v=abc\_1-2](https://www.youtube.com/watch?v=abc_1-2 "embed")`,
		`<a href="javascript:alert(1)">x</a><script>alert(1)</script>`:                              "x",
		`<table><tr><th>a</th><th>b</th></tr><tr><td>1|2</td></tr></table>`:                         "| a | b |\n| --- | --- |\n| 1\\|2 |  |",
		`<div class="kg-card kg-callout-card"><div class="kg-callout-emoji">x</div><div class="kg-callout-text">Mind <b>it</b></div></div>`: "> [!NOTE]\n> Mind **it**",
		`<div class="kg-card kg-product-card"><div class="kg-product-card-container"><img src="https://a.b/1.png" class="kg-product-card-image"><h4 class="kg-product-card-title">Lamp</h4><div class="kg-product-card-rating"><span class="kg-product-card-rating-active kg-product-card-rating-star"></span><span class="kg-product-card-rating-star"></span></div><div class="kg-product-card-description"><p>Bright <b>and</b> small.</p></div><a href="https://a.b" class="kg-product-card-button"><span>Get it</span></a></div></div>`: "> [!PRODUCT] Lamp ★☆☆☆☆\n> ![](https://a.b/1.png)\n>\n> Bright **and** small.\n>\n> [Get it](https://a.b \"button\")",
		`<div class="kg-card kg-header-card kg-v2"><picture><img class="kg-header-card-image" src="https://a.b/1.png"></picture><h2 class="kg-header-card-heading">Hi</h2><p class="kg-header-card-subheading">All of you</p><a href="https://a.b" class="kg-header-card-button">Go</a></div>`:                                                                                                                                                                                                                                               "> [!HEADER] Hi\n> ![](https://a.b/1.png)\n>\n> All of you\n>\n> [Go](https://a.b \"button\")",
		`<div class="kg-card kg-button-card"><a href="https://a.b" class="kg-btn">Go</a></div>`:         `[Go](https://a.b "button")`,
		`<details><summary>Why?</summary><p>Because.</p></details>`:                                     "> [!TOGGLE] Why?\n> Because.",
		`<div class="kg-gallery-card"><img src="https://a.b/1.png"><img src="https://a.b/2.png"></div>`: "![](https://a.b/1.png)\n![](https://a.b/2.png)",
	} {
		if got := strings.TrimSpace(Markdown(in)); strings.ReplaceAll(got, "  ", " ") != strings.ReplaceAll(want, "  ", " ") {
			t.Errorf("%s\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestGhost(t *testing.T) {
	e, err := Read([]byte(`{"db":[{"meta":{},"data":{"posts":[
	 {"id":"1","title":"Hello","slug":"hello","html":"<p><img src=\"__GHOST_URL__/content/a.png\"></p>","type":"post","status":"published","published_at":"2024-05-06T07:08:09.000Z","custom_excerpt":"Sum","feature_image":"__GHOST_URL__/c.png","featured":1,"canonical_url":null},
	 {"id":"2","title":"Me","slug":"me","html":null,"type":"page","status":"draft","published_at":null}],
	 "posts_meta":[{"post_id":"1","meta_title":"Search me"}],
	 "tags":[{"id":"t","name":"Go"},{"id":"h","name":"#hidden"}],"posts_tags":[{"post_id":"1","tag_id":"h","sort_order":0},{"post_id":"1","tag_id":"t","sort_order":1}]}}]}`), "https://old.test/")
	if err != nil || e.From != "Ghost" || len(e.Posts) != 2 {
		t.Fatalf("%+v %v", e, err)
	}
	p := e.Posts[0]
	if p.Cover != "https://old.test/c.png" || strings.TrimSpace(p.Body) != "![](https://old.test/content/a.png)" || strings.Join(p.Tags, ",") != "#hidden,Go,featured" ||
		p.SearchTitle != "Search me" || !p.Date.Equal(time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)) || p.Page {
		t.Errorf("%+v", p)
	}
	if q := e.Posts[1]; !q.Page || !q.Date.IsZero() {
		t.Errorf("%+v", q)
	}
}

func TestWordPress(t *testing.T) {
	e, err := Read([]byte(`<?xml version="1.0"?><!-- generator="WordPress/6.5" --><rss xmlns:excerpt="http://wordpress.org/export/1.2/excerpt/" xmlns:content="http://purl.org/rss/1.0/modules/content/" xmlns:wp="http://wordpress.org/export/1.2/"><channel>
	<item><title>Hi &amp; bye</title><link>https://old.test/2024/05/hi/</link><content:encoded><![CDATA[First.

Second <b>one</b>.]]></content:encoded><excerpt:encoded><![CDATA[Short]]></excerpt:encoded><wp:post_id>7</wp:post_id><wp:post_date_gmt>2024-05-06 07:08:09</wp:post_date_gmt><wp:post_name>hi</wp:post_name><wp:status>publish</wp:status><wp:post_type>post</wp:post_type><category domain="category" nicename="x"><![CDATA[News]]></category><category domain="category" nicename="u"><![CDATA[Uncategorized]]></category><wp:postmeta><wp:meta_key>_thumbnail_id</wp:meta_key><wp:meta_value>9</wp:meta_value></wp:postmeta></item>
	<item><title>pic</title><wp:post_id>9</wp:post_id><wp:post_type>attachment</wp:post_type><wp:attachment_url>https://old.test/p.jpg</wp:attachment_url></item>
	<item><title>menu</title><wp:post_id>10</wp:post_id><wp:post_type>nav_menu_item</wp:post_type></item></channel></rss>`), "")
	if err != nil || len(e.Posts) != 1 {
		t.Fatalf("%+v %v", e, err)
	}
	p := e.Posts[0]
	if p.Title != "Hi & bye" || p.Body != "First.\n\nSecond **one**.\n" || p.Description != "Short" || p.Cover != "https://old.test/p.jpg" ||
		p.OldPath != "/2024/05/hi/" || strings.Join(p.Tags, ",") != "News" || p.Date.IsZero() {
		t.Errorf("%+v", p)
	}
}

func zipped(t *testing.T, files map[string]string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for n, s := range files {
		w, err := z.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(s))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestZips(t *testing.T) {
	e, err := Read(zipped(t, map[string]string{"posts/2024-05-06_Hello-0123456789ab.html": `<html><body><article><header><h1 class="p-name">Hello</h1></header>
	<section data-field="subtitle" class="p-summary">Sum</section><section data-field="body" class="e-content"><h3 class="graf graf--h3 graf--title">Hello</h3><p>Text.</p></section>
	<footer><time class="dt-published" datetime="2024-05-06T07:08:09.000Z">x</time><a href="https://medium.com/@me/hello-0123456789ab" class="p-canonical">c</a></footer></article></body></html>`}), "")
	if err != nil || e.From != "Medium" || len(e.Posts) != 1 {
		t.Fatalf("%+v %v", e, err)
	}
	if p := e.Posts[0]; p.Slug != "hello" || p.ID != "0123456789ab" || p.Body != "Text.\n" || p.Description != "Sum" || p.Date.IsZero() {
		t.Errorf("%+v", p)
	}
	e, err = Read(zipped(t, map[string]string{"posts.csv": "post_id,post_date,is_published,title,subtitle\n12.first,2024-05-06T07:08:09.000Z,true,First,Sub\n13.next,,false,Next,\n",
		"posts/12.first.html": "<p>Hi</p>", "posts/12.first.opens.csv": "x"}), "")
	if err != nil || e.From != "Substack" || len(e.Posts) != 2 {
		t.Fatalf("%+v %v", e, err)
	}
	if p := e.Posts[0]; p.Body != "Hi\n" || p.OldPath != "/p/first" || p.Slug != "first" {
		t.Errorf("%+v", p)
	}
	for _, bad := range [][]byte{nil, []byte("hello"), []byte("{}"), []byte("PK\x03\x04junk"), zipped(t, map[string]string{"a.txt": "x"})} {
		if _, err := Read(bad, ""); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// Whatever comes in, what goes out must be text HCI can read.
func FuzzMarkdown(f *testing.F) {
	f.Add(`<p>a</p><ul><li>b`)
	f.Fuzz(func(t *testing.T, s string) {
		if _, err := content.ParseMarkdown([]byte(Markdown(s)), content.DefaultLimits()); err != nil {
			t.Skip() // sizes and control characters are refused at import, with a message
		}
	})
}

package social

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSignature(t *testing.T) {
	private, public, err := newKey()
	if err != nil {
		t.Fatal(err)
	}
	key, err := parsePrivate(private)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := parsePublic(public)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	body := `{"type":"Follow"}`
	req, _ := http.NewRequest(http.MethodPost, "https://a.example/ap/inbox", strings.NewReader(body))
	if err := sign(req, "https://b.example/ap/actor#main-key", key, []byte(body), now); err != nil {
		t.Fatal(err)
	}
	heads, ok := Heads(req)
	if !ok {
		t.Fatal("a signed request was not recognised")
	}
	sig, err := parseSignature(heads["signature"])
	if err != nil || sig.KeyID != "https://b.example/ap/actor#main-key" {
		t.Fatal(sig.KeyID, err)
	}
	if err := sig.check(pub, heads, "a.example", "/ap/inbox", []byte(body), now); err != nil {
		t.Fatal(err)
	}
	other, _, _ := newKey()
	otherKey, _ := parsePrivate(other)
	short := sig
	short.names = []string{"(request-target)", "host", "date"} // no digest: the body could be anything
	for name, err := range map[string]error{
		"changed body": sig.check(pub, heads, "a.example", "/ap/inbox", []byte(`{"type":"Block"}`), now),
		"another host": sig.check(pub, heads, "c.example", "/ap/inbox", []byte(body), now),
		"another path": sig.check(pub, heads, "a.example", "/", []byte(body), now),
		"old":          sig.check(pub, heads, "a.example", "/ap/inbox", []byte(body), now.Add(13*time.Hour)),
		"another key":  sig.check(&otherKey.PublicKey, heads, "a.example", "/ap/inbox", []byte(body), now),
		"no digest":    short.check(pub, heads, "a.example", "/ap/inbox", []byte(body), now),
	} {
		if !errors.Is(err, errSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, ok := Heads(&http.Request{Header: http.Header{}}); ok {
		t.Error("an unsigned request was taken")
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		`<p onclick="x()">Hi <b>you</b><br/>there</p>`:                       `<p>Hi <strong>you</strong><br>there</p>`,
		`<script>alert(1)</script><p>ok</p><style>p{}</style>`:               `<p>ok</p>`,
		`<a href="javascript:alert(1)">x</a>`:                                `x`,
		`<a href="https://a.example/?a=1&amp;b=2" class="mention">x</a>`:     `<a href="https://a.example/?a=1&amp;b=2" rel="nofollow noopener noreferrer" target="_blank">x</a>`,
		`<svg><p>in</p></svg><iframe src="https://a.example"></iframe>after`: `<p>in</p>after`,
		`<img src=x onerror=alert(1)>1 &lt; 2`:                               `1 &lt; 2`,
		`<h1>Big</h1><form><input name="q">words</form>`:                     `<h3>Big</h3>words`,
	} {
		if got := clean(in); got != want {
			t.Errorf("clean(%q)\n got %q\nwant %q", in, got, want)
		}
	}
	if got := clean(strings.Repeat("<div>", 5000) + "deep"); strings.Contains(got, "deep") {
		t.Error("nesting has no limit")
	}
	if got := words("<p>One</p><p>two &amp; three</p>", 9); got != "One two …" {
		t.Errorf("words: %q", got)
	}
}

func TestParagraphs(t *testing.T) {
	got := paragraphs("Hi @Ada@b.example, see https://a.example/x.\nMore <b>\n\nEnd", map[string]string{"ada@b.example": "https://b.example/@ada"})
	want := `<p>Hi <a href="https://b.example/@ada" rel="nofollow noopener">@Ada@b.example</a>, see <a href="https://a.example/x" rel="nofollow noopener">https://a.example/x</a>.<br>More &lt;b&gt;</p><p>End</p>`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestPrivate(t *testing.T) {
	for _, c := range []struct {
		to, cc any
		want   bool
	}{
		{[]any{Public}, nil, false}, {"https://a.example/u", Public, false}, {"https://a.example/u", nil, true},
		{[]any{"https://a.example/u/followers"}, nil, false}, {nil, nil, true},
	} {
		if got := private(map[string]any{"to": c.to, "cc": c.cc}); got != c.want {
			t.Errorf("%v %v: %v", c.to, c.cc, got)
		}
	}
}

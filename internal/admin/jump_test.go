package admin_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type place struct{ Name, URL, Kind, Words string }

type jumps struct{ Places, Posts []place }

func jumpsOf(t *testing.T, page string) (out jumps) {
	t.Helper()
	if err := json.Unmarshal([]byte(page), &out); err != nil {
		t.Fatalf("%v in %s", err, page)
	}
	return out
}

// Readers never meet a hidden topic, but a collection can choose posts by it.
func TestHiddenTopics(t *testing.T) {
	d := newDesk(t)
	at, base := d.write("title", "Tagged", "slug", "tagged", "tags", "go, #quietly", "body", "Some words.")
	d.publish(at, base)
	d.post("/collections", "title", "Chosen", "path", "/chosen", "about", "", "topics", "#quietly")
	d.eventually("collection", func() bool { code, page := d.read("/chosen"); return code == 200 && strings.Contains(page, "Tagged") })
	has(t, "to choose from", d.get("/collections"), `<option value="#quietly">`)
	has(t, "the board", d.get("/?topic=%23quietly"), "Tagged</a>")
	if strings.Contains(d.get("/appearance"), "quietly") {
		t.Error("a hidden topic has a page to describe")
	}
	for _, path := range []string{"/", "/archive", "/chosen", "/chosen/feed.xml", "/feed.xml", "/posts/tagged", "/posts/tagged.md", "/topics/go", "/sitemap.xml", "/llms.txt",
		"/api/v1/posts?include=html", "/api/v1/posts/tagged", "/api/v1/topics"} {
		if code, page := d.read(path); code != 200 || strings.Contains(page, "quietly") {
			t.Errorf("%s: %d, or it shows the hidden topic", path, code)
		}
	}
	if code, _ := d.read("/topics/%23quietly"); code != http.StatusNotFound {
		t.Errorf("a page for the hidden topic: %d", code)
	}
	for _, path := range []string{"/search?q=quietly", "/api/v1/posts?q=quietly", "/api/v1/posts?topic=%23quietly"} {
		if _, page := d.read(path); strings.Contains(page, "Tagged") {
			t.Errorf("%s finds the post", path)
		}
	}
}

// The palette offers what a person may open, and nothing they may not.
func TestJumps(t *testing.T) {
	d := newPostbox(t)
	at, base := d.write("title", "Out now", "slug", "out-now", "tags", "go, #quietly", "body", "x")
	d.publish(at, base)
	d.write("title", "Not yet", "slug", "not-yet", "body", "x")
	d.invite("Ada", "ada@example.com", "contributor")
	d.invite("Sam", "sam@example.com", "editor")
	ada, _ := d.as("ada@example.com", "ada")
	sam, _ := d.as("sam@example.com", "sam")
	ada.write("title", "Engines", "slug", "engines", "body", "x")

	var got jumps
	for who, h := range map[string]*hand{"contributor": ada, "editor": sam, "owner": {browser: d.me, d: d.desk}} {
		code, page := h.get("/go.json")
		if code != 200 {
			t.Fatalf("%s: %d", who, code)
		}
		got = jumpsOf(t, page)
		for _, one := range got.Places {
			if one.Name == "View blog" {
				continue
			}
			if code, _ := h.get(one.URL); code != 200 {
				t.Errorf("%s is offered %s: %d", who, one.URL, code)
			}
		}
		offers := func(url string) bool {
			return slices.ContainsFunc(got.Places, func(p place) bool { return p.URL == url })
		}
		if offers("/comments") != (who != "contributor") || offers("/team") != (who == "owner") || !offers("/new") || !offers("/me") {
			t.Errorf("%s: %v", who, got.Places)
		}
		posts := fmt.Sprint(got.Posts)
		if strings.Contains(posts, "Out now") != (who != "contributor") || !strings.Contains(posts, "Engines") {
			t.Errorf("%s: %s", who, posts)
		}
		if who == "owner" && (!strings.Contains(posts, "{Out now "+at+" Post out-now go #quietly}") || !strings.Contains(posts, " Draft not-yet}")) {
			t.Errorf("posts: %s", posts)
		}
	}
	if _, page, _ := (browser{t, d.srv, http.DefaultClient}).do("GET", "/go.json", nil, ""); strings.Contains(page, "Out now") {
		t.Error("strangers can list the posts")
	}
}

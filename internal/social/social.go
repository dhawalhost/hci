// Package social puts the blog on the social web: it speaks ActivityPub, so people
// on Mastodon and other servers can follow the blog, like, share and answer its
// posts, and the blog can follow them.
//
// This file is the part both processes share: the account and the documents other
// servers read. Everything that talks to other servers is in service.go, and only
// the editor and the worker use it.
package social

import (
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Setting is the site_keys name of the account. It holds only what is public.
const Setting = "social"

// MediaType is what other servers ask for and send.
const MediaType = "application/activity+json"

// Public is the address that stands for everybody.
const Public = "https://www.w3.org/ns/activitystreams#Public"

// Account is how the blog appears on the social web.
type Account struct {
	Handle    string    `json:"handle"`
	About     string    `json:"about,omitempty"`
	On        bool      `json:"on"`
	PublicKey string    `json:"public_key"` // PEM
	Since     time.Time `json:"since"`
}

var handleRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9_]{0,28}[a-z0-9])?$`)

// ValidHandle reports whether every known server accepts this name.
func ValidHandle(h string) bool { return handleRe.MatchString(h) }

// Host is the part of a handle after the second @.
func Host(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// Actor is the address of the account itself.
func Actor(base string) string { return base + "/ap/actor" }

// PostURI and NoteURI are what a post and a note are called on other servers. They
// never change, unlike the address of a page.
func PostURI(base, id string) string    { return base + "/ap/posts/" + id }
func NoteURI(base, token string) string { return base + "/ap/notes/" + token }

// WebFinger answers "who is @handle@host?".
func WebFinger(base string, a Account) map[string]any {
	return map[string]any{
		"subject": "acct:" + a.Handle + "@" + Host(base),
		"aliases": []string{Actor(base), base + "/"},
		"links": []map[string]string{
			{"rel": "self", "type": MediaType, "href": Actor(base)},
			{"rel": "http://webfinger.net/rel/profile-page", "type": "text/html", "href": base + "/"},
		},
	}
}

var context1 = []any{"https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1",
	map[string]string{"toot": "http://joinmastodon.org/ns#", "discoverable": "toot:discoverable", "indexable": "toot:indexable", "Hashtag": "as:Hashtag", "sensitive": "as:sensitive"}}

// Profile describes the account. icon and image are whole addresses, or empty.
func Profile(base string, a Account, name, icon, image string) map[string]any {
	at := Actor(base)
	p := map[string]any{
		"@context": context1, "id": at, "type": "Person", "preferredUsername": a.Handle, "name": name, "summary": paragraphs(a.About, nil),
		"url": base + "/", "inbox": base + "/ap/inbox", "outbox": base + "/ap/outbox", "followers": base + "/ap/followers", "following": base + "/ap/following",
		"endpoints":                 map[string]string{"sharedInbox": base + "/ap/inbox"},
		"manuallyApprovesFollowers": false, "discoverable": true, "indexable": true, "published": stamp(a.Since),
		"publicKey": map[string]string{"id": keyID(base), "owner": at, "publicKeyPem": a.PublicKey},
	}
	if icon != "" {
		p["icon"] = map[string]string{"type": "Image", "url": icon}
	}
	if image != "" {
		p["image"] = map[string]string{"type": "Image", "url": image}
	}
	return p
}

func keyID(base string) string  { return Actor(base) + "#main-key" }
func stamp(t time.Time) string  { return t.UTC().Format(time.RFC3339) }
func followers(b string) string { return b + "/ap/followers" }
func activity(b string) string  { return b + "/ap/activities/" + token() }
func hashtag(label string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, label)
}

// token is random, so an address cannot be guessed.
func token() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// Article is a post as the social web gets it: only what everybody may read, with
// whole addresses.
type Article struct {
	ID, Title, Summary, HTML, URL, Cover string
	Topics                               []string
	Published, Updated                   time.Time
}

// Object is the post as a document. The summary goes into "preview": Mastodon
// would show a "summary" as a content warning.
func (a Article) Object(base string) map[string]any {
	o := map[string]any{
		"@context": context1, "id": PostURI(base, a.ID), "type": "Article", "attributedTo": Actor(base), "name": a.Title, "content": a.HTML,
		"url": a.URL, "published": stamp(a.Published), "to": []string{Public}, "cc": []string{followers(base)},
	}
	if a.Summary != "" {
		o["preview"] = map[string]string{"type": "Note", "content": paragraphs(a.Summary, nil)}
	}
	if a.Updated.After(a.Published) {
		o["updated"] = stamp(a.Updated)
	}
	if a.Cover != "" {
		o["image"] = map[string]string{"type": "Image", "url": a.Cover}
	}
	var tags []map[string]string
	for _, t := range a.Topics {
		if h := hashtag(t); h != "" {
			tags = append(tags, map[string]string{"type": "Hashtag", "name": "#" + h, "href": base + "/topics/" + url.PathEscape(t)})
		}
	}
	if tags != nil {
		o["tag"] = tags
	}
	return o
}

// Wrap puts a document into the activity that says what happened to it. The id is
// steady for creations, so a list of them does not change each time it is read.
func Wrap(base, kind string, object map[string]any) map[string]any {
	inner := map[string]any{}
	for k, v := range object {
		if k != "@context" {
			inner[k] = v
		}
	}
	id := activity(base)
	if own, ok := object["id"].(string); ok && kind == "Create" {
		id = own + "#create"
	}
	a := map[string]any{"@context": context1, "id": id, "type": kind, "actor": Actor(base), "object": inner, "to": []string{Public}, "cc": []string{followers(base)}}
	for _, k := range []string{"to", "cc", "published"} {
		if v, ok := object[k]; ok {
			a[k] = v
		}
	}
	return a
}

// Collection is a list whose length is public. Who is on it is not.
func Collection(id string, total int64, items []any) map[string]any {
	c := map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": id, "type": "OrderedCollection", "totalItems": total}
	if items != nil {
		c["orderedItems"] = items
	}
	return c
}

// Wants reports whether a request asks for the document and not the page.
func Wants(accept string) bool {
	first, _, _ := strings.Cut(accept, ",")
	return strings.Contains(first, MediaType) || strings.Contains(first, "application/ld+json")
}

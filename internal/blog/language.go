package blog

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// WordsKey is the site_keys name the language of the blog is published under.
const WordsKey = "words"

// Words are the blog's own phrases in the language of its readers. The English
// phrase is the key. Posts are never touched.
type Words struct {
	Lang string            `json:"lang,omitempty"` // as in <html lang>; empty: English
	Say  map[string]string `json:"say,omitempty"`  // what the owner wrote; it goes before a bundled translation
}

//go:embed languages/*.json
var languageFiles embed.FS

// bundled are the translations that come with the blog, by language.
var bundled = func() map[string]map[string]string {
	out := map[string]map[string]string{}
	names, err := languageFiles.ReadDir("languages")
	if err != nil {
		panic(err) // embedded at build time
	}
	for _, f := range names {
		raw, err := languageFiles.ReadFile("languages/" + f.Name())
		say := map[string]string{}
		if err = errors.Join(err, json.Unmarshal(raw, &say)); err != nil {
			panic(err)
		}
		out[strings.TrimSuffix(f.Name(), ".json")] = say
	}
	return out
}()

// Bundled gives the translation that comes with the blog, if there is one.
func Bundled(lang string) map[string]string { return bundled[language(lang)] }

// language is the first part of a tag: "pt" of "pt-BR".
func language(lang string) string {
	l, _, _ := strings.Cut(strings.ToLower(lang), "-")
	return l
}

var (
	langRe      = regexp.MustCompile(`^[a-zA-Z]{2,3}(-[a-zA-Z0-9]{2,8})*$`)
	rightToLeft = []string{"ar", "arc", "ckb", "dv", "fa", "he", "ks", "ps", "sd", "ug", "ur", "yi"}
)

// Check reports the first thing wrong, in words for the owner.
func (w Words) Check() error {
	if w.Lang != "" && (!langRe.MatchString(w.Lang) || len(w.Lang) > 35) {
		return errors.New("give the language as a short code, such as es or pt-BR")
	}
	for in, out := range w.Say {
		if len(out) > 600 {
			return fmt.Errorf("the words for “%s” are too long", in)
		}
		if strings.Count(in, "%s") != strings.Count(out, "%s") {
			return fmt.Errorf("the words for “%s” need %%s as many times as the English has it. It stands for a name or a number", in)
		}
	}
	return nil
}

// Dir is the direction the language is written in.
func (w Words) Dir() string {
	if slices.Contains(rightToLeft, language(w.Lang)) {
		return "rtl"
	}
	return "ltr"
}

// Tag is the language of the page.
func (w Words) Tag() string {
	if w.Lang == "" {
		return "en"
	}
	return w.Lang
}

// raw is the phrase in the blog's language, its %s still in place. Anything that
// is not a phrase, such as a title, stays as it is.
func (w Words) raw(phrase string) string {
	if v := w.Say[phrase]; v != "" {
		return v
	}
	if v := bundled[language(w.Lang)][phrase]; v != "" {
		return v
	}
	return phrase
}

// Tell gives a phrase with each %s replaced.
func (w Words) Tell(phrase string, with ...any) string {
	out := w.raw(phrase)
	if len(with) == 0 {
		return out
	}
	var b strings.Builder
	for _, v := range with {
		head, rest, ok := strings.Cut(out, "%s")
		if !ok {
			break
		}
		b.WriteString(head)
		fmt.Fprint(&b, v)
		out = rest
	}
	return b.String() + out
}

// count takes any whole number: the templates have int and int64.
func (w Words) count(n any, one, more string) string {
	if fmt.Sprint(n) == "1" {
		return w.Tell(one)
	}
	return w.Tell(more, n)
}

// date writes a day. The phrase is itself the pattern, so its order can change.
func (w Words) date(t time.Time, pattern string) string {
	t = t.UTC()
	out, month := t.Format(w.raw(pattern)), t.Month().String()
	if strings.Contains(out, month) {
		return strings.Replace(out, month, w.raw(month), 1)
	}
	return strings.Replace(out, month[:3], w.raw(month[:3]), 1)
}

// funcs are the ones that depend on the language. before and after give the two
// sides of a phrase whose %s is a link.
func (w Words) funcs() template.FuncMap {
	return template.FuncMap{
		"t":      w.Tell,
		"count":  w.count,
		"before": func(p string) string { a, _, _ := strings.Cut(w.raw(p), "%s"); return a },
		"after":  func(p string) string { _, b, _ := strings.Cut(w.raw(p), "%s"); return b },
		"date":   func(t time.Time) string { return w.date(t, "2 January 2006") },
		"short":  func(t time.Time) string { return w.date(t, "2 Jan") },
		"lasts": func(p Post) string {
			if len(p.Access) > 0 { // how long all of it is, the public page does not know
				return w.Tell("For members")
			}
			return w.Tell("%s min read", minutes(p.HTML))
		},
		"names": func(list []Author) string { return names(list, w.Tell("and")) },
	}
}

// spoken are phrases that are said from code. Those in templates are found there.
var spoken = []string{"2 January 2006", "2 Jan", "For members", "%s min read", "and",
	"Archive", "Every post", "Posts about %s", "Posts by %s", "The series %s", "Search", "About", "Page not found", "Post removed", "Recommended", "Your account",
	"The rest is for members", "Signing in is free. You only need your email address.", "The rest is for some members", "If you are one of them, sign in to read it.",
	"Your account does not include this post.", "Members cannot sign in at the moment.",
	"Sign in or create an account", "There is no password. We email you a code.", "That address did not look right. Check it and try again.",
	"That is a lot of tries. Try again in an hour.", "Check your inbox", "If you can sign in with %s, an email with a code is on its way.",
	"Too many people are signing in just now. Try again later.", "That is not the code in the email. Check it and try again.",
	"That code no longer works. Ask for a new one.", "Sign in", "You are signing in as %s.", "That link no longer works. Ask for a new one.",
	"Saved.", "You have an account now.", "Tick the box to delete your account. Nothing was deleted.", "Your account is deleted",
	"Your address, answers and comments are gone. No more emails will be sent.",
	"Get new posts by email", "No spam. Unsubscribe with one click.", "If the address is new, a link to confirm it is on its way.",
	"That address did not look right", "Check it and try again.", "Too many sign-ups", "Try again in an hour.",
	"Confirm your subscription", "Press the button to start getting new posts.", "Confirm", "Unsubscribe", "Press the button to stop getting emails.",
	"Press the button to stop getting an email when somebody answers your comment.", "Press the button to stop getting “%s”.",
	"You are subscribed", "New posts will arrive by email.", "No more emails about replies", "You can turn them on again in your account.",
	"You are unsubscribed", "Nothing more of it will be sent.", "This link no longer works", "Sign up again to get a new one.",
	"What you get by email", "Untick everything to unsubscribe.", "Save", "Saved", "You get what you ticked.", "No more emails will be sent.",
	"More like this?", "Press the button to say you want more emails like this one.", "More like this", "Less like this?", "Press the button to say this one was not for you.",
	"Less like this", "Thank you", "Your answer was sent.",
	"Thank you. Your comment appears once the author has read it.", "Your comment is up.", "Thank you. The author will look at that comment.",
	"Your comment is deleted.", "Your comment is changed.", "Write a comment of up to 2,000 characters.", "Give a name of up to 60 characters.",
	"That is a lot of comments. Try again in an hour.", "You cannot comment here.", "Comments cannot be taken just now. Your words are still here.", "That could not be done.",
	"Your podcast address is ready. It is shown only now, and an older one has stopped.",
	"oldest", "newest", "best",
}

func init() {
	for m := time.January; m <= time.December; m++ {
		spoken = append(spoken, m.String())
	}
	for m := time.January; m <= time.December; m++ {
		if m != time.May {
			spoken = append(spoken, m.String()[:3])
		}
	}
}

var saidRe = regexp.MustCompile(`[ ({](?:t|before|after|count (?:[.$\w]+|\(len [.$\w]+\))) "([^"]+)"(?: "([^"]+)")?`)

// Phrases lists everything the blog says of its own, the pages first.
var Phrases = sync.OnceValue(func() []string {
	var out []string
	known := map[string]bool{}
	add := func(list ...string) {
		for _, p := range list {
			if p != "" && !known[p] {
				known[p] = true
				out = append(out, p)
			}
		}
	}
	for _, name := range append([]string{"layout", "cards", "signup"}, pageNames...) {
		raw, err := files.ReadFile(path.Join("templates", name+".html"))
		if err != nil {
			panic(err) // embedded at build time
		}
		for _, m := range saidRe.FindAllStringSubmatch(string(raw), -1) {
			add(m[1:]...)
		}
	}
	add(spoken...)
	return out
})

var pageNames = []string{"home", "post", "about", "missing", "search", "subscribe", "archive", "series", "signin", "account", "author", "note", "recommendations"}

// wording is the blog in one language: its phrases, and its pages made with them.
type wording struct {
	Words
	pages map[string]*template.Template
}

// speech keeps the last wording made, until the owner changes the words.
type speech struct {
	mu   sync.Mutex
	from string
	last *wording
}

func (s *server) compile(w Words) (*wording, error) {
	out := &wording{Words: w, pages: map[string]*template.Template{}}
	for _, name := range pageNames {
		t, err := template.New("layout.html").Funcs(s.funcs).Funcs(w.funcs()).ParseFS(files, "templates/layout.html", "templates/cards.html", "templates/signup.html", "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
		out.pages[name] = t
	}
	return out, nil
}

// words is the blog in its readers' language. If that cannot be read it goes on
// in the last one, or in English.
func (s *server) words(ctx context.Context) *wording {
	raw, k, failed := "", keyStore(nil), error(nil)
	if k, _ = s.store.(keyStore); k != nil {
		raw, _, failed = k.SiteKey(ctx, WordsKey)
	}
	s.speech.mu.Lock()
	defer s.speech.mu.Unlock()
	if failed != nil {
		s.log.WarnContext(ctx, "words unavailable", "err", failed)
		return s.speech.last
	}
	if raw == s.speech.from {
		return s.speech.last
	}
	var w Words
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &w); err != nil {
			s.log.ErrorContext(ctx, "words not understood", "err", err)
			w = Words{}
		}
	}
	next, err := s.compile(w)
	if err != nil {
		s.log.ErrorContext(ctx, "pages not made in this language", "err", err)
		return s.speech.last
	}
	s.speech.from, s.speech.last = raw, next
	return next
}

// tell is for the odd phrase that carries something of its own.
func (s *server) tell(ctx context.Context, phrase string, with ...any) string {
	return s.words(ctx).Tell(phrase, with...)
}

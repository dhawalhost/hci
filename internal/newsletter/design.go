package newsletter

import (
	"errors"
	"net/mail"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Design is how one newsletter's emails look. The zero value is a plain letter.
type Design struct {
	Accent     string `json:"accent,omitempty"` // #rrggbb: links and buttons
	Font       string `json:"font,omitempty"`   // a key of Fonts
	Header     string `json:"header,omitempty"` // a picture's address on the blog
	HideName   bool   `json:"hide_name,omitempty"`
	Cover      bool   `json:"cover,omitempty"` // show the post's cover
	Whole      bool   `json:"whole,omitempty"` // send all of a post, not its opening and a link
	Footer     string `json:"footer,omitempty"`
	NoFeedback bool   `json:"no_feedback,omitempty"`
}

// Font is a typeface mail programs have.
type Font struct{ Key, Name, stack string }

// Fonts are the choices; the first is the default.
var Fonts = []Font{
	{"serif", "Serif", `Georgia,'Times New Roman',serif`},
	{"sans", "Sans", `-apple-system,'Segoe UI',Roboto,Helvetica,Arial,sans-serif`},
	{"mono", "Mono", `Menlo,Consolas,'Courier New',monospace`},
}

const plainAccent = "#1a4f8b"

func (d Design) font() string {
	for _, f := range Fonts {
		if f.Key == d.Font {
			return f.stack
		}
	}
	return Fonts[0].stack
}

func (d Design) accent() string {
	if d.Accent == "" {
		return plainAccent
	}
	return d.Accent
}

// Newsletter is one thing readers can subscribe to.
type Newsletter struct {
	ID            int64
	Name, About   string
	Main, Offered bool
	FromName      string // empty: the name the server sends as
	ReplyTo       string
	Design        Design
	Members       int
}

var (
	colour  = regexp.MustCompile(`^#[0-9a-f]{6}$`)
	picture = regexp.MustCompile(`^/media/[0-9a-f]{64}\.(jpg|png|gif|webp)$`)
)

// Address reports whether s is one plain email address.
func Address(s string) bool {
	a, err := mail.ParseAddress(s)
	_, domain, _ := strings.Cut(s, "@")
	return err == nil && a.Address == s && len(s) <= 254 && strings.Contains(domain, ".")
}

// Check reports the first thing wrong, in words for the owner.
func (n Newsletter) Check() error {
	switch {
	case strings.TrimSpace(n.Name) == "" || utf8.RuneCountInString(n.Name) > 80:
		return errors.New("the name must have 1 to 80 characters")
	case utf8.RuneCountInString(n.About) > 300:
		return errors.New("the description can have 300 characters")
	case utf8.RuneCountInString(n.FromName) > 80:
		return errors.New("the sender's name can have 80 characters")
	case n.ReplyTo != "" && !Address(n.ReplyTo):
		return errors.New("the reply address does not look right")
	case n.Design.Accent != "" && !colour.MatchString(n.Design.Accent):
		return errors.New("the colour must look like #1d5c43")
	case n.Design.Accent != "" && tooLight(n.Design.Accent):
		return errors.New("the colour is too light to read as a link on white")
	case n.Design.Header != "" && !picture.MatchString(n.Design.Header):
		return errors.New("the header must be an uploaded picture")
	case utf8.RuneCountInString(n.Design.Footer) > 1000:
		return errors.New("the footer can have 1,000 characters")
	}
	return nil
}

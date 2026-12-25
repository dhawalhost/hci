package content

import "encoding/json"

// Versions supported by this build.
const (
	SchemaVersion       = 1
	CanonicalizationVer = 1
)

// CanonicalDocument is the normalised, structured form of a revision body.
type CanonicalDocument struct {
	SchemaVersion int               `json:"schema_version"`
	Metadata      DocumentMetadata  `json:"metadata"`
	Blocks        []Block           `json:"blocks"`
	Extensions    []OpaqueExtension `json:"extensions,omitempty"`
}

type DocumentMetadata struct {
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Slug        string   `json:"slug,omitempty"`
	Locale      string   `json:"locale,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Cover       string   `json:"cover,omitempty"` // picture address: /media/... or https

	// Each of these is hashed only when set, so earlier documents keep their hash.
	Kind              string `json:"kind,omitempty"`          // "page", or empty for a post
	Date              string `json:"date,omitempty"`          // RFC 3339; overrides the first publication time
	CanonicalURL      string `json:"canonical_url,omitempty"` // where the original lives, if not here
	SearchTitle       string `json:"search_title,omitempty"`
	SearchDescription string `json:"search_description,omitempty"`
	SocialImage       string `json:"social_image,omitempty"` // as Cover
	// Access says who may read all of it; see AccessMembers. Empty: everybody.
	Access []string `json:"access,omitempty"`
	// Authors are the slugs of who wrote it, first one first. Empty: the blog's own author.
	Authors []string `json:"authors,omitempty"`
	// Layout is how the blog sets the page: LayoutWide, LayoutBare, or empty for the usual way.
	Layout string `json:"layout,omitempty"`
}

const (
	LayoutWide = "wide" // the whole width, without a list of contents
	LayoutBare = "bare" // only the text: no title, picture, names or dates to be seen
)

// KindPage marks a document that stands on its own, such as "Now" or "Contact".
const KindPage = "page"

type Block struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	Text       string          `json:"text,omitempty"`
	Attributes json.RawMessage `json:"attributes,omitempty"`
	Children   []Block         `json:"children,omitempty"`
}

// OpaqueExtension carries source constructs the schema does not model, so they
// are preserved rather than dropped.
type OpaqueExtension struct {
	Namespace string          `json:"namespace"`
	MediaType string          `json:"media_type,omitempty"`
	Payload   json.RawMessage `json:"payload"`
}

type SourceFormat string

const (
	FormatNative   SourceFormat = "native"
	FormatMarkdown SourceFormat = "markdown"
)

// OriginalRepresentation preserves what the author/source actually submitted.
type OriginalRepresentation struct {
	Format         SourceFormat    `json:"format"`
	RawBytes       []byte          `json:"raw_bytes,omitempty"`
	Frontmatter    json.RawMessage `json:"frontmatter,omitempty"`
	SourceMetadata json.RawMessage `json:"source_metadata,omitempty"`
}

// Limits bound untrusted input.
type Limits struct {
	MaxTitleRunes      int
	MaxBlocks          int
	MaxDepth           int
	MaxRawBytes        int
	MaxAttributeBytes  int
	MaxExtensions      int
	MaxExtensionBytes  int
	MaxTags            int
	MaxMessageRunes    int
	MaxBlockTextBytes  int
	MaxFrontmatterSize int
}

func DefaultLimits() Limits {
	return Limits{
		MaxTitleRunes:      300,
		MaxBlocks:          5000,
		MaxDepth:           16,
		MaxRawBytes:        2 << 20,
		MaxAttributeBytes:  64 << 10,
		MaxExtensions:      256,
		MaxExtensionBytes:  256 << 10,
		MaxTags:            50,
		MaxMessageRunes:    1000,
		MaxBlockTextBytes:  512 << 10,
		MaxFrontmatterSize: 256 << 10,
	}
}

package content

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
)

// CanonicalJSON returns deterministic bytes for doc under canonicalization
// version ver:
//   - object keys sorted bytewise, no insignificant whitespace;
//   - strings escaped without HTML escaping, text otherwise preserved as-is
//     (no Unicode normalisation);
//   - numbers normalised via float64 shortest round-trip form;
//   - absent/empty attributes and children are omitted, nil lists become [];
//   - only semantic content: no timestamps, IDs of revisions/actors, paths.
func CanonicalJSON(doc CanonicalDocument, ver int) ([]byte, error) {
	if ver != 1 {
		return nil, fmt.Errorf("unsupported canonicalization version %d", ver)
	}
	var b bytes.Buffer
	b.WriteString(`{"blocks":`)
	if err := writeBlocks(&b, doc.Blocks); err != nil {
		return nil, err
	}
	b.WriteString(`,"extensions":[`)
	for i, e := range doc.Extensions {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"media_type":`)
		writeString(&b, e.MediaType)
		b.WriteString(`,"namespace":`)
		writeString(&b, e.Namespace)
		b.WriteString(`,"payload":`)
		if err := writeRaw(&b, e.Payload, true); err != nil {
			return nil, fmt.Errorf("extension %d payload: %w", i, err)
		}
		b.WriteByte('}')
	}
	b.WriteString(`],"metadata":{`)
	// Keys in order. Optional ones are written only when set: they were added
	// later, and the hash of a document without them must not change.
	optional := func(key, value string) {
		if value != "" {
			b.WriteString(`"` + key + `":`)
			writeString(&b, value)
			b.WriteByte(',')
		}
	}
	list := func(key string, values []string) {
		if len(values) == 0 {
			return
		}
		b.WriteString(`"` + key + `":[`)
		for i, v := range values {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(&b, v)
		}
		b.WriteString(`],`)
	}
	list("access", doc.Metadata.Access)
	list("authors", doc.Metadata.Authors)
	optional("canonical_url", doc.Metadata.CanonicalURL)
	optional("cover", doc.Metadata.Cover)
	optional("date", doc.Metadata.Date)
	b.WriteString(`"description":`)
	writeString(&b, doc.Metadata.Description)
	b.WriteByte(',')
	optional("kind", doc.Metadata.Kind)
	optional("layout", doc.Metadata.Layout)
	b.WriteString(`"locale":`)
	writeString(&b, doc.Metadata.Locale)
	b.WriteByte(',')
	optional("search_description", doc.Metadata.SearchDescription)
	optional("search_title", doc.Metadata.SearchTitle)
	b.WriteString(`"slug":`)
	writeString(&b, doc.Metadata.Slug)
	b.WriteByte(',')
	optional("social_image", doc.Metadata.SocialImage)
	b.WriteString(`"tags":[`)
	for i, t := range doc.Metadata.Tags {
		if i > 0 {
			b.WriteByte(',')
		}
		writeString(&b, t)
	}
	b.WriteString(`],"title":`)
	writeString(&b, doc.Metadata.Title)
	b.WriteString(`},"schema_version":`)
	b.WriteString(strconv.Itoa(doc.SchemaVersion))
	b.WriteByte('}')
	return b.Bytes(), nil
}

// ContentHash is SHA256("content-canonical:vN\n" + canonical JSON), hex.
func ContentHash(doc CanonicalDocument, ver int) (string, error) {
	cj, err := CanonicalJSON(doc, ver)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "content-canonical:v%d\n", ver)
	h.Write(cj)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SourceHash is SHA256 of the raw source bytes, hex.
func SourceHash(raw []byte) string {
	s := sha256.Sum256(raw)
	return hex.EncodeToString(s[:])
}

func writeBlocks(b *bytes.Buffer, blocks []Block) error {
	b.WriteByte('[')
	for i, bl := range blocks {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{`)
		hasAttr := len(bytes.TrimSpace(bl.Attributes)) > 0 && string(bytes.TrimSpace(bl.Attributes)) != "null"
		if hasAttr {
			b.WriteString(`"attributes":`)
			if err := writeRaw(b, bl.Attributes, true); err != nil {
				return fmt.Errorf("block %q attributes: %w", bl.ID, err)
			}
			b.WriteByte(',')
		}
		if len(bl.Children) > 0 {
			b.WriteString(`"children":`)
			if err := writeBlocks(b, bl.Children); err != nil {
				return err
			}
			b.WriteByte(',')
		}
		b.WriteString(`"id":`)
		writeString(b, bl.ID)
		b.WriteString(`,"text":`)
		writeString(b, bl.Text)
		b.WriteString(`,"type":`)
		writeString(b, bl.Type)
		b.WriteByte('}')
	}
	b.WriteByte(']')
	return nil
}

func writeString(b *bytes.Buffer, s string) {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // string encoding cannot fail
	b.Write(bytes.TrimRight(tmp.Bytes(), "\n"))
}

// writeRaw canonicalises an arbitrary JSON value.
func writeRaw(b *bytes.Buffer, raw json.RawMessage, required bool) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		if required {
			b.WriteString("null")
			return nil
		}
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after JSON value")
	}
	return writeValue(b, v)
}

func writeValue(b *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(t))
	case string:
		writeString(b, t)
	case json.Number:
		s, err := normalizeNumber(t)
		if err != nil {
			return err
		}
		b.WriteString(s)
	case []any:
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeValue(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, k)
			b.WriteByte(':')
			if err := writeValue(b, t[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("unexpected JSON type %T", v)
	}
	return nil
}

// normalizeNumber maps equal numeric values to one spelling (1, 1.0, 1e0 -> 1).
// Values are interpreted as float64; integers beyond 2^53 lose precision, which
// is a documented limitation (see docs/adr).
func normalizeNumber(n json.Number) (string, error) {
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return "", fmt.Errorf("number %q not representable", string(n))
	}
	if f == 0 {
		return "0", nil // also folds -0
	}
	abs := math.Abs(f)
	if abs >= 1e-6 && abs < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	}
	return strconv.FormatFloat(f, 'e', -1, 64), nil
}
